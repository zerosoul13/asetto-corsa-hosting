# Grafana Alloy Monitoring Design

## Summary

Use Grafana Alloy on each game host and separately in the control-plane environment for operational telemetry. Alloy will collect host and Go service health, process state, structured lifecycle logs, and Prometheus-compatible counters/histograms. It will not collect player identity or performance telemetry in this monitoring plane. The host collectors and control-plane collectors will push signals outbound to privately managed VictoriaLogs and VictoriaMetrics services, avoiding public scrape or log endpoints on game hosts.

Fleet configuration will use the pull-based Alloy remote configuration protocol. A self-hosted Alloy Fleet Manager is the preferred starting point for catalog-driven configuration, immutable pipeline versions, audit records, and host attribute selectors. Configuration catalog entries should cover endpoints, URLs, ports, process checks, and new-service templates. The exact catalog-default and override precedence remains deferred until implementation starts.

VictoriaLogs and VictoriaMetrics will run as bounded single-node services in the proof of concept, with backups and defined retention. Use lifecycle-failure and host-health alerts, and do not retain player-performance data in this system. Tenant labels may feed approved tenant-scoped summaries, but raw host logs and infrastructure diagnostics remain admin-only.

## Terms

- **Operational telemetry**: Host and Go-service health, lifecycle state, application logs, and Prometheus-compatible metrics. Avoid: *player telemetry*, *performance data*.
- **Fleet configuration**: Versioned Alloy pipeline configuration distributed through pull-based remote configuration to registered collectors. Avoid: *host log endpoint*, *inbound agent control*.
- **VictoriaMetrics**: The private central backend for Prometheus-compatible operational metrics. Avoid: *player performance storage*, *public scrape endpoint*.
- **VictoriaLogs**: The private central backend for operational logs. Avoid: *infrastructure log exposure*, *tenant host diagnostics*.
- **Monitoring catalog**: Reusable, prefilled collector configuration entries for common endpoints, URLs, ports, process checks, and service types.
- **Effective configuration**: The validated result delivered to a collector after catalog defaults and any scoped overrides are resolved.

## Why

The platform needs operational evidence for host health, lifecycle transitions, service reliability, and alerting. It also needs a controlled way to roll monitoring configuration out across Windows hosts, Linux hosts, the control plane, and future services. Alloy should be configured centrally through Fleet Management, use a catalog of vetted defaults, and avoid copying ad hoc configuration between machines.

## Locked Decisions

### First monitoring signal scope

Collect host and Go service health: CPU, memory, disk, process state, service logs, lifecycle logs, and Prometheus counters/histograms. Leave player names, chat, packets, and consent-based driving-performance telemetry outside this observability plane.

| Option | User experience | Correctness | Risk | Cost |
| --- | --- | --- | --- | --- |
| **A. Host, service, lifecycle, and Prometheus health signals** | good | good | good | good |
| B. A plus game logs and player telemetry | mixed | mixed | poor | poor |
| C. Resource metrics only | mixed | poor | mixed | good |

B lost because broad game/player collection would expand privacy and storage scope before a performance-data consent model exists. C lost because it omits the application and lifecycle evidence needed to diagnose server-control failures.

### Collector placement

Run Alloy per game host for host, process, and lifecycle telemetry, and run separate Alloy instances in the control-plane environment for service and container telemetry. Do not rely on central SSH polling or expose host collectors publicly.

| Option | User experience | Correctness | Risk | Cost |
| --- | --- | --- | --- | --- |
| **A. Alloy per host plus Alloy in the control plane** | good | good | good | mixed |
| B. Cloud-only Alloy with remote host scraping | mixed | mixed | poor | good |
| C. Central Alloy and SSH polling | poor | poor | poor | mixed |

A was selected because signals originate in different administrative domains and host-initiated collection avoids inbound host endpoints. Its weakest axis is cost: every host and control-plane environment requires agent operation.

B lost because remote host scraping weakens the host-initiated network boundary. C lost because SSH polling adds credentials, broad access, and operational fragility.

### Central export backend

Push operational logs and Prometheus-compatible metrics outbound to privately managed VictoriaLogs and VictoriaMetrics endpoints. Hosts must not expose public scrape or ingestion endpoints.

| Option | User experience | Correctness | Risk | Cost |
| --- | --- | --- | --- | --- |
| **A. Private VictoriaLogs and VictoriaMetrics** | good | good | good | good |
| B. Host-local storage with central on-demand copying | poor | mixed | mixed | good |
| C. Public host scrape/log endpoints | mixed | poor | poor | mixed |

B lost because host-local storage fragments the source of truth and makes central operations dependent on host availability. C lost because it exposes game-host infrastructure endpoints.

### Proof-of-concept storage topology

Start with single-node VictoriaLogs and VictoriaMetrics services, bounded retention, and tested backups. Move to distributed or clustered deployment only after scale and availability requirements justify the operational cost.

| Option | User experience | Correctness | Risk | Cost |
| --- | --- | --- | --- | --- |
| **A. Single-node bounded services with backups** | good | good | mixed | good |
| B. Distributed clusters immediately | mixed | good | good | poor |
| C. Managed Loki/Mimir first | mixed | mixed | mixed | poor |

B lost because clustered Victoria operation adds substantial cost and complexity before the POC has measured volume. C lost because it replaces the selected Victoria direction with a managed provider expense before the need is proven.

