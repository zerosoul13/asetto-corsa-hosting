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

### Changed

- Expanded the onboarding UI design to cover the complete visual system, layout hierarchy, responsive behavior, and component baseline.

### Documentation

- `docs/onboarding-ui-design.md`
