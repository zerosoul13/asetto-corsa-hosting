# Linux VM Platform Design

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

| Option | Ops | Cost | Licensing risk | Result |
|---|---|---|---|---|
| **Linux VMs on self-hosted Proxmox** | good | good | good | **Selected** |
| Linux VMs at a cloud provider | good | poor | poor | Rejected |
| Windows hosts per tenant | poor | mixed | good | Rejected |

Self-hosted Proxmox keeps the game content on the operator's own hardware for the operator's own community. A cloud provider adds recurring cost, and it makes the platform look like a commercial redistributor of Kunos content. Windows hosts need a license each and are harder to clone and patch. Linux must still pass the feasibility gate in [Rollout](#rollout) before tenants use it.

**Licensing boundary:** the platform serves the operator's own community. Opening it to the public as a paid service needs its own licensing review first.

### Tenancy unit: one VM per tenant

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

`hostd` opens the agent channel to `appd` with a per-VM enrollment credential. `appd` sends commands down that connection. `appd` never connects in to a VM. This keeps the outbound-only decision from the proof-of-concept design, and a VM needs no inbound admin port. The credential is minted when `appd` provisions the VM, delivered through cloud-init, and revocable in `appd`.

### Provisioning: clone a versioned template through the Proxmox API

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

Everything else stands: OIDC with one provider, server-side tenant isolation, outbound-only agent, serialized idempotent lifecycle, Tailscale-first game traffic, and the CI gates.

## Rollout

Each phase ends in something a person can use. Items within a phase that touch separate areas run in parallel.

1. **Foundations.** A Linux feasibility gate (AssettoServer and `hostd` on a Proxmox VM, two players join, systemd restart works), the `appd` skeleton, OIDC sign-in and log retention.
2. **Tenancy.** Personal tenants with server-side ownership, teams and invitations, and hosting-access approval.
3. **Tenant VMs.** The template recipe, the agent channel, the Proxmox provisioner, and the tenant server page (status, start, stop, match setup).
4. **Players.** `hostd -client` inventory publishing, group matchmaking, and community-map offers per tenant VM.

Later, not yet filed: race results and leaderboards, team voice, metrics and Alloy, config backups, and several servers per VM.

## Verified facts

- On 2026-12-11, AssettoServer 0.0.54 (linux-x64) ran natively under `hostd` v0.1.1 on an Ubuntu 24.04 Proxmox VM (2 vCPU, 4 GB) with the operator's Windows config unchanged. The operator joined over Tailscale with Content Manager. systemd restarted `hostd` after `kill -9`, and `systemctl stop` stopped the game server cleanly (#42).
- AssettoServer needs `server_cfg.ini` and `entry_list.ini`, and an `ADMIN_PASSWORD` of at least 8 characters. With no `content/` folder it needs `IgnoreConfigurationErrors.MissingCarChecksums: true`, and it regenerates `data_track_params.ini`.

## Open questions

- **OIDC provider.** Still unchosen. Choose it before the sign-in item starts.
- **Proxmox access.** Which API token, node and storage pool `appd` uses, and whether `appd` itself runs on the same cluster.
- **Template content.** How AssettoServer and the Kunos content get onto the template: SteamCMD with the operator's account, or copied from the operator's install.
- **Tailscale for tenants.** Whether each player needs their own Tailscale account, or the operator shares VMs to a tailnet the players already use.