### Tenant isolation

Validated tenant and instance labels may feed approved tenant-scoped summaries, but raw host logs and infrastructure diagnostics remain admin-only. Tenant dashboards must enforce isolation in the backend rather than by filtering visible UI elements alone.

| Option | User experience | Correctness | Risk | Cost |
| --- | --- | --- | --- | --- |
| **A. Validated labels plus server-side tenant scoping** | good | good | good | mixed |
| B. Signed-in users can view all telemetry with UI filtering | mixed | poor | poor | good |
| C. No tenant labels and admin-only dashboards | poor | mixed | mixed | good |

B lost because UI filtering does not protect the backing telemetry query. C lost because it prevents useful future tenant summaries and forces all instance information into the admin plane.

## Routine Choices

- **Fleet configuration**: Evaluate the self-hosted OSS Alloy Fleet Manager, which uses Alloy's native pull-based remote configuration protocol and does not require inbound control ports on collectors.
- **Pipeline versioning**: Use immutable or append-only configuration versions with operator audit records and rollback.
- **Collector identification**: Enroll collectors with host identity and validated local attributes for fleet selectors.
- **Catalog**: Maintain reusable catalog entries for endpoints, URLs, ports, process checks, and service templates.
- **Catalog lifecycle**: Catalog entries must include schema, defaults, validation rules, version, owner, and release status. Operators can extend a catalog entry for a new service rather than starting from arbitrary text.
- **Effective configuration**: Before deployment, show the effective configuration for each matched collector and validate Alloy syntax.
- **Retention**: Keep operational retention bounded. Player-performance data is not stored in VictoriaLogs or VictoriaMetrics.
- **Alerts**: Initial alerts cover lifecycle failures, process crash/restart, disk pressure, host health, service availability, and ingestion failures.
- **No noisy polling**: Avoid one log record per routine status poll. Emit lifecycle transitions and command outcomes as structured events.
- **Control plane operator**: The fleet manager, VictoriaLogs, and VictoriaMetrics should be deployed with private network access, OIDC/RBAC, backups, and health checks.
- **Talos/Kubernetes**: The alloy-operator can remain a deployment option for cluster-managed collectors; it does not replace host enrollment or remote Windows/Linux collector configuration.

## Verified Facts

- Alloy Fleet Manager is an independent Apache-2.0 community project implementing Grafana Alloy's `collector.v1.CollectorService` remote-configuration protocol.
- It supports pull-based `remotecfg`, named pipelines, collector attribute selectors, immutable pipeline versions, UI audit mutation, Terraform, and CLI workflows.
- Its documented non-goals include staged/canary rollouts, per-collector mTLS, and built-in manager self-observability.
- The repository is a public GitHub mirror; the source repository and release infrastructure are outside GitHub.
- VictoriaLogs and VictoriaMetrics were selected as the private operational log and metric backends.

## Risks

- A community fleet manager may become unmaintained or have supply-chain, authentication, or upgrade issues. Production use requires source/release provenance review, pinned artifacts, vulnerability review, and documented upgrades.
- Alloy remote configuration can make a collector deliver logs or metrics without clear effective-policy provenance. Require pipeline versions, collector attributes, audit records, and effective-config previews.
- Pull-based remote configuration can leave stale or unreachable collectors. Track fleet enrollment, last check-in, configuration version, and last successful signal ingestion.
- VictoriaMetrics or VictoriaLogs single-node deployments need tested restore procedures and enough disk capacity. Backups alone are not evidence of recoverability.
- Operational labels and log fields can leak tenant identifiers or host details. Treat label cardinality, log redaction, and tenant scoping as a quality gate.
- Broad process or endpoint catalogs can collect secrets or sensitive network information. Validate catalog fields and redact credentials or authentication material.
- Player telemetry and operational telemetry must remain separate; adding performance fields to Alloy pipelines would blur privacy, retention, and export ownership boundaries.

## Deferred

- **Catalog inheritance**: Define whether overrides apply at catalog, fleet, environment, host-group, and collector scope; choose precedence, merge behavior, conflict handling, effective-config rendering, and direct-edit policy. Reopen before authoring the first production pipelines.
- **Fleet authentication**: Select credentials, enrollment approval, collector identities, key rotation, and mTLS or equivalent transport protection.
- **Fleet rollout control**: Add staged/canary deployment or defer because the selected OSS manager does not currently provide it.
- **Victoria retention values**: Set exact metrics/log retention periods, storage limits, backup cadence, and restore objectives after measuring volume.
- **Victoria deployment details**: Choose container/systemd/Kubernetes packaging and the control-plane location.
- **Alert routing**: Define notification channels, severity, deduplication, escalation, and quiet windows.
- **Dashboard tenancy**: Define server-side authorization and allowed tenant summary fields before exposing operational data to tenants.
- **Windows/Linux packages**: Define Alloy installation, upgrades, service supervision, configuration validation, and host unregistration for each runtime.
- **Catalog sources**: Decide whether the catalog is maintained in PostgreSQL, Git, or both, and which process/endpoint types ship in the initial version.
- **Observability of fleet and storage**: Add health metrics and alerts for the Fleet Manager, VictoriaLogs, VictoriaMetrics, and their storage layers.

## Open Threads

- The monitoring catalog requirement is settled, but the exact inheritance precedence and effective configuration merge rules remain unresolved.
