# Private GitHub Actions runner (Podman)

This repository uses a rootless Podman container as a repository-scoped
self-hosted runner. The image is built locally from the official GitHub Actions
runner release, whose archive checksum is verified during the build. The runner
has no published ports, no host socket mounts, and no repository secrets in its
CI workflow.

## Deploy on the Linux host

Run these steps as a dedicated, unprivileged OS account on the x86_64 Linux host:

1. Install rootless Podman and GitHub CLI (`gh`), then authenticate `gh` with
   administration access to this repository.
2. Clone this repository and run `./runner/deploy.sh --count 3`.
3. Confirm all three runners are online under **Settings > Actions > Runners**.
   Inspect a runner's logs with `podman logs -f assetto-corsa-github-runner`.
4. Use the on-demand commands below after the initial deployment.

The three runners are named `assetto-corsa-podman-x64`,
`assetto-corsa-podman-x64-2`, and `assetto-corsa-podman-x64-3`. Their
containers are `assetto-corsa-github-runner`,
`assetto-corsa-github-runner-2`, and `assetto-corsa-github-runner-3`;
their volumes are `assetto-corsa-github-runner-state`,
`assetto-corsa-github-runner-state-2`, and
`assetto-corsa-github-runner-state-3`. Each runner has its own persistent
configuration volume and container `/tmp`; indexes 2 and above append `-<index>`
to each default name. They all use the `self-hosted`,
`linux`, `x64`, and `ac-ci` labels, so existing workflows need no changes.

The deployment script requests a short-lived registration token from GitHub,
passes it to a one-time configuration container as a Podman secret, and removes
that secret before starting the runner. It does not print or persist the token.
The runner configuration is stored in the rootless Podman volume
`assetto-corsa-github-runner-state`; its job work directory and Go caches use
container `/tmp`.

The host account needs permission to use Podman, and `gh` must be authorized to
manage repository runners. No SSH key, PAT, or runner token is embedded in this
repository.

## Start and stop on demand

`./runner/deploy.sh --count 3` registers and starts the runners; it is safe to
run again and skips containers that already exist. For later sessions,
`./runner/start.sh` and `./runner/stop.sh` act on every deployed runner. Use
`./runner/start.sh --index 2` or `./runner/stop.sh --index 2` to act on one
runner. Stopping preserves its GitHub registration and state volume. Wait until
GitHub reports a runner idle before stopping; stopping a busy runner interrupts
its current job.

## Two runners: `ac-ci` and `ac-ci-container`

