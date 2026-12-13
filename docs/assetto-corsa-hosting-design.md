# Assetto Corsa Hosting Platform Proof of Concept

> **Status (2026-12-12).** Still holds: `hostd` lifecycle service, outbound-only agent, serialized idempotent lifecycle, Tailscale-first game traffic, CI gates. Reversed or parked (issue #132): the rejection of platform-managed credentials is reversed by built-in local accounts (PR #138, OIDC now optional), and Proxmox/VM-per-tenant hosting is parked in favor of bring your own server (issue #47, issue #49). North star and the full list: [the Linux VM platform design](linux-vm-platform-design.md).

## Summary

Build the first component as a Go-based Windows host lifecycle service for one Assetto Corsa server process, with a local-only UI for start, stop, retry, and observed status. Windows is the immediate proof-of-concept runtime; Linux VMs are the intended service-provider hosting target for scale, subject to a feasibility review of game-server compatibility and provider operations. Keep lifecycle orchestration behind a portable process adapter so the Windows proof does not preclude a Linux host implementation. The host process is the source of truth: commands are serialized and idempotent, and the UI reports Running only after the process is observed ready (alive, and past its configured readiness check when one is set). Later components add an outbound-authenticated host agent, a cloud control plane, and an OIDC-protected tenant panel that shows only each tenant's own instance status. Private game traffic should use Tailscale; manual public port forwarding is a separate, explicit opt-in for networks where Tailscale is unavailable. CI must check a bounded TLA+ lifecycle model, service-to-UI integration behavior, targeted mutation tests, and low-noise lifecycle telemetry. From the first Go component, GitHub Actions should run on an isolated private Linux self-hosted runner and make Go, integration, formal, mutation, and security checks required pull-request gates. See [the GitHub Actions quality-gates design](github-actions-quality-gates-design.md) for runner trust and network controls. The first increment does not include tenant control actions, multi-instance hosting, mods, or cloud configuration backups.

The multi-tenant direction (Linux VMs on self-hosted Proxmox) is in [the Linux VM platform design](linux-vm-platform-design.md), which reverses three decisions below.

## Terms

- **Tenant**: An account-bound customer who owns one or more hosted Assetto Corsa instances. Avoid: *unscoped user*, *shared account*.
- **Host agent**: The Windows application that controls the local game process and initiates an authenticated outbound connection to the cloud control plane. Avoid: *game server*, *public admin endpoint*.
- **Control plane**: The cloud service and tenant panel for identity, ownership, and instance status; it does not carry game traffic. Avoid: *game server*, *game traffic*.
- **Game process**: The native Assetto Corsa server process that hosts the live session on the Windows machine. Avoid: *host agent*.
- **Private game network**: Tailscale connectivity used for private player-to-server game traffic, with public connectivity kept as a separate explicit opt-in. Avoid: *public admin access*, *automatic port mapping*.
- **Performance data**: User-owned driving-session data intended for review and analysis; it is distinct from host operational logs and metrics. Avoid: *operational telemetry*.
- **Grafana Alloy**: The planned host-side collector for operational logs and Prometheus metrics. Avoid: *performance-data exporter*.

## Why

The goal is “to play Assetto Corsa with friends online” through a platform that “make[s] asetto corsa server hosting a one click experience by providing all components needed to play with friends online.” The proof of concept should establish a reliable host lifecycle first, then add tenant visibility and broader hosting offerings one component at a time. UI changes must reflect real component behavior, and tests must provide evidence beyond a happy-path demo.

## Locked Decisions

### Initial Runtime and Service-Provider Target

Run the immediate proof of concept on a Windows PC or Windows server with the Assetto Corsa server installed there. This keeps the first process-integration test close to the chosen runtime and avoids making cloud provisioning a prerequisite. The intended service-provider hosting target is Linux VMs for easier scaling. Before production deployment, review whether the dedicated server runs acceptably on Linux, whether a compatibility layer is required, and whether Linux VM images and operations actually simplify provisioning, patching, isolation, and support. The host still owns installation and network setup during the Windows proof of concept.

| Option | User experience | Correctness | Risk | Cost |
| --- | --- | --- | --- | --- |
| **A. Player's Windows PC or Windows server** | mixed | good | good | good |
| B. Player-managed Linux with a compatibility layer | mixed | mixed | mixed | good |
| C. Platform-provisioned managed cloud VM | good | mixed | poor | poor |

B lost as the immediate proof-of-concept runtime because it would add Linux compatibility questions before the lifecycle contract is validated; Linux VMs remain the intended provider-scale target and require the feasibility review above. C lost because platform-managed cloud provisioning and its recurring expense are not needed to validate the first component.

### Local host administration

The first lifecycle UI is local-only on the Windows host. It must not expose administrative controls to the public internet. Players connect to the game server separately from host administration. This gives up remote host operation: the host must use the machine running the service. The operator may explicitly opt in with `hostd -allow-tailnet` and a Tailscale `-listen` address to reach it over their tailnet; over Tailscale it then requires a password (`-admin-password-file`, HTTP Basic carried inside WireGuard), and hostd refuses to start on a non-loopback address without one. Loopback connections need no login. Public and LAN addresses stay refused.

| Option | User experience | Correctness | Risk | Cost |
| --- | --- | --- | --- | --- |
| **A. Local-only control UI** | mixed | good | good | good |
| B. Remotely accessible authenticated host UI | good | mixed | poor | mixed |
| C. Cloud UI sending commands to the host | good | mixed | poor | poor |

B lost because a remote admin endpoint expands the exposed surface. C lost for the first component because it adds a cloud command path and cost before local lifecycle control is proven. The later tenant panel is a separate read-only status surface, not a remote admin UI.

### Tenant status scope

The tenant panel will show status for a tenant's own instances; the host starts and stops the server. Tenant onboarding, team-provided mods, and cloud configuration backups are future offerings. This intentionally separates visibility from remote control and keeps the first lifecycle component local.

| Option | User experience | Correctness | Risk | Cost |
| --- | --- | --- | --- | --- |
| **A. View own instance status; host operates it** | good | good | good | good |
| B. View and start/stop own instance remotely | good | mixed | poor | mixed |
| C. Create, configure, and operate instances end to end | good | mixed | poor | poor |

B lost because remote lifecycle commands increase authority and require additional failure handling. C lost because onboarding, configuration, and operations would make the first tenant slice too broad.

### Host-initiated cloud connection

When tenant status is added, a Windows host agent initiates an authenticated outbound connection to the cloud service and reports instance status. The cloud service does not initiate a connection to an inbound host admin endpoint. This avoids requiring inbound connectivity for the control channel; the cloud service introduces recurring hosting and monitoring costs.

| Option | User experience | Correctness | Risk | Cost |
| --- | --- | --- | --- | --- |
| **A. Authenticated outbound host connection** | good | good | good | mixed |
| B. Cloud connects to an inbound host endpoint | mixed | mixed | poor | mixed |
| C. Keep the PoC local-only and defer tenant cloud status | poor | good | good | good |

B lost because it requires exposing a host endpoint. C lost because tenant status is part of the stated platform direction, even though its implementation follows the local lifecycle component.

### Individual identity

Use an external OpenID Connect (OIDC) identity provider for the tenant panel. Map a verified identity to tenant ownership. Start with one provider and one established OIDC library; do not build a custom credential system or chase multiple integrations. Select the concrete provider after the stack and deployment environment are implemented.

| Option | User experience | Correctness | Risk | Cost |
| --- | --- | --- | --- | --- |
| **A. External OIDC provider** | good | good | good | mixed |
| B. Platform-managed email and password accounts | mixed | mixed | mixed | good |
| C. Shared tenant invitation secret | poor | poor | poor | good |

B lost because operating credentials adds implementation and security responsibility. *(Reversed 2026-12-12: built-in local accounts with argon2id ship as the default, `appd -local-accounts`, PR #138, because a self-hosted community should not need an external provider. OIDC is optional.)* C lost because a shared secret does not provide individual identity or reliable tenant ownership. The OIDC integration effort remains a cost to manage by using one provider and a standard library.

### One instance per host initially

The first component manages one server instance per host. Keep its process boundary clean so multi-instance support can be added later. This bounds the lifecycle implementation and formal model but means the first host panel does not meet the eventual plural-instance experience by itself.

| Option | User experience | Correctness | Risk | Cost |
| --- | --- | --- | --- | --- |
| **A. One server per host in the PoC** | mixed | good | good | good |
| B. Multiple named processes per host immediately | good | mixed | mixed | mixed |
| C. One host per tenant, with no shared-host tenants | mixed | good | good | poor |

B lost because concurrent processes, per-instance configuration, and ownership would expand the first lifecycle component. C lost because it unnecessarily restricts later tenant hosting and increases host cost.

### Server-side tenant isolation

For the cloud tenant panel, resolve tenant ownership on the server from the verified identity. Scope every instance query and command to that ownership; never trust a tenant identifier supplied only by the browser. Add a test proving a different tenant cannot access an instance. This is a backend invariant, not a UI filtering rule.

| Option | User experience | Correctness | Risk | Cost |
| --- | --- | --- | --- | --- |
| **A. Server-resolved ownership and scoped access** | good | good | good | good |
| B. Trust browser-supplied tenant ID and filter in the UI | good | poor | poor | good |
| C. Shared account per tenant | mixed | poor | poor | mixed |

B lost because presentation-only filtering permits cross-tenant access through direct requests. C lost because shared accounts remove individual identity and meaningful ownership checks.

## Routine Choices

- **First component**: A complete server lifecycle slice with a process adapter and matching local UI for start, stop, and status.
- **Runtime progression**: Use Windows machines for the immediate proof of concept. Target Linux VMs for service-provider hosting and scalability after validating game-server compatibility and confirming that Linux operations simplify provider work. Keep lifecycle orchestration portable across the two runtimes.
- **Stack**: Go across the Windows host agent and cloud API, with Go-rendered local and tenant UIs. The user stated, “golang all the way.” A specific UI rendering library is not selected.
- **Private game connectivity**: Prefer Tailscale for private player-to-server traffic so users do not expose game traffic publicly by default.
- **Shared-network fallback**: Include documented manual public port forwarding as a separate explicit opt-in for networks where Tailscale cannot be used. Show reachability diagnostics. Do not use UPnP or a platform-managed game relay in the first version. Public game access must not expose administrative controls.
- **Lifecycle state contract**: Serialize start/stop commands, make repeated commands idempotent, and show Running only after observing the process ready. Do not report the requested state as though it were the observed state.
- **Automatic start**: Keep manual start as the default. `hostd -auto-start` requests one server start when the host app launches; it does not automatically retry a later server failure.
- **Content Manager downloads**: hostd writes AssettoServer's `cfg/cm_content/content.json` (v0.0.54 format: `{"cars": {"<id>": {"url", "version"}}, "track": {"url", "version"}}`) from an operator-owned `cfg/hostd-downloads.json` that maps car and track ids to links. AssettoServer reads it only at startup and only with `EnableServerDetails: true`, so hostd regenerates it before every Start. Legal rule: hostd never hosts files and offers only links the operator entered, ideally the author's own download. Kunos content is never offered (players own it through Steam), content marked Do not share (rips from other games) is never offered, and an id not found in the content folder is refused because its origin cannot be checked. Content Manager installs from the link itself, so it must be a direct archive or a share link Content Manager resolves (Google Drive, Mega, Dropbox, OneDrive, MediaFire, Yandex Disk); a plain web page will not install.
- **Readiness**: A launched process stays Starting until it reports ready. With a configured ready pattern (`hostd -ready-log`), ready means a line of the server's output matched it; without one, ready means the process started. A process that exits before it is ready is Failed, not Running. A process that does not report ready within the readiness timeout (`-ready-timeout`, default 60 seconds) is killed and shown as Failed with a not-ready reason. On a real Windows host, `-ready-log 'Server invite link'` marked AssettoServer ready, and two players then joined a practice session over Tailscale with Content Manager using the Tailscale invite link.
- **Match setup**: `hostd` edits the match (track and layout, cars, max players, sessions, server name) from the local screen, offering only installed content and re-checking every choice on the server. Applying rewrites only the changed keys of `server_cfg.ini`, regenerates the `entry_list.ini` slots, and keeps `.bak` copies. A running server is restarted to pick it up: Stop, wait for the exit, save, Start, wait for Running. The files change only after the old process has exited. One change runs at a time and lifecycle buttons pause meanwhile. A restart that does not reach Running leaves the new files in place and offers a one-click restore of the previous ones; it does not roll back on its own, because the operator may want to read the failure first. A slot that changes car gets the car's first skin folder.
- **Discord ready notification**: Optionally post the captured server invite to a Discord webhook configured by `HOSTD_DISCORD_WEBHOOK`, with an optional voice-channel invite (`-discord-voice`).
- **Unexpected process exit**: Show Failed with available exit details and wait for an explicit Retry action. Do not restart indefinitely or automatically loop on a persistent failure.
- **Operational telemetry**: Emit structured logs for accepted commands and actual state transitions; capture counters and durations for start/stop outcomes. Do not emit a log for every routine process-status poll.
- **Future observability**: Add a Grafana Alloy agent on the host to collect operational logs and Prometheus metrics. Select export destinations, retention, and tenant-scoped access when the observability backend is designed.
- **Future performance-data portability**: Let users save their own driving-performance data in a documented, versioned, machine-readable format suitable for later AI-agent analysis and reviews. Keep this data separate from Alloy's operational logs and metrics.
- **TLA+ scope**: Model one host process, including start/stop requests, observed process state, retries, and failure transitions, plus the agent channel in front of it: Start/Stop frames from appd run from hostd's bounded queue through the same supervisor transition table as local commands, connections break and reconnect (newest wins), and appd's view goes Unknown without a session, without a status on it, or on a stale heartbeat. CI checks the lifecycle invariants and the channel invariants: the operator is never shown Running unless that attempt was observed ready, a silent or disconnected VM is shown Unknown, and no command id is applied twice. A seeded variant in which appd resends commands after a reconnect is checked in CI to fail on `CommandAppliedAtMostOnce`, so the model is known to catch it. Results are lost with the connection, so a failed send means the outcome is unknown, not that the command did not run. Extend the model as later multi-tenant components are delivered.
- **Integration proof**: Run automated service-to-UI integration tests through a fakeable process adapter so tests can prove state changes and UI status together. Keep a real Assetto Corsa server smoke test opt-in on Windows for the proof of concept; after Linux feasibility is established, add a Linux VM smoke test before using that runtime for hosted tenants.
- **GitHub CI/CD**: Use one dedicated, long-lived private Linux VM runner, single-job concurrency, no inbound access, restricted outbound access, and no production-network route. Require maintainer approval before untrusted or first-time contributor code runs there; provide no PR secrets by default. Protect `main` with a ruleset requiring named checks and disallow ordinary direct pushes.
- **Quality and security gates**: From the first Go component, require formatting, `go vet`/lint, Go tests including race checks, service-to-UI integration tests, bounded TLA+ model checking, targeted lifecycle mutation testing, Go vulnerability scanning, dependency review, and secret scanning. Use read-only GitHub token permissions by default and pin third-party Actions to full commit SHAs. See [the GitHub Actions quality-gates design](github-actions-quality-gates-design.md) for implementation and trust-boundary details.
- **Cloud control plane and tenant panel**: These are later components. The cloud tenant panel is read-only for instance status in the initial scope; the host owns start/stop actions.

## Verified Facts

- The repository began with only a README containing the one-click Assetto Corsa hosting goal; it had no application framework, implementation, or existing tests to preserve.
- The user's intended later offerings include team-provided mods and cloud configuration backups.
- The user plans to use Tailscale for private connectivity and recognizes that shared spaces may not permit it.

## Risks

- A local `Running` status is not sufficient proof that friends can join. The UI must distinguish process state from network reachability and explain when a private or public route is unavailable.
- Shared networks may block Tailscale. The manual public fallback requires explicit host action and careful Windows Firewall/router guidance; it must not expose host administration.
- Tailscale participation and account enrollment may add setup steps for friends. The PoC does not yet define onboarding or route-sharing UX (#60).
- The cloud control plane and OIDC provider introduce recurring operational cost and an integration surface. The provider and deployment target are not selected (#44).
- Windows process supervision, installation prerequisites, process exit capture, and host-service permissions need validation against the actual Assetto Corsa dedicated server environment.
- Linux VM hosting is the intended provider-scale direction. Dedicated-server compatibility is verified: AssettoServer runs natively under hostd on Ubuntu 24.04 (#42). The operational benefit over Windows at fleet scale is not yet measured.
- The tenant panel must not display stale host state as current. Define heartbeat freshness and an Unknown/Offline presentation before implementing cloud status (#48).
- A TLA+ model checks its specified state space and properties; it does not by itself prove the Go implementation correct. CI must pair model checking with implementation integration tests and mutation testing.
- Operational logs and Prometheus metrics must not be conflated with driving-performance data. Export and AI-review features need explicit tenant ownership, privacy, and retention boundaries (#84, #86).
- A persistent self-hosted CI runner can retain state beyond its workspace, so cleanup alone is not a security boundary. Its maintenance and rebuild routine is in the [runner maintenance routine](private-github-runner.md#maintenance-routine) (#71).

## Tracked work

Plans and open questions live in GitHub issues.

- Cloud provider and cost: superseded by [the Linux VM platform design](linux-vm-platform-design.md), which chose self-hosted Proxmox.
- Linux feasibility: #42. Linux smoke test in CI: #54.
- OIDC provider and sign-in: #44.
- Host-agent enrollment and credentials: #48.
- Performance-data persistence and export: #84.
- Observability backend: #65.
- AI performance reviews: #86.
- Network details and firewall guidance: #56.
- Server installation and configuration: #47 (VM template) and #61 (existing servers).
- Reliability thresholds and CI duration: #72.
- CI runner operations: #71 and #78.
- Multiple instances per host: #74.
- Configuration backups: #63. Mods: #20.
