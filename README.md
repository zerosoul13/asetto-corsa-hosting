# Assetto Corsa Hosting Platform

Host private Assetto Corsa races for your friends, club or team on hardware you already own, with no hosting subscription.

You need your own copy of Assetto Corsa, and so does every player. This project runs the dedicated server ([AssettoServer](https://github.com/compujuckel/AssettoServer)) and makes it easy to operate. It does not replace the game.

## Why host it yourself

- **No monthly bill.** Use a spare PC, a home server or a Linux VM you already pay for.
- **Private by default.** Friends join over [Tailscale](https://tailscale.com), a private network, with no ports opened to the internet. Opening a public port is an explicit choice, never automatic.
- **You keep control.** Your server, your car and track list, your mods and your race data. Nothing is locked inside someone else's service.
- **One click for players, not one hour of setup.** A copyable join link, a server that reports Running only when players can actually connect, and clear messages when a network port is blocked.
- **Built like production software.** Every change passes required quality gates: tests, an enforced coverage and complexity ratchet, mutation testing, a formal TLA+ model of the server lifecycle, a smoke test against the real AssettoServer on Linux, dependency and secret scanning.

## What works today

**For a group running its own server (`hostd`, Windows or Linux):**

| Feature | What you get |
| --- | --- |
| Server control | Start, stop and retry from a web screen. "Running" means the server finished starting, not just that the process exists. Optional start on boot. |
| Join links | Copyable internet and Tailscale links for players. |
| Reachability check | Says which port or firewall rule is blocking players, and how to fix it. |
| Content inventory | Lists installed cars and tracks as official (Kunos), third-party, or do-not-share. |
| Match setup | Edit track, cars and sessions from the screen; the server restarts safely around the change. |
| Remote admin | The admin screen over Tailscale, behind a password. |
| Linux install | `deploy/linux/install.sh` installs `hostd` and AssettoServer as a systemd service. See [Deploy to an existing Linux server](deploy/linux/README.md). |
| Monitoring | Prometheus metrics for server starts, stops and time to ready. |
| Releases | Versioned Windows and Linux builds with SHA-256 checksums. |

**For the hosted platform (`appd`, Linux), the foundation is in place but has no screens yet:**

| Feature | What you get |
| --- | --- |
| Server connection | Each server dials out to `appd` over an authenticated, encrypted channel (no inbound ports). `appd` sees its status and can start, stop and reconfigure it. Credentials are revocable. |
| Sign-in | OpenID Connect sign-in, tested with the self-hosted [Autentico](https://github.com/eugenioenko/autentico) provider. Browser sign-in and `hostd -client login` from a terminal. |
| Backups | Online backup and safe restore of the `appd` database. |

## What's next

Progress is tracked in GitHub milestones. Each milestone ends in something a person can use.

| Milestone | Outcome | Status |
| --- | --- | --- |
| [M1 · Your group's Linux server](https://github.com/zerosoul13/asetto-corsa-hosting/milestone/1) | A group runs its own server on Linux; friends join over Tailscale. | Mostly done |
| [M2 · Accounts, tenants and teams](https://github.com/zerosoul13/asetto-corsa-hosting/milestone/2) | People sign in, get their own space, form teams, and request hosting. The first web portal screens. | In progress |
| [M3 · One-click server per tenant](https://github.com/zerosoul13/asetto-corsa-hosting/milestone/3) | An approved request gets a running server automatically, on Proxmox or an existing machine. | Foundation built |
| [M4 · Play together](https://github.com/zerosoul13/asetto-corsa-hosting/milestone/4) | Players publish what content they have; a group picks a car, track and event everyone can join. | Planned |
| [M5 · Operate the platform](https://github.com/zerosoul13/asetto-corsa-hosting/milestone/5) | Logs, metrics and alerts for every server, with tenant data kept separate. | Planned |
| [M6 · Race results and improvement](https://github.com/zerosoul13/asetto-corsa-hosting/milestone/6) | Results, leaderboards, data export, and opt-in driving reviews. | Planned |
| [Delivery pipeline](https://github.com/zerosoul13/asetto-corsa-hosting/milestone/7) | CI stays fast and trustworthy as the project grows. | Ongoing |

Design docs record decisions and why; they don't keep task lists. New ideas start as an issue.

## How it's built

- **Two programs.** `hostd` runs next to each game server and controls it. `appd` is the platform server: accounts, tenants, and the connection to every `hostd`.
- **Private networking first.** Servers dial out to `appd`; nothing needs an inbound port.
- **Tenant isolation on the server.** Ownership is always checked server-side, never taken from the request.
- **No passwords stored.** Sign-in goes through a standard OpenID Connect provider you host.
- **One solid piece at a time.** Each change ships working behaviour, tests and docs together.

Self-hosting still means owning updates, networking, storage, backups and security. This project makes those visible and documented instead of pretending they don't exist.

## Project status details

### Admin screen over Tailscale

> **Breaking change (#57):** earlier hostd builds accepted `-allow-tailnet` without a password. They now refuse to start until you add `-admin-password-file`. Loopback setups are unaffected.

The admin screen has no login on loopback, its default. To reach it over Tailscale, hostd requires a password:

```sh
install -m 600 /dev/null /etc/hostd-admin-password        # owner-only file
printf '%s\n' 'a-passphrase-of-12-or-more-characters' > /etc/hostd-admin-password
hostd ... -listen tailnet:8080 -allow-tailnet -admin-password-file /etc/hostd-admin-password
```

- Open `http://<tailscale-ip>:8080/` and sign in with any username (use `admin`) and that password. Connections that arrive on loopback, such as through `ssh -L`, never ask for it. hostd checks the address the connection arrived on, not the `Host` header, which a client can forge.
- The file must not be readable by group or others (hostd refuses to start otherwise, like ssh), holds at least 12 characters, and one trailing newline is ignored. The password is never a flag or environment variable, so it does not appear in `ps` or unit files.
- Without `-admin-password-file`, hostd refuses to start on any non-loopback `-listen`.
- HTTP Basic auth sends the password unencrypted. That is safe only because the one non-loopback address hostd accepts is a Tailscale IP, which WireGuard encrypts; hostd still refuses LAN and public addresses. Everyone with the password can control the server, so share it like a key.

### Agent channel

`hostd` never listens for `appd`; it dials out. A platform admin mints one credential per VM, `hostd` presents it, and `appd` takes the VM's identity from the credential, never from anything `hostd` sends.

```sh
appd agent mint -db /var/lib/appd/appd.db -name vm-1 > /etc/hostd-agent-credential   # printed once; only a SHA-256 hash is stored
chmod 600 /etc/hostd-agent-credential
hostd ... -agent https://appd.example.com -agent-credential-file /etc/hostd-agent-credential
appd agent revoke -db /var/lib/appd/appd.db -id <the part of the credential before the dot>
```

- `appd` must serve TLS itself (`-tls-cert`, `-tls-key`). With those flags the whole listener is TLS, including `/healthz`,, so health checks against that appd must use `https://`. It refuses the channel over plain HTTP. `-agent-insecure-http` exists for local development only. A TLS-terminating proxy is not supported yet. `hostd` refuses a plain `http://` `-agent` URL unless the host is loopback.
- `hostd` accepts `start`, `stop`, and `apply` commands. An apply command carries a `Match` JSON object with the `servercfg.Match` fields (`name`, `track`, `trackLayout`, `cars`, `maxClients`, `practice`, `qualify`, and `race`). hostd rejects unknown fields, more than 64 cars, or string values over 256 bytes, then uses the same config applier as the local `/config` form. Validation problems are returned without writing files; applying a valid match while the server is running stops and restarts it around the save. Apply is unavailable when hostd has no `-server-cfg`.
- `hostd` reconnects after a drop with exponential backoff (1 s up to 60 s, jittered). A revoked credential is refused on the next connect. `appd` refuses any command to a revoked VM and drops its channel at once, and otherwise closes a revoked VM's live connection within 30 seconds; until then its screen can still show the VM's last reported state.
- If `hostd` receives a command but `appd` gets no result after a disconnect or timeout, the outcome is unknown because the command may have run.
- A VM that stops sending heartbeats (15 s apart; silent for 45 s) is Unknown, never its last reported state.
- Not yet: an `appd` screen or API that shows VM state and sends commands (it needs sign-in, #44 onwards).

### Design documents

Relevant design documents:

- [Platform proof of concept](docs/assetto-corsa-hosting-design.md)
- [Linux VM platform](docs/linux-vm-platform-design.md)
- [Private GitHub Actions and quality gates](docs/github-actions-quality-gates-design.md)
- [Private runner setup and operations](docs/private-github-runner.md)
- [User onboarding](docs/user-onboarding-design.md)
- [Web interface](docs/web-user-interface-design.md)
- [Grafana Alloy monitoring](docs/grafana-alloy-monitoring-design.md)
- [Polished onboarding UI](docs/onboarding-ui-design.md)
- [Changelog](CHANGELOG.md)

## Contributing

Contributions should preserve the platform's core boundaries:

- Keep infrastructure actions limited to authorized administrators.
- Keep tenant data isolated server-side.
- Prefer portable interfaces over runtime-specific implementation inside the core.
- Add tests that prove behavior, not only happy paths.
- Avoid collecting user-performance data or private communication data without a clear purpose and consent model.
- Keep operational complexity visible and documented.

## License

No license has been chosen yet ([issue #76](https://github.com/zerosoul13/asetto-corsa-hosting/issues/76)). Until one is, the code is published for reading, but it is not licensed for reuse or redistribution.
