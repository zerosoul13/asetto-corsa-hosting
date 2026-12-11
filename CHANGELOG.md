# Changelog

## 2026-12-09

### Added

- Added the initial platform proof-of-concept design, including:
  - Windows for the immediate proof of concept and Linux VMs as the scalable hosting target.
  - Go across the host agent and cloud control plane.
  - Local-only host lifecycle administration and an eventual tenant dashboard.
  - Tailscale-first private game connectivity with a manual public-fallback option.
  - Grafana Alloy, VictoriaLogs, and VictoriaMetrics as future operational observability components.
  - Portability requirements for machine-readable driving-performance data and later AI review.
- Added a private GitHub Actions quality-gate design with:
  - A persistent, single-job Linux self-hosted runner.
  - Maintainer approval for untrusted pull requests.
  - Isolated networking and no production-network access.
  - Required Go, integration, TLA+, mutation, vulnerability, dependency, and secret checks.
  - GitHub rulesets enforcing pull-request checks and least-privilege workflow permissions.
- Added user-onboarding design artifacts covering account creation, personal tenant creation, operator-approved hosting access, OIDC, host enrollment, and tenant isolation.
- Added the web interface design for separate admin operations and tenant dashboards, including role enforcement, lifecycle state, stale-data handling, accessibility, and a 60-second minimum refresh interval.
- Added a Grafana Alloy monitoring design covering:
  - Alloy on game hosts and in the control-plane environment.
  - VictoriaLogs and VictoriaMetrics as private operational backends.
  - Pull-based fleet configuration and an OSS Alloy Fleet Manager evaluation.
  - Alloy pipeline catalogs for endpoints, URLs, ports, process checks, and service-specific extensions.
  - Single-node Victoria services with bounded retention and backups for the proof of concept.
  - Tenant-isolated approved summaries while keeping raw host logs admin-only.
  - Deferred catalog inheritance precedence and effective-configuration merge rules.

### Changed

- Clarified that instance lifecycle controls are restricted to platform administrators; tenant users receive a read-only statistics dashboard.
- Clarified that process state and network reachability are separate UI states.
- Clarified that missing or stale data is displayed as Unknown or with the last successful update time, never as zero.
- Clarified that tenant performance telemetry requires consent and is separate from operational logs and metrics.
- Clarified that the first monitoring catalog can provide vetted defaults and service-specific overrides through Fleet Management.

### Documentation

- `docs/assetto-corsa-hosting-design.md`
- `docs/github-actions-quality-gates-design.md`
- `docs/user-onboarding-design.md`
- `docs/web-user-interface-design.md`
- `docs/grafana-alloy-monitoring-design.md`

## 2026-12-10

### Added

- Added a polished onboarding UI design for:
  - A premium enterprise visual direction with balanced workspace density.
  - A persistent role-aware application shell and responsive navigation.
  - A centered, trustworthy OIDC sign-in surface.
  - Separate setup and read-only tenant dashboard sections.
  - Quiet precision styling, geometric humanist typography, and tabular numerals.
  - Icon-and-text semantic states with accessible recovery actions.
  - Near-white and cool-gray surfaces, crisp borders, minimal elevation, restrained motion, and reduced-motion support.
  - A small accessible component library with strict design tokens.
- Added the first Go component: the host lifecycle service for one Assetto Corsa server process (PR #2), including:
  - A lifecycle state machine (Stopped, Starting, Running, Stopping, Failed) defined as one transition table, with a single supervisor goroutine that serializes commands and process events.
  - Idempotent commands: a repeated Start or Stop does nothing, and events from an earlier process attempt are ignored.
  - No automatic restart: an unexpected exit shows Failed with exit details and waits for an explicit Retry.
  - Running only once the server reports ready, using a configurable log-line probe (`-ready-log`) and a timeout that kills a server that never becomes ready (`-ready-timeout`, default 60s).
  - An `os/exec` process adapter that stops the server gracefully, then kills it after a grace period. On Windows it kills at once, because Windows has no graceful stop signal for a console process.
  - The `hostd` binary with a local-only admin screen for Start, Stop, Retry, status, a failure banner, separate Reachability (Unknown until a probe exists), and recent transitions.
  - Local-only protections: loopback-only listening, Host-header checks against DNS rebinding, same-origin and CSRF checks on every command, and a strict Content Security Policy.
  - Structured logs for accepted commands and state transitions, with nothing logged for routine status reads.
  - Tests for the transition table, the supervisor, a real child process, and the HTTP handler. The UI was also checked in a headless browser and with axe accessibility checks.
- Added an explicit `hostd -allow-tailnet` opt-in to bind the unauthenticated admin screen to a Tailscale IP, with startup and page warnings; public and LAN addresses remain refused.

### Known limitations

- The Windows stop path and the recommended AssettoServer ready line (`Starting update loop with an update rate of`) are not yet verified on a real Windows host.
- hostd starts in Stopped and does not detect a server left running by an earlier hostd. Stopping hostd also stops the server.
- The admin screen has no login; local-only access is the whole access model.
- Reachability checks, start/stop metrics, and persistent transition history are not implemented yet.

### Changed

- Expanded the onboarding UI design to cover the complete visual system, layout hierarchy, responsive behavior, and component baseline.

### Documentation

- `docs/onboarding-ui-design.md`

## 2026-12-11

### Added

- Added a tag-triggered release workflow that publishes Windows and Linux hostd artifacts with SHA-256 checksums.
