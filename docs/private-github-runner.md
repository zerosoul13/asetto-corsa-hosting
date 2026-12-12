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
2. Clone this repository and run `./runner/deploy.sh`.
3. Confirm the runner is online under **Settings > Actions > Runners**. Inspect
   its logs with `podman logs -f assetto-corsa-github-runner`.
4. Use the on-demand commands below after the initial deployment.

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

The initial `./runner/deploy.sh` registers and starts the runner. For later
sessions, run `./runner/start.sh` to bring the existing container online and
`./runner/stop.sh` to take it offline. Stopping preserves its GitHub
registration and state volume. Wait until GitHub reports the runner idle before
stopping; stopping a busy runner interrupts its current job.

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
host exposure, but outbound traffic is not restricted by this setup (tracked in #70). Apply a
host firewall policy that allows only required GitHub and dependency endpoints;
do not give this runner a route to production services. The job workflow is
not a required merge check until a repository ruleset requires the `Go checks`
status (tracked in #73).

## Operations

Use `podman ps` and `podman logs -f assetto-corsa-github-runner` to check the
container. The runner agent updates itself (it is not configured with
`--disableupdate`). For image patching and security-baseline reviews, follow
the [Maintenance routine](#maintenance-routine). To remove it, first remove the
runner from
**Settings > Actions > Runners**, then stop/remove the container and remove the
`assetto-corsa-github-runner-state` volume with Podman. Removing that volume
deletes the local runner registration.

## Maintenance routine

This is one persistent rootless-Podman runner labelled `self-hosted`, `linux`,
`x64`, and `ac-ci`. Its container has no systemd or sudo.

| Task | Interval | Owner |
| --- | --- | --- |
| Rebuild the runner image with OS security updates; act immediately on a critical CVE in the base image, Podman, or runner agent. | Weekly; immediately for a critical CVE. | Maintainer (@zerosoul13) |
| Confirm the runner is online in **Settings > Actions > Runners** and its agent self-updated to a supported version. A runner that falls out of GitHub's supported window stops getting jobs. | Monthly. | Maintainer (@zerosoul13) |
| Review and merge Dependabot pull requests (`.github/dependabot.yml`: action SHA pins and the `tools/*` Go modules). For an action, verify the new SHA matches its release tag. | Weekly. | Maintainer (@zerosoul13) |
| Re-check the fork-PR approval setting for all external contributors, active main ruleset and required checks, runner network isolation, and that pull_request jobs expose no secrets. | Monthly. | Maintainer (@zerosoul13) |
| Bump `.go-version`, which Dependabot does not track. | Monthly, or immediately for a govulncheck finding. | Maintainer (@zerosoul13) |

Existing commands: `./runner/deploy.sh` builds and deploys the runner on initial
setup; `./runner/start.sh` and `./runner/stop.sh` manage it; `podman ps` and
`podman logs -f assetto-corsa-github-runner` inspect it. CI checks include
`go mod tidy -diff`,
`go tool -modfile=tools/actionlint/go.mod actionlint`, and
`go tool -modfile=tools/govulncheck/go.mod govulncheck -show verbose ./...`.
`deploy.sh` refuses to run when the container already exists, so there is no
existing one-command rebuild for a deployed runner. The current setup does not
restrict outbound traffic; network isolation is tracked in #70.

Record the date of each weekly or monthly pass as a `### Changed` line in
`CHANGELOG.md`, for example "Runner maintenance pass: image rebuilt, baseline
re-checked."
