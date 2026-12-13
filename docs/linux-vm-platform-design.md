# Linux VM Platform Design

> **Status (2026-12-12).** North star: a group runs a game server somewhere it controls, such as the owner's own PC (Windows or Linux), a spare PC or a remote server. They install `hostd` there with Tailscale configured, and all friends join that same server over the same tailnet (Tailscale node sharing of the `hostd` machine is the recommended way). `hostd` dials out to `appd` and reports host information, and `appd` shows it in the portal. Later `appd` collects game telemetry (race results from the server, and per-player lap telemetry uploaded from each player's PC, issue #148) and offers opt-in AI review to improve lap times (issue #86). The platform is self-hosted and community-only.
>
> **Still holds:** `appd` and outbound-only `hostd`, owners operating their own server, `hostd -client`, Tailscale game traffic, SQLite storage, the milestones M1 to M4 outcomes.
> **Parked:** Proxmox provisioning and one VM per tenant (milestone "Later · Hosted", issue #47, issue #49, issue #74). **Reversed:** see [Reversed decisions](#reversed-decisions), items from issue #132.

## Summary

Grow the single-host proof of concept into a multi-tenant platform. Each tenant gets its own Linux VM on self-hosted Proxmox. The VM runs the same `hostd` that runs on Windows today, managing one AssettoServer process. A new Go application server (`appd`) owns identity, tenants, teams, VM provisioning, matchmaking and the portal. `hostd` on each VM dials out to `appd` and never exposes an admin endpoint. Players install the same `hostd` binary on their own PC and run it with `-client`. Client mode signs the player in and publishes their installed cars and tracks, which matchmaking compares. Players race with Assetto Corsa and Content Manager as they do today, joining the tenant VM's game ports over Tailscale.

This design supersedes three decisions in [the proof-of-concept design](assetto-corsa-hosting-design.md). Those decisions are listed under [Reversed decisions](#reversed-decisions).

## Terms

- **App server (`appd`)**: The Go service for sign-in, tenants, teams, approvals, provisioning, instance commands, matchmaking and the portal. It never carries game traffic. Avoid: *control plane* as a separate service, *cloud*.
- **Tenant VM**: One Proxmox VM per tenant, cloned from the platform template, running `hostd` and AssettoServer. Avoid: *shared host*.
- **Agent channel**: The authenticated connection that `hostd` opens to `appd`. Status flows up and commands flow down over it. Avoid: *remote admin endpoint*.
- **Client**: `hostd -client` on a player's PC. It signs the player in and publishes their content inventory. It runs no game server. Avoid: *second binary*.
- **Template**: The versioned Proxmox VM template that provisioning clones. It is built from a recipe in this repository. Avoid: *golden image* edited by hand.

## Topology

```
player PC ── hostd -client ── HTTPS (OIDC) ──────────────► appd (Proxmox VM)
player PC ── AC / Content Manager ── Tailscale ──┐            │  ├─ tenants, teams, approvals (SQLite)
                                                 │            │  ├─ matchmaking (inventories)
                                                 ▼            │  └─ Proxmox API: clone, start, destroy
                                   tenant VM (Linux) ◄────────┘
                                   ├─ hostd ── agent channel (outbound) ──► appd
                                   └─ AssettoServer + content
```

## Locked decisions

### Runtime: Linux VMs on self-hosted Proxmox

> **Parked (2026-12-12).** Bring your own server is the shipped path. Kept as the plan if hosting returns (issue #47, issue #74).

| Option | Ops | Cost | Licensing risk | Result |
|---|---|---|---|---|
| **Linux VMs on self-hosted Proxmox** | good | good | good | **Selected** |
| Linux VMs at a cloud provider | good | poor | poor | Rejected |
| Windows hosts per tenant | poor | mixed | good | Rejected |

Self-hosted Proxmox keeps the game content on the operator's own hardware for the operator's own community. A cloud provider adds recurring cost, and it makes the platform look like a commercial redistributor of Kunos content. Windows hosts need a license each and are harder to clone and patch. Linux must still pass the feasibility gate (#42) before tenants use it.

**Licensing boundary:** the platform serves the operator's own community. Opening it to the public as a paid service needs its own licensing review first.

### Tenancy unit: one VM per tenant

> **Parked (2026-12-12).** Tenants enroll their own VM, PC or container instead (issue #49). Kept as the plan if hosting returns.

| Option | Isolation | Fits `hostd` today | Cost | Result |
|---|---|---|---|---|
| **One VM per tenant** | good | good | mixed | **Selected** |
| Several tenants' servers on one VM | mixed | poor | good | Rejected for now |
| Containers on one VM | mixed | mixed | good | Rejected for now |

The VM boundary isolates tenants without new code, and `hostd` already manages exactly one server. Packing tenants densely needs `hostd` to manage several servers, which the proof-of-concept design deferred. Revisit density when VM cost, not isolation, becomes the limit.

### Instance control: tenant owners run their own server

| Option | Experience | Authority | Result |
|---|---|---|---|
| **Owner and team admins start, stop and set up their tenant's server through `appd`** | good | scoped | **Selected** |
| Read-only tenant panel, platform admins operate | poor | narrow | Rejected |
| Direct access to `hostd`'s screen on the VM | mixed | broad | Rejected |

A one-click platform where players can't start their own match fails the north star. Every command is checked in `appd` against the caller's tenant role, and `hostd` accepts commands only over its authenticated agent channel. VM-level actions (provision, resize, destroy) stay platform-admin only.

### Control path: `hostd` dials out

> **Updated (2026-12-12).** Servers now join by pairing code instead of a credential delivered through cloud-init (see [Reversed decisions](#reversed-decisions)). The outbound-only rule is unchanged.

`hostd` opens the agent channel to `appd` with a per-VM enrollment credential. `appd` sends commands down that connection. `appd` never connects in to a VM. This keeps the outbound-only decision from the proof-of-concept design, and a VM needs no inbound admin port. The credential is minted when `appd` provisions the VM, delivered through cloud-init, and revocable in `appd`.

### Provisioning: clone a versioned template through the Proxmox API

> **Parked (2026-12-12).** Proxmox provisioning is on the backburner (issue #47, issue #49). Kept as the plan if hosting returns.

| Option | Repeatable | Speed | Result |
|---|---|---|---|
| **Clone a template built from a repo recipe, configure by cloud-init** | good | good | **Selected** |
| Install everything on each new VM at boot | mixed | poor | Rejected |
| Hand-maintained template | poor | good | Rejected |

`appd` talks to Proxmox through a provisioner port with one Proxmox adapter. Tests use a fake adapter, as the lifecycle tests already do. The template recipe (packages, `hostd` systemd unit, AssettoServer install) lives in the repository, so a rebuilt template is reviewable.

### Existing servers: the same installer adopts them

`deploy/linux/install.sh` installs `hostd` and AssettoServer on any existing Linux server, and it is safe to re-run. The template recipe (#47) runs the same script, so a cloned VM and an adopted server end up identical. Adopting a server into `appd` then only needs an enrollment credential minted by a platform admin and passed to `hostd -agent` (#48). Provisioning (#49) is one way to get a tenant VM, not the only one. See [Deploy to an existing Linux server](../deploy/linux/README.md).

### Players: `hostd -client`, not a second binary

Issue #18 asks for one binary. In client mode `hostd` skips the server lifecycle. It signs the player in to `appd` with the OIDC device flow and uploads the installed-content inventory that `hostd` already builds (#29). Matchmaking runs in `appd` over those inventories. That retires the earlier choice of the host's `hostd` as matchmaking hub with Tailscale WhoIs identity, which doesn't extend to many tenants.

### Game network: Tailscale, shared per tenant VM

| Option | Player setup | Exposure | Result |
|---|---|---|---|
| **Each tenant VM joins the platform tailnet and is shared to its players** | one Tailscale invite | private | **Selected** |
| Public game ports forwarded from the operator's router | none | public | Opt-in only |
| Players join the platform tailnet | heavy | private | Rejected |

Tailscale device sharing exposes one VM, not the network, and the existing invite link (#14) already generates it. Public forwarding stays the explicit opt-in that the proof-of-concept design defines.

### Storage: SQLite in `appd`

One `appd` instance with SQLite (a pure-Go driver, no cgo) holds users, tenants, teams, approvals, VMs and inventories. Back it up as a file. Move to Postgres only when more than one `appd` instance is needed.

## Reversed decisions

| Proof-of-concept decision | Replaced by | Why |
|---|---|---|
| One host per tenant rejected for cost | One VM per tenant | Isolation with no new code. Density comes later. |
| Tenant panel is read-only; the host operates the server | Owners and team admins operate their own server through `appd` | Players must be able to start their own match. |
| Matchmaking hub is the host's `hostd`, identity from Tailscale WhoIs | Matchmaking in `appd`, identity from OIDC | It doesn't scale past one host. |

### Reversed 2026-12-12 (issue #132)

| Earlier decision | Replaced by | Reference |
|---|---|---|
| Tenant VMs are provisioned on Proxmox, one VM per tenant | Bring your own server. Provisioning is parked (milestone "Later · Hosted") | issue #132, issue #47, issue #49, issue #74 |
| Per-VM enrollment credential minted by `appd` and delivered through cloud-init | Pairing by code: `hostd` prints a code and an owner claims it in the portal under Servers → Add server. Copying credentials by hand still works for automation | PR #136, PR #137, PR #145, PR #147 |
| OIDC is required for sign-in | Built-in local accounts (`appd -local-accounts`, argon2id). OIDC is optional | PR #138 |
| Platform admins come from `-platform-admins-file` | First admin through a one-time bootstrap token, then `appd admin grant`. The file flag is deprecated | PR #135 |
| Agent channel needs appd-held TLS | Accepts appd-held TLS, a trusted TLS proxy (`-trusted-proxy`) or plain http between tailnet addresses. Browser sign-in still needs HTTPS | PR #134 |
| Hosting access needs a request and platform-admin approval | Paused behind `-hosting-requests` (default off). Table and code are kept for if provisioning returns | issue #133, PR #139 |

Everything else stands: OIDC as an option (one provider), server-side tenant isolation, outbound-only agent, serialized idempotent lifecycle, Tailscale-first game traffic, and the CI gates.

## Tracked work

Each milestone ends in something a person can use. Issues and their order live on GitHub.

- [M1 · Your group's Linux server](https://github.com/zerosoul13/asetto-corsa-hosting/milestone/1)
- [M2 · Accounts, tenants and teams](https://github.com/zerosoul13/asetto-corsa-hosting/milestone/2)
- [M3 · One-click server per tenant](https://github.com/zerosoul13/asetto-corsa-hosting/milestone/3)
- [M4 · Play together](https://github.com/zerosoul13/asetto-corsa-hosting/milestone/4)

## Verified facts

- On 2026-12-11, AssettoServer 0.0.54 (linux-x64) ran natively under `hostd` v0.1.1 on an Ubuntu 24.04 Proxmox VM (2 vCPU, 4 GB) with the operator's Windows config unchanged. The operator joined over Tailscale with Content Manager. systemd restarted `hostd` after `kill -9`, and `systemctl stop` stopped the game server cleanly (#42).
- AssettoServer needs `server_cfg.ini` and `entry_list.ini`, and an `ADMIN_PASSWORD` of at least 8 characters. With no `content/` folder it needs `IgnoreConfigurationErrors.MissingCarChecksums: true`, and it regenerates `data_track_params.ini`.

## Tracked decisions

- OIDC sign-in is implemented in `appd` (#44) with the provider decided there: Autentico, self-hosted, behind standard OIDC. Browsers use authorization code with PKCE and a server-side session; `hostd -client` uses the device flow and presents a bearer access token.
- Proxmox access and template content: #49.
- Car checksums without a `content/` folder: #53.
- Tailscale for tenants: #60.
