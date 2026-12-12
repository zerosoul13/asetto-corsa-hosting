# CI runner egress inventory

Inventory from the checked-in workflow, runner image, and scripts; no traffic was observed. Destinations marked **documented behaviour, not verified from repo** come from the named tool/action’s documented operation, not a URL in this checkout. Ports are destination ports.

| Host | Port | Needed by (job or step) | Evidence | Required or optional |
|---|---:|---|---|---|
| `github.com` | 443 | All CI jobs: checkout; `tla`: download TLA+ jar; `linux-smoke`: download the pinned AssettoServer release (`deploy/linux/assettoserver.env:3`, cached per runner in `$HOME/.cache/ac-smoke`); runner image build: download Actions runner; runner deployment: `gh` auth and repository URL | `.github/workflows/ci.yml:43,83,112,135,154,184,216,253,276,297,164`; `.github/workflows/release.yml:24`; `runner/Containerfile:17`; `runner/deploy.sh:29,81` | Required |
| `api.github.com` | 443 | Runner deployment: registration token; `release`: create GitHub release | `runner/deploy.sh:60-61`; `tools/release/main.go:19,149-155` | Required for runner deployment and release |
| `uploads.github.com` | 443 | `release`: upload release assets | `tools/release/main.go:188-215` uses the upload URL returned by the GitHub release API; **documented behaviour, not verified from repo** | Required for release |
| `*.actions.githubusercontent.com` | 443 | Runner agent: job/broker communication | Runner agent’s documented endpoints; **documented behaviour, not verified from repo** | Required |
| `pipelines.actions.githubusercontent.com` | 443 | Runner agent: job/pipeline communication | Runner agent’s documented endpoint; **documented behaviour, not verified from repo** | Required |
| `results-receiver.actions.githubusercontent.com` | 443 | Runner agent: send job results | Runner agent’s documented endpoint; **documented behaviour, not verified from repo** | Required |
| `codeload.github.com` | 443 | Checkout and downloading pinned workflow actions | GitHub archive delivery used by checkout/action retrieval; **documented behaviour, not verified from repo** | Optional/conditional |
| `objects.githubusercontent.com` | 443 | `tla`, `linux-smoke`, runner image build: redirected GitHub release downloads | Redirect target for release downloads; **documented behaviour, not verified from repo** | Optional/conditional |
| `release-assets.githubusercontent.com` | 443 | `tla`, `linux-smoke`, runner image build: redirected GitHub release downloads | Redirect target for release downloads; **documented behaviour, not verified from repo** | Optional/conditional |
| `go.dev` | 443 | All `setup-go` steps: Go 1.27.5 toolchain | `.go-version`; `setup-go` action downloads the requested Go distribution; **documented behaviour, not verified from repo** | Required if toolchain is not already available |
| `storage.googleapis.com` | 443 | All `setup-go` steps: toolchain mirror | `setup-go` documented toolchain mirror; **documented behaviour, not verified from repo** | Optional/conditional |
| `api.adoptium.net` | 443 | `tla`: `setup-java` Temurin 21 | `.github/workflows/ci.yml:157`; resolver/download behavior of `actions/setup-java`; **documented behaviour, not verified from repo** | Required if JDK is not already available |
| `proxy.golang.org` | 443 | Go module resolution in lint, test, integration, mutation, scorecard, vulncheck, dependency-review, secret-scan, and release jobs | Root `go.mod` and `tools/*/go.mod`; Go’s default module proxy; **documented behaviour, not verified from repo** | Required on module-cache miss |
| `sum.golang.org` | 443 | Go module checksum lookups in those jobs | Go checksum database default; **documented behaviour, not verified from repo** | Optional/conditional (for checksums not already recorded) |
| `vuln.go.dev` | 443 | `vulncheck` and `dependency-review`: `govulncheck` vulnerability database | `.github/workflows/ci.yml:261,286`; default `govulncheck` database endpoint; **documented behaviour, not verified from repo** | Required for vulnerability scans |
| `auth.docker.io` | 443 | Runner image build: authenticate to pull `ubuntu:24.04` | `runner/Containerfile:1`; Docker Hub registry behavior; **documented behaviour, not verified from repo** | Required if base image is not locally available |
| `registry-1.docker.io` | 443 | Runner image build: pull `ubuntu:24.04` | `runner/Containerfile:1`; Docker Hub registry behavior; **documented behaviour, not verified from repo** | Required if base image is not locally available |
| `archive.ubuntu.com` | 80 | Runner image build: `apt-get update` and install packages | `runner/Containerfile:10-11`; default Ubuntu 24.04 apt source behavior; **documented behaviour, not verified from repo** | Required for a fresh image build |
| `security.ubuntu.com` | 80 | Runner image build: Ubuntu security package index | `runner/Containerfile:10-11`; default Ubuntu 24.04 apt source behavior; **documented behaviour, not verified from repo** | Required for a fresh image build |