| | Standard runner | Container runner |
| --- | --- | --- |
| Label | `ac-ci` | `ac-ci-container` |
| Used by | every CI job except `container-smoke` | `container-smoke` only (issue #129) |
| Lifetime | persistent, reused for many jobs | ephemeral: one job, then removed and recreated |
| Can build or run containers | no | yes, with rootless Podman inside the runner container |
| User namespace | host (job code runs as the host account) | private: job code runs as a subordinate UID, never as the host account |
| Deploy | `./runner/deploy.sh --count 3` | `./runner/deploy.sh --kind container` |

They are separate on purpose. Building and running images needs a user
namespace, `/dev/fuse` and a few capabilities (`SETUID`, `SETGID`, `SYS_CHROOT`)
that the standard runner must not have, and the standard runner is persistent,
which is the wrong property for a runner that executes `docker build` steps. So
the container runner gets its own image, its own label, and a life of exactly
one job. The standard runner is unchanged.

### Threat model of the container runner

- Only `container-smoke` should use the label. A workflow that names
  `ac-ci-container` can run arbitrary code on the runner, so treat a change to
  `runs-on` as executable code in review, and keep **Fork pull request
  workflows** set to require maintainer approval (issue #73).
- No secrets reach it. The job needs none; the workflow gives it a read-only
  `contents` token. The registration token is a Podman secret that exists only
  while the one-time configuration container runs, and is removed before the
  job container starts. It is never an argument, an environment variable or a
  log line (it travels from `gh` to `podman secret create` over a pipe).
- Ephemeral: the runner registers with `--ephemeral`, takes one job and exits.
  The supervisor then removes the container and wipes its runner state and its
  container storage (images, layers, volumes) before registering a fresh one.
  Nothing a job leaves behind survives it.
- Least privilege: no `--privileged`, no host Podman or Docker socket, no
  published ports, read-only root filesystem, `no-new-privileges` kept (verified
  to work with nested Podman), all capabilities dropped except `SETUID`,
  `SETGID` and `SYS_CHROOT`, the default seccomp profile, and only `/dev/fuse`
  from the host. Nested containers share the runner container's network and
  UTS namespaces; they get no devices or capabilities of their own.
- What it does not do: it is still the maintainer's host. A job can use the
  network (outbound is not restricted yet, issue #70; the runner's hosts are in
  [`runner/egress-allowlist.md`](../runner/egress-allowlist.md), marked
  "container runner only") and can burn CPU, memory and disk until it ends.
  Use a dedicated account, and do not expose a route to production services.
  A kernel or runtime escape from an unprivileged user namespace is the
  residual risk; keep the host kernel, Podman and crun patched.

### Host requirement: subordinate ID range

The image `container-smoke` builds runs as UID 10001. Inside the runner
container, nested Podman needs a user namespace of its own that covers that UID,
and it has to fit inside the namespace the host gives the runner container. The
runner image therefore gives its `ci` user the inner range `1001`..`21000`
(`INNER_SUBID_START` and `INNER_SUBID_SIZE` in `runner/lib.sh` and
`runner/container/Containerfile`), so **the host account needs at least 21001
mapped UIDs and GIDs**: a `/etc/subuid` and `/etc/subgid` range of at least
21000. A host range of 5000 (a common default on some distributions) is too small.

`deploy.sh --kind container` reads `podman unshare cat /proc/self/uid_map` and
`gid_map` and stops with a message if the range is too small. To fix it, as root:

```bash
# /etc/subuid and /etc/subgid, one line for the runner account:
runner:100000:65536
podman system migrate   # as the runner account
```

Changing the range changes how the account's existing rootless images and
containers are owned, so give the container runner a dedicated account rather
than editing the one the standard runners use.

### The supervisor's GitHub token

Registering a runner needs a registration token, and requesting one needs
repository administration. The supervisor therefore holds a long-lived
credential on the same host that runs nested containers. Keep its blast radius
small: do not point it at a general `gh auth` login (usually a broad token for
every repository, with many scopes). The supervisor ignores that login; it
reads a dedicated token from the file named by `RUNNER_GH_TOKEN_FILE`, passes
it to the one `gh api .../registration-token` call as `GH_TOKEN` (with an empty
`gh` config directory), and refuses to start if the file is missing, empty, or
readable by group or others.

1. In GitHub, **Settings > Developer settings > Personal access tokens >
   Fine-grained tokens**, create a token for the dedicated runner account's
   purpose: **Repository access: Only select repositories**, this repository
   only; **Repository permissions: Administration: Read and write** and nothing
   else (metadata read is implicit); an **expiration** (90 days or less).
2. As the runner account: `install -m 600 /dev/null ~/.config/ac-runner-token`,
   paste the token into it, and
   `export RUNNER_GH_TOKEN_FILE=~/.config/ac-runner-token` wherever you run
   `deploy.sh`, `start.sh` and the supervisor (a systemd unit needs
   `Environment=RUNNER_GH_TOKEN_FILE=%h/.config/ac-runner-token`).
3. If the host is compromised, the attacker holds a token that can manage
   runners and settings of this one repository until it expires, not your other
   repositories. Revoke it in GitHub, then rebuild the host.
4. Rotate before expiry: create a new token, overwrite the file
   (`install -m 600` again), and revoke the old one. The supervisor re-reads the
   file before every registration, so no restart is needed.

### Deploy the container runner

As the dedicated, unprivileged account (the same prerequisites as above: rootless
Podman, the `gh` CLI, and `/dev/fuse`; the account's own `gh auth` login is
not used):

1. Widen `/etc/subuid` and `/etc/subgid` as described above.
2. Create the supervisor's token (previous section) and export `RUNNER_GH_TOKEN_FILE`.
3. `./runner/deploy.sh --kind container --self-test` builds the image and proves
   that nested Podman works under the exact job flags (it pulls and runs
   `alpine`, runs a container as UID 10001 and builds a trivial image). It does
   not contact GitHub's runner APIs and registers nothing.
4. `./runner/deploy.sh --kind container` does the same and then starts the
   supervisor (`runner/container/supervisor.sh`), which registers one ephemeral
   runner, waits for a job, recreates it, and repeats. Confirm
   `assetto-corsa-podman-container-x64` is online under **Settings > Actions >
   Runners** with the `ac-ci-container` label.
5. Change `container-smoke` in `.github/workflows/ci.yml` to
   `runs-on: [self-hosted, linux, x64, ac-ci-container]` (a separate PR).

`./runner/start.sh --kind container` and `./runner/stop.sh --kind container`
(or `--index N`) start and stop the supervisors; stopping while a job runs
interrupts it, so wait until the runner is idle. The supervisor log is
`~/.local/state/ac-container-runner/assetto-corsa-container-runner.log`.
`RUNNER_KIND=container` can replace `--kind container`. The supervisor needs
`RUNNER_GH_TOKEN_FILE` (below) to stay valid, since it requests a new
registration token for every job.

The supervisor is a plain background process (the existing runners' host has no
systemd either), so it does not come back after a reboot. On a host with systemd
user services, this unit does, with `loginctl enable-linger` for the account:

```ini
[Unit]
Description=Ephemeral container CI runner %i
[Service]
ExecStart=%h/asetto-corsa-hosting/runner/container/supervisor.sh --index %i
Restart=always
RestartSec=10
[Install]
WantedBy=default.target
```

A runner stopped before it received a job leaves an offline entry in GitHub; the
next registration replaces it (`--replace`), and GitHub removes stale ephemeral
entries by itself.

## Trust and network boundary

A persistent runner executes workflow code with access to its container and
can leave state between jobs. This setup uses the host user namespace so it can
run without subordinate UID/GID mappings; job processes therefore run as the
OS account that deployed the runner. Use a dedicated account with no personal
credentials and do not mount its home directory. The container is not a
security boundary between jobs. Before allowing outside contributions to run, configure
**Settings > Actions > General > Fork pull request workflows** to require
maintainer approval for outside contributors (tracked in #73). Review workflow changes as
executable code. The CI workflow grants only read access to repository contents
and provides no secrets.

The container publishes no inbound ports and does not mount the Podman socket.
Rootless Podman, dropped capabilities, and a read-only container root reduce
host exposure, but outbound traffic is not restricted yet. See the [outbound
allowlist design](#outbound-allowlist-design) for the proposal tracked in #70.
Do not give this runner a route to production services. The job workflow is
not a required merge check until a repository ruleset requires the `Go checks`
status (tracked in #73).

## Outbound allowlist (design)

**Decision:** use an allowlisting forward proxy for runner traffic. Permit only
the hostnames in [`runner/egress-allowlist.md`](../runner/egress-allowlist.md),
including the documented GitHub Actions endpoints. Log denied CONNECT and HTTP
requests. A small Squid or tinyproxy container could do this; a Go CONNECT proxy
is another option. Do not intercept TLS. A host nftables allowlist by IP is
simpler, but GitHub and its CDN IPs rotate, making IP rules brittle and
maintenance-prone.

**Network layout:** today, each rootless Podman runner container has its own
network namespace using the default slirp4netns networking. Put the runner
containers on a rootless Podman network created with `internal=true`, and attach
the proxy to that network and a separate outbound network. The internal network
allows runners to reach the proxy but not the internet; only the proxy gets
outbound connectivity. Verify this network arrangement with the installed
rootless Podman backend before enabling it.

In `runner/deploy.sh`, create and manage both networks and the proxy, attach the
one-time configuration container and all three runner containers to the
internal network, and set `HTTP_PROXY`, `HTTPS_PROXY`, and a narrow `NO_PROXY`
for local addresses. Do not put external hosts in `NO_PROXY`. The proxy's
outbound policy must match the host inventory; image builds and host-side
deployment commands are separate from runner-job traffic.

**Traffic that needs attention:**

- Go module downloads use `GOPROXY` (normally `proxy.golang.org`) and Go honors
  `HTTPS_PROXY`. The proxy must also allow the inventory's checksum and
  vulnerability database hosts when those checks need them.
- Git over HTTPS honors the proxy environment. Keep checkout and release
  download redirect hosts from the inventory in the allowlist.
- The runner agent's long-poll and job-result connections need the listed
  `*.actions.githubusercontent.com` and other Actions endpoints. Test these
  explicitly; they are not ordinary workflow checkout traffic.
- Runner containers must not have direct DNS access. The proxy resolves
  destinations, and its own DNS is required. Block runner UDP, including
  outbound DNS and QUIC; this design does not provide UDP proxying.
- The Linux smoke test may make additional calls described in the inventory's
  scope notes. Add verified required hosts to the inventory before allowing
  them, or make the test tolerate their failure.

**Acceptance:** run the complete CI workflow on runners with enforcement on;
all jobs, including runner communication and uncached dependencies, must pass.
Then, from a runner container, request an unlisted hostname, for example with
`curl --proxy "$HTTPS_PROXY" --connect-timeout 5 https://example.com/`.
The request must fail, direct egress must also be unavailable, and the proxy
logs must show the refusal.

**Rollout and rollback:** first validate the proxy and network on a test runner,
then enable enforcement for all three runners and repeat both acceptance tests.
Do not enable enforcement on the owner's PC until the owner gives the go-ahead.
To roll back, wait for runners to become idle, stop them, restore their previous
network and environment settings in `deploy.sh`, and start them again. Remove
the proxy and its networks only after no runner uses them.

## Operations

Use `podman ps` and `podman logs -f assetto-corsa-github-runner` to check the
containers. The runner agents update themselves (they are not configured
with `--disableupdate`). For image patching and security-baseline reviews,
follow the [Maintenance routine](#maintenance-routine). To remove runner N, first remove it in
**Settings > Actions > Runners**, or use
`gh api --method DELETE repos/OWNER/REPO/actions/runners/ID` with that runner's
ID. Then remove its container and volume with the corresponding names above:
`podman rm -f assetto-corsa-github-runner-N` and
`podman volume rm assetto-corsa-github-runner-state-N` (replace `N` with the
runner's index). For runner 1, use
`assetto-corsa-github-runner` and `assetto-corsa-github-runner-state` without
the `-N` suffix. Removing the volume deletes its local runner configuration.

## Maintenance routine

These are the persistent rootless-Podman runners described above (three on the
maintainer's host), all labelled `self-hosted`, `linux`, `x64`, and `ac-ci`.
Their containers have no systemd or sudo. Each task applies to every runner.

| Task | Interval | Owner |
| --- | --- | --- |
| Rebuild the runner image with OS security updates; act immediately on a critical CVE in the base image, Podman, or runner agent. | Weekly; immediately for a critical CVE. | Maintainer (@zerosoul13) |
| Confirm the runner is online in **Settings > Actions > Runners** and its agent self-updated to a supported version. A runner that falls out of GitHub's supported window stops getting jobs. | Monthly. | Maintainer (@zerosoul13) |
| Review and merge Dependabot pull requests (`.github/dependabot.yml`: action SHA pins and the `tools/*` Go modules). For an action, verify the new SHA matches its release tag. | Weekly. | Maintainer (@zerosoul13) |
| Re-check the fork-PR approval setting for all external contributors, active main ruleset and required checks, runner network isolation, and that pull_request jobs expose no secrets. | Monthly. | Maintainer (@zerosoul13) |
| Bump `.go-version`, which Dependabot does not track. | Monthly, or immediately for a govulncheck finding. | Maintainer (@zerosoul13) |

Existing commands: `./runner/deploy.sh --count 3` builds the image and deploys
any missing runner; `./runner/start.sh` and `./runner/stop.sh` manage all of
them, or one with `--index N`; `podman ps` and
`podman logs -f assetto-corsa-github-runner` inspect them. CI checks include
`go mod tidy -diff`,
`go tool -modfile=tools/actionlint/go.mod actionlint`, and
`go tool -modfile=tools/govulncheck/go.mod govulncheck -show verbose ./...`.
`deploy.sh` skips runners that already exist, so to rebuild runner N on a new
image, remove it as described above and run `./runner/deploy.sh --count 3`
again; rebuild one runner at a time so CI keeps capacity. Outbound access remains
unrestricted until the [outbound allowlist design](#outbound-allowlist-design)
is rolled out.

Record the date of each weekly or monthly pass as a `### Changed` line in
`CHANGELOG.md`, for example "Runner maintenance pass: image rebuilt, baseline
re-checked."
