# Assetto Corsa Hosting Platform

A self-hosted gaming platform for running, managing, and improving private Assetto Corsa matches.

## Our Mission

Make it practical to host your own Assetto Corsa games with the people you trust, without depending on a subscription for the hosting experience.

This project brings useful components together behind one platform: game-server hosting, private match management, in-house mods, team communication, and race leaderboards. The goal is to harness the compute you already control while keeping operations reliable enough for serious in-house use.

## What We Want to Enable

- **Own-hosted game servers**: Run and manage Assetto Corsa matches on infrastructure you control.
- **Private matches**: Create trusted environments for friends, clubs, and teams.
- **In-house mods**: Develop and distribute approved modifications through a controlled platform workflow.
- **Team communication**: Integrate private voice communication, with Discord considered for early team audio support.
- **Race improvement**: Record race results and expose leaderboards that help teams analyze progress and compete constructively.
- **Data portability**: Give users ownership of exportable performance data for future analysis and AI-assisted coaching.
- **Operational confidence**: Use monitoring, quality gates, formal lifecycle checks, testing, and secure infrastructure foundations from the beginning.

## Why Self-Hosting

Self-hosting gives teams and enthusiasts a way to avoid recurring platform subscriptions, use existing compute, control networking and access, and keep private matches under their own administration.

Self-hosting still has real operational responsibilities: updates, networking, storage, security, backups, and server reliability. This project takes those requirements seriously rather than presenting one-click hosting as a magic solution.

## Enterprise Mindset

Although the initial target is a small team or group of friends, the platform is being designed with an enterprise foundation:

- Identity and tenant isolation.
- Role-based administrative access.
- Reproducible infrastructure and deployments.
- Private CI/CD with required quality gates.
- Structured logging and Prometheus metrics.
- Fleet-managed monitoring configuration.
- TLA+ lifecycle modeling, mutation testing, integration testing, and real-server smoke tests.
- Explicit failure states, recovery actions, audit evidence, and low-noise telemetry.
- Incremental delivery of complete components instead of a disposable prototype.

## Platform Direction

The proof of concept starts with a Go-based lifecycle service for one Assetto Corsa server process on a Windows host. This provides a testable first experience for starting, stopping, retrying, and observing a real game server.

Linux virtual machines are the intended service-provider target for scalable, repeatable hosting. Their Assetto Corsa runtime compatibility and operating benefits must be validated before they replace the proof-of-concept host model.

The broader platform direction includes:

1. Reliable local server lifecycle management.
2. Private host and network reachability setup.
3. A team-admin control surface.
4. A read-only tenant statistics dashboard.
5. OIDC-based identity and server-enforced tenant isolation.
6. Fleet-managed Grafana Alloy observability.
7. VictoriaLogs and VictoriaMetrics for operational data.
8. Mod distribution and private communication integration.
9. Leaderboards and future performance analysis.

## Component Principles

- **Admin operations are controlled**: Only authorized platform team members manage hosting infrastructure and instance lifecycle.
- **Tenant information is scoped**: Users see only their workspace and approved statistics.
- **Public exposure is deliberate**: Private networking is preferred; public port forwarding is explicit rather than automatic.
- **One solid component at a time**: Each increment should include working behavior, UI updates when applicable, tests, and operational evidence.
- **Users retain useful data**: Future exports and performance data are designed to remain portable and user-controlled.

## Project Status

This repository is currently in the design and proof-of-concept stage. It contains architecture and product design documentation rather than a complete hosted platform implementation.

Relevant design documents:

- [Platform proof of concept](docs/assetto-corsa-hosting-design.md)
- [Private GitHub Actions and quality gates](docs/github-actions-quality-gates-design.md)
- [Private runner setup and operations](docs/private-github-runner.md)
- [User onboarding](docs/user-onboarding-design.md)
- [Web interface](docs/web-user-interface-design.md)
- [Grafana Alloy monitoring](docs/grafana-alloy-monitoring-design.md)
- [Polished onboarding UI](docs/onboarding-ui-design.md)
- [Changelog](CHANGELOG.md)

## Repository Goals

The near-term implementation goal is to deliver a complete, reliable first component: a host-side Go service that controls one Assetto Corsa process and presents a clear, tested lifecycle UI.

Later components will expand toward cloud status, team onboarding, in-house mod distribution, private communication, leaderboards, and performance insights.

## Contributing

Contributions should preserve the platform's core boundaries:

- Keep infrastructure actions limited to authorized administrators.
- Keep tenant data isolated server-side.
- Prefer portable interfaces over runtime-specific implementation inside the core.
- Add tests that prove behavior, not only happy paths.
- Avoid collecting user-performance data or private communication data without a clear purpose and consent model.
- Keep operational complexity visible and documented.

## License

License details have not been selected for this project yet.