## Container runner only (label `ac-ci-container`)

The ephemeral container runner (see `docs/private-github-runner.md`) runs the `container-smoke` job, which builds `deploy/container/Containerfile` and starts the image. These destinations are needed **only by that runner** (container runner only); the standard `ac-ci` runners do not use them. The hosts already listed above for the runner agent, checkout, Go modules and the Docker Hub registry also apply to it. Same evidence conventions as above; the build files are those of PR #140 (issue #129).

| Host | Port | Needed by (job or step) | Evidence | Required or optional |
|---|---:|---|---|---|
| `pkgs.tailscale.com` | 443 | `container-smoke`: image build downloads the pinned Tailscale CLI tarball | `deploy/container/Containerfile` `tailscale-cli` stage (PR #140), sha256-checked after download | Required for the image build |
| `raw.githubusercontent.com` | 443 | `container-smoke`: image build downloads `data_track_params.ini` at a pinned commit | `deploy/container/Containerfile` `fetch` stage (PR #140), sha256-checked after download | Required for the image build |
| `github.com`, `release-assets.githubusercontent.com`, `objects.githubusercontent.com` | 443 | `container-smoke`: image build downloads the AssettoServer release named by `AS_URL` in `deploy/linux/assettoserver.env` (already listed above for `linux-smoke`; the release host is `github.com`, redirecting to the asset hosts) | `deploy/linux/assettoserver.env:3`; `deploy/container/Containerfile` `fetch` stage (PR #140), sha256-checked after download | Required for the image build |
| `registry-1.docker.io`, `auth.docker.io` | 443 | `container-smoke`: pull `golang:<version>-bookworm` and `ubuntu:24.04` as base images; runner image self-test pulls `alpine:3.20` (listed above for the runner image build) | `deploy/container/Containerfile` `FROM` lines (PR #140); `runner/lib.sh` self-test | Required if base images are not in the nested image store (they never are: its storage is wiped for every job) |
| `production.cloudflare.docker.com` | 443 | `container-smoke` and the self-test: Docker Hub serves image layers (blobs) from this CDN host | Docker Hub registry behaviour; **documented behaviour, not verified from repo** | Required with the Docker Hub pulls above |
| `archive.ubuntu.com`, `security.ubuntu.com` | 80 | `container-smoke`: `apt-get` inside the `ubuntu:24.04` build stages (`ca-certificates`, `curl`, `libicu74`); runner image variant build: `podman`, `uidmap`, `fuse-overlayfs` and related packages (listed above for the standard runner image) | `deploy/container/Containerfile` `apt-get` lines (PR #140); `runner/container/Containerfile` | Required for a fresh build |
| `proxy.golang.org`, `sum.golang.org` | 443 | `container-smoke`: `go mod download` inside the `golang` build stage (listed above for the Go jobs) | `deploy/container/Containerfile` `go mod download` (PR #140) | Required on module-cache miss; the nested build has no module cache, so every run |

Notes for the allowlist implementation (issue #70):

- The nested containers share the runner container's network, so one egress policy applies to the runner agent and to the builds alike. Podman forwards the proxy variables of its own environment into `RUN` steps (`--http-proxy`, on by default; documented behaviour, not verified here), so a proxy set on the runner container should cover the builds; check this when enforcement is rolled out.
- The Debian `bookworm` mirror (`deb.debian.org`) is not needed: the `golang` stage runs no `apt-get`.
- No traffic was observed for these rows; they come from reading the Containerfiles.

## Likely avoidable or not currently used

- The `tla` job downloads `tla2tools.jar` on each run (`.github/workflows/ci.yml:163-165`); it could be cached in the runner image, retaining the SHA-256 check.
- `setup-go` and `setup-java` may download toolchains on each runner if they are not preinstalled in the runner tool cache.
- Go module and checksum requests can be reduced with a prewarmed module cache or an internal proxy.
- Both workflows set `setup-go` `cache: false`; neither uses artifact/cache actions. The `dependency-review` job does **not** use `actions/dependency-review-action`; it runs `go mod verify` and `govulncheck` instead. No separate artifact/cache destination is identified for the current workflows.
- Docker Hub and Ubuntu package repositories are for building/deploying the runner image, not routine workflow-job traffic.

## IP-based filtering

GitHub’s IP ranges are published at <https://api.github.com/meta> and change over time; an IP-only firewall needs a process to refresh its rules. Host allowlisting is more stable, but the GitHub Actions runner’s documented wildcard endpoints still need to be accommodated.

## Scope notes

The workflows contain no `actions/dependency-review-action`, artifact upload/download, or cache action. The game server that `linux-smoke` starts makes outbound calls of its own while it runs (for example, AssettoServer looks up the host's public IP and downloads `data_track_params.ini` from GitHub); those must be allowed or the smoke test must tolerate their failure.

This inventory is the first step of #70. Enforcement (a host allowlist on the runner machine) is not in place yet.
