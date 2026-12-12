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

The current proof of concept is a Go-based `hostd` service for one Assetto Corsa server process on a Windows host. It provides lifecycle controls, readiness-aware startup, optional auto-start, reachability checks, join links, and an installed-content inventory. It also runs on Linux: AssettoServer and `hostd` were validated on an Ubuntu 24.04 Proxmox VM, where a player joined over Tailscale (#42).

Linux virtual machines are the intended service-provider target for scalable, repeatable hosting. The runtime works on Linux. The multi-tenant platform built on it is described in [the Linux VM platform design](docs/linux-vm-platform-design.md).

## Roadmap

- [M1 · Your group's Linux server](https://github.com/zerosoul13/asetto-corsa-hosting/milestone/1): a group runs its own Assetto Corsa server on Linux.
- [M2 · Accounts, tenants and teams](https://github.com/zerosoul13/asetto-corsa-hosting/milestone/2): people sign in, own a tenant, and join teams.
- [M3 · One-click server per tenant](https://github.com/zerosoul13/asetto-corsa-hosting/milestone/3): a tenant gets its own server without operator hand-work.
- [M4 · Play together](https://github.com/zerosoul13/asetto-corsa-hosting/milestone/4): matchmaking, community maps, and team voice.
- [M5 · Operate the platform](https://github.com/zerosoul13/asetto-corsa-hosting/milestone/5): the operator can observe and run the fleet.
- [M6 · Race results and improvement](https://github.com/zerosoul13/asetto-corsa-hosting/milestone/6): race results, leaderboards, exports, and reviews.
- [Delivery pipeline](https://github.com/zerosoul13/asetto-corsa-hosting/milestone/7): CI and runner quality gates.

Work is tracked in GitHub issues and milestones. Design docs record decisions and why; they don't keep task lists. New ideas start as an issue.

## Component Principles

- **Admin operations are controlled**: Only authorized platform team members manage hosting infrastructure and instance lifecycle.
- **Tenant information is scoped**: Users see only their workspace and approved statistics.
- **Public exposure is deliberate**: Private networking is preferred; public port forwarding is explicit rather than automatic.
- **One solid component at a time**: Each increment should include working behavior, UI updates when applicable, tests, and operational evidence.
- **Users retain useful data**: Future exports and performance data are designed to remain portable and user-controlled.

## Project Status

This repository contains a working host-side proof of concept alongside design documentation for the broader hosted platform. The current `hostd` capabilities include:

- Start, stop, and retry a server process; report `Running` only after its configured ready signal. `-auto-start` optionally starts the server when `hostd` starts.
- A local admin screen with server and network reachability status, copyable internet and Tailscale join links, and installed car/track inventory classified as Kunos, third-party, or do not share.
- Loopback-only `/metrics` endpoint with lifecycle transition counters and readiness/stop duration histograms.
- Optional admin-screen access over Tailscale with `-allow-tailnet`; `-listen tailnet:PORT` resolves this host's Tailscale IPv4 address and requires that opt-in and `-admin-password-file`.
- A Linux deployment for an existing server: `deploy/linux/install.sh` installs `hostd` and AssettoServer as a systemd service. See [Deploy to an existing Linux server](deploy/linux/README.md).
- A tag-triggered release workflow that publishes Windows and Linux `hostd` artifacts with SHA-256 checksums.
- `appd`, the application server for the hosted platform, exists as a skeleton: flags, JSON logs, `/healthz`, graceful shutdown, a SQLite store with migrations and optional OIDC sign-in. It has no other product features yet, and release builds publish it for Linux only.
- `hostd -agent <appd url> -agent-credential-file <file>` dials out to `appd` and keeps one authenticated agent channel: status and heartbeats go up, start and stop commands run through the lifecycle supervisor, and apply commands update the match configuration. See [Agent channel](#agent-channel).
- Required quality gates on the private runner, with pinned CI tools, lifecycle model checks, and an on-demand Podman runner.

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

### Sign-in with OIDC

`appd` signs users in with any standard OpenID Connect provider and keeps no passwords. The platform's provider is [Autentico](https://github.com/eugenioenko/autentico), self-hosted; switching providers changes the issuer URL and client settings, not code. Sign-in is off unless `-oidc-issuer` is set.

1. In Autentico, register a client for `appd` with the redirect URI `<public-url>/auth/callback`. Put its secret in an owner-only file.
2. Register a second, public client for `hostd -client` (for example `hostd-cli`) with the `urn:ietf:params:oauth:grant-type:device_code` grant enabled and token endpoint auth method `none`.
3. Start `appd`:

```sh
install -m 600 /dev/null /etc/appd-oidc-secret
printf '%s\n' 'the-client-secret' > /etc/appd-oidc-secret
appd -db /var/lib/appd/appd.db -tls-cert /etc/appd/cert.pem -tls-key /etc/appd/key.pem \
  -oidc-issuer https://auth.example.org -oidc-client-id appd \
  -oidc-client-secret-file /etc/appd-oidc-secret \
  -public-url https://appd.example.org -oidc-audience hostd-cli
```

| Flag | Meaning |
| --- | --- |
| `-oidc-issuer` | Provider issuer URL. Must be https (plain http only for loopback). Setting it turns sign-in on and requires the four flags below. |
| `-oidc-client-id` | The client registered for `appd`. |
| `-oidc-client-secret-file` | File holding the client secret. On Unix it must not be accessible by group or others (like `-admin-password-file`). Never a flag or environment variable. |
| `-public-url` | `appd`'s external https base URL. Used for the redirect URI and as the only `Origin` a browser write may come from. Serve `appd` over https at this address: either with `-tls-cert` and `-tls-key`, or through a TLS-terminating proxy (sign-in cookies are Secure, so plain http does not work). |
| `-oidc-audience` | `aud` that API access tokens must carry. Required, and it must differ from `-oidc-client-id`: the provider issues ID tokens with the client ID as audience, and appd also refuses bearer tokens that carry ID-token claims (`nonce`, `at_hash`). With Autentico, set it to the device client's ID: Autentico has no separate API audience and puts the requesting client's ID in each access token's `aud`. |

- Browsers: open `/login`. A failed or interrupted sign-in shows a retry page, never a blank error. `POST /logout` ends the session and needs a same-origin `Origin` header.
- Other programs: send `Authorization: Bearer <access token>` to `/api/`. `GET /api/me` returns the signed-in user's `id` and `name`.
- Players run `hostd -client login -appd https://appd.example.org -oidc-issuer https://auth.example.org -oidc-client-id hostd-cli`, which prints a verification URL and code, waits for approval, stores the token in the user config directory (mode 0600, or `-token-file`) and confirms it with `/api/me`. The access token the provider issues to that client must carry `aud` equal to appd's `-oidc-audience`; otherwise appd answers 401 to `/api/me`. Autentico does this when `-oidc-audience` is the device client's ID.
- Users are identified by the provider's issuer and subject. Email and name are display hints only.
- Signing in creates one personal tenant, with the user as its owner. `GET /api/tenants` lists only the authenticated user's tenants and roles; `GET /api/tenants/{id}` returns 404 for tenants they do not belong to.
- Bearer access tokens are verified offline against the provider's keys, so appd cannot revoke one before it expires (signing out ends only the browser session). Keep the provider's access-token lifetime short. Token expiry allows 30 s of clock skew.
- `/login` is limited to 20 requests a minute per client address (the connection's address; `X-Forwarded-For` is ignored, so behind a proxy all clients share the proxy's limit). The provider's key set is refetched at most every 30 s, so a key rotated at the provider can take that long to be accepted.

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

## Repository Goals

The first host-side component is implemented as a working proof of concept.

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
