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
| Reachability check | Says which port or firewall rule is blocking players, and how to fix it. On Windows it also reads Windows Firewall and points at [`deploy/windows/firewall.ps1`](deploy/windows/README.md). |
| Content inventory | Lists installed cars and tracks as official (Kunos), third-party, or do-not-share. |
| Match setup | Edit track, cars and sessions from the screen; the server restarts safely around the change. |
| AI opponents | AI cars that race you, with five difficulties, using the separately installed RubberbandPlugin (AssettoServer 0.0.54). See [Race against AI](docs/race-against-ai.md). |
| Remote admin | The admin screen over Tailscale, behind a password. |
| Linux install | `deploy/linux/install.sh` installs `hostd` and AssettoServer as a systemd service. See [Deploy to an existing Linux server](deploy/linux/README.md). |
| Monitoring | Prometheus metrics for server starts, stops and time to ready. |
| Releases | Versioned Windows and Linux builds with SHA-256 checksums. |

**For the hosted platform (`appd`, Linux), some of it has screens:**

| Feature | What you get |
| --- | --- |
| Portal | A signed-in web portal with Overview, Servers, Team and Settings. The Servers page shows each server's live state and lets owners and admins start and stop it. |
| Server connection | Each server dials out to `appd` over an authenticated, encrypted channel (no inbound ports). `appd` sees its status and can start, stop and reconfigure it. Credentials are revocable. |
| Sign-in | Either built-in username and password accounts, for a small install that needs no separate provider, or OpenID Connect sign-in tested with the self-hosted [Autentico](https://github.com/eugenioenko/autentico) provider. Browser sign-in both ways; `hostd -client login` from a terminal needs OIDC. |
| Backups | Online backup and safe restore of the `appd` database. |

## Get started

Four steps take you from nothing to a signed-in portal with a connected game server. You need a Linux host for `appd` and a Linux server for `hostd` (they can be the same machine), and a binary of each from a [release](https://github.com/zerosoul13/asetto-corsa-hosting/releases).

**Why two programs?** `appd` is the portal: one place where your group signs in, sets up matches and starts races. `hostd` is the agent on each game PC: it runs the server and reports to the portal. Even a solo owner with one PC uses only the portal. The page `hostd` serves on that PC (`http://127.0.0.1:8080/` by default) is a local status page, with an offline fallback for when the portal is unreachable.

### 1. Run appd

`appd` is the platform server. The smallest setup signs people in with built-in accounts and needs no other service:

```sh
appd -local-accounts -public-url https://appd.example.com \
  -tls-cert /etc/appd/cert.pem -tls-key /etc/appd/key.pem
```

- **HTTPS is required.** Browser sign-in uses `__Host-`/`Secure` cookies, so give `appd` one of: its own certificate (above), or a TLS proxy such as Caddy or nginx with `-trusted-proxy 127.0.0.1/32`.
- **Tailnet only?** `tailscale cert` issues a real certificate for the machine's `.ts.net` name. See [Give appd HTTPS](deploy/linux/README.md#2-give-appd-https).
- **Run it as a service** with `deploy/linux/install-appd.sh`: [Deploy appd](deploy/linux/README.md#deploy-appd).

### 2. Redeem the bootstrap token

With no platform admin yet, `appd` prints a one-time token at startup:

```
Bootstrap token (shown once, valid for 24h0m0s): <token>
Redeem it at: https://appd.example.com/portal/bootstrap
```

Open that address, paste the token, choose a username and a password of 12 or more characters. You are now the first platform admin and signed in. The page then answers 404. Details: [Platform admins](#platform-admins).

### 3. Add users

On the `appd` host:

```sh
appd user add -db /var/lib/appd/appd.db -username alice   # prints a password once
```

Hand the password over; `appd user reset-password` issues a new one. Anyone you add gets a personal workspace and can create or join a team. More in [Local accounts](#local-accounts).

### 4. Connect a game server

On the Linux server that runs the game, install `hostd` and point it at `appd`, with no credential to copy:

```sh
sudo deploy/linux/install.sh --cfg my-server-cfg --agent-url https://appd.example.com
journalctl -u hostd -f    # shows: Pair this server: enter code ABCD-EFGH in the portal
```

In the portal, an owner opens **Servers**, then **Add server**, types the code, checks the hostname and source address, names the server and presses **Claim**. The server appears on the Servers page, where owners start and stop it. The code lasts 10 minutes and works once. Until it is claimed, the code also shows on the `hostd` status page; once paired, that page links to the portal. Details: [Pair a server with a code](#pair-a-server-with-a-code).

- On a tailnet, `--agent-url` can be `http://<machine>.<tailnet>.ts.net:8090` when `appd` listens on its tailnet address (`-listen <tailnet-ip>:8090`; the default is loopback only). Plain `http://` is accepted only for loopback and tailnet hosts, and covers servers only: browsers still need HTTPS.
- Without the installer, run `hostd -agent <url>` yourself; it saves the credential in `$STATE_DIRECTORY` (`/var/lib/hostd` under the shipped unit).
- To let friends join over Tailscale, see [Let friends join over Tailscale](docs/tailscale-friends.md).

### Advanced: sign in with an identity provider

Built-in accounts are all a group needs. If you already run an OpenID Connect provider, `appd` can sign people in through it instead, which also enables `hostd -client login` from a terminal: [Sign-in with OIDC](#sign-in-with-oidc).

### Advanced: other ways to connect

- **A credential instead of a code**, for automation: [Agent channel](#agent-channel) (`appd agent mint`) and [Enroll a server for a tenant](#enroll-a-server-for-a-tenant) (the enroll endpoint, with `install.sh --agent-credential-file`).
- **Which transports `appd` accepts** for the agent channel (TLS, trusted proxy, tailnet): [Agent channel](#agent-channel).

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
- **Passwords only with built-in accounts.** A one-group install signs in with usernames and passwords that `appd` hashes with argon2id and keeps itself. The hosted platform instead uses a standard OpenID Connect provider you host, and `appd` then stores no passwords at all.
- **One solid piece at a time.** Each change ships working behaviour, tests and docs together.

Self-hosting still means owning updates, networking, storage, backups and security. This project makes those visible and documented instead of pretending they don't exist.

## Codebase map

An interactive map of the codebase is published at <https://zerosoul13.github.io/asetto-corsa-hosting/>. It shows each subsystem, file, and web address with a plain-language name and one-line description, and how they connect, at several zoom levels.

The published page is the export at [docs/floorplan/index.html](docs/floorplan/index.html), a single self-contained file that also opens in any browser. It is generated with the floorplan tooling; ask for a floorplan refresh after code changes to regenerate it.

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

This is the reference for the channel and for credential-based enrollment. To connect a server the short way, see [Get started](#get-started).

`hostd` never listens for `appd`; it dials out. A platform admin mints one credential per VM, `hostd` presents it, and `appd` takes the VM's identity from the credential, never from anything `hostd` sends.

```sh
appd agent mint -db /var/lib/appd/appd.db -name vm-1 > /etc/hostd-agent-credential   # printed once; only a SHA-256 hash is stored
chmod 600 /etc/hostd-agent-credential
hostd ... -agent https://appd.example.com -agent-credential-file /etc/hostd-agent-credential
appd agent revoke -db /var/lib/appd/appd.db -id <the part of the credential before the dot>
```

- The agent channel carries a bearer credential, so `appd` accepts it only over a protected transport. Each of these is checked per connection, and anything else gets `403 TLS required`:
  - **TLS at `appd`**: `-tls-cert` and `-tls-key`. The whole listener is TLS, including `/healthz`, so health checks must use `https://`.
  - **A trusted TLS proxy**: `-trusted-proxy <CIDR>` (repeatable, or comma separated; `/0` is refused). A plain request is accepted only when its direct TCP peer is inside that CIDR and it sent `X-Forwarded-Proto: https`. `X-Forwarded-For` is never read. List only the proxy's own address, such as `127.0.0.1/32`: a wider range puts the credential on plain HTTP for every host in it. The proxy must pass `Connection: Upgrade` and `Upgrade` through, because the channel is an HTTP upgrade (Caddy's `reverse_proxy` does; nginx needs `proxy_http_version 1.1` plus `proxy_set_header Upgrade $http_upgrade` and `Connection "upgrade"`).
  - **The tailnet**: plain HTTP is accepted when both the connection's local and remote addresses are Tailscale addresses (`100.64.0.0/10` or `fd7a:115c:a1e0::/48`), because WireGuard already encrypts it. A LAN, public or loopback address on either end is refused. There is no flag: this is always on, and it adds no identity, since the credential still decides who the VM is.
  - `-agent-insecure-http` accepts everything and exists for local development only.

  `appd` logs which of these it accepts at startup. `hostd -agent` takes `https://`, or `http://` for a loopback host, a tailnet IP, or a MagicDNS `.ts.net` name; for plain `http://`, hostd also checks the address it actually dials and refuses anything but loopback or a tailnet IP. Browser sign-in is a separate matter and still needs HTTPS (its cookies are `__Host-`/`Secure`); this covers servers only.
- `hostd` accepts `start`, `stop`, and `apply` commands. An apply command carries a `Match` JSON object with the `servercfg.Match` fields (`name`, `track`, `trackLayout`, `cars`, `maxClients`, `practice`, `qualify`, and `race`). hostd rejects unknown fields, more than 64 cars, or string values over 256 bytes, then uses the same config applier as the local `/config` form. Validation problems are returned without writing files; applying a valid match while the server is running stops and restarts it around the save. Apply is unavailable when hostd has no `-server-cfg`.
- `hostd` reconnects after a drop with exponential backoff (1 s up to 60 s, jittered). A revoked credential is refused on the next connect. `appd` refuses any command to a revoked VM and drops its channel at once, and otherwise closes a revoked VM's live connection within 30 seconds; until then its screen can still show the VM's last reported state.
- If `hostd` receives a command but `appd` gets no result after a disconnect or timeout, the outcome is unknown because the command may have run.
- A VM that stops sending heartbeats (15 s apart; silent for 45 s) is Unknown, never its last reported state.
- Not yet: a match setup form on the portal's Servers page. The status and Start/Stop controls are there; the match editor comes with a later change ([issue #50](https://github.com/zerosoul13/asetto-corsa-hosting/issues/50)).

#### Enroll a server for a tenant

A platform admin binds a server to a tenant and gets its credential once:

```sh
curl -fsS -X POST https://appd.example.org/api/admin/tenants/7/servers \
  -H "Authorization: Bearer $ADMIN_TOKEN" -H 'Content-Type: application/json' \
  -d '{"name":"vm-1"}'
# {"id":"…","credential":"id.secret","install":"sudo deploy/linux/install.sh --agent-url … --agent-credential-file <path>"}
```

- `POST /api/admin/tenants/{id}/servers` takes a JSON body of exactly `name` (1 to 64 characters after trimming; unknown fields are rejected) and mints a credential bound to tenant `{id}`. The tenant must exist (404 otherwise). The response is the only time the credential is shown; `appd` stores just its SHA-256, returns `Cache-Control: no-store`, and never logs the secret. Deploy it to the server, e.g. `printf '%s\n' '<credential>' | sudo tee /etc/hostd-agent-credential && sudo chmod 600 /etc/hostd-agent-credential`.
- `DELETE /api/admin/servers/{agentID}` revokes a credential (204; 404 for an unknown id). The agents service drops a revoked server's channel at once. Both admin endpoints are platform-admins only; a signed-in non-admin gets 403.
- Tenant members read their own servers with `GET /api/tenants/{id}/servers`; anyone who is not a member gets 404. Each entry has `id`, `name`, `connected`, `state` (`Unknown` when the server is not reporting), `last_seen` when known, and staged enrollment `checks`: `connected` (pass when a channel is open), `ready` (pass when `Running`, otherwise `retry` with the reason), and `reachable` (reported as `retry`, "not reported over the channel yet", until hostd reports it). A revoked server leaves the list.
- To enroll during install, pass `--agent-url` and `--agent-credential-file` to `deploy/linux/install.sh`. It installs the credential as `/etc/hostd-agent-credential` (owner `acserver`, mode 0600) and adds `-agent URL -agent-credential-file /etc/hostd-agent-credential` to `hostd` through a systemd drop-in at `/etc/systemd/system/hostd.service.d/agent.conf`, so `hostd.service` itself is unchanged. The URL follows the same rule as `hostd -agent`: `https://`, or plain `http://` only for a loopback host, a tailnet IP or a `.ts.net` name. `--agent-url` alone pairs by code instead (see below). Re-running without the flags leaves an existing drop-in alone.

#### Pair a server with a code

Instead of copying a credential, run `hostd` with `-agent` and no `-agent-credential-file`:

```sh
hostd ... -agent https://appd.example.com
# Pair this server: enter code ABCD-EFGH in the portal, valid 10 minutes
```

- `hostd` dials `appd`'s pairing endpoint (`/agent/v1/pair`) under the same transport rules as the agent channel, prints the code, and waits. When someone claims it, `appd` mints a credential bound to the claimer's tenant and writes it down that same connection, once. `hostd` saves it as `agent-credential` (mode 0600, in a 0700 directory) in `-agent-state-dir` (default `$STATE_DIRECTORY`, else `<server-dir>/.hostd`) and carries on as a normal agent; a restart uses the saved file. If the code expires, `hostd` asks for a new one. `hostd` checks that it can write the state directory before it pairs. To pair again, delete the file. `-agent-credential-file` still works exactly as before and skips pairing.
- Codes are 8 characters of Crockford base32 (`ABCD-EFGH`; case, the dash, and `O`/`I`/`L` for `0`/`1` are forgiven), valid for 10 minutes, and good once. `appd` keeps pending pairs in memory only, as a keyed hash of the code, with at most 4 per source address and 64 in all (`429` beyond that). `appd` never lists them.
- Claim from the API as a tenant owner (or any platform admin, for any tenant). Both calls take a JSON body and answer a wrong, expired or used code with the same `404 {"error":"invalid or expired code"}`; each user gets 20 attempts a minute across both. Non-members get 404 and members who are not the owner get 403.

```sh
# 1. Confirm what is waiting (does not spend the code)
curl -fsS -X POST https://appd.example.org/api/tenants/7/servers/claim/lookup \
  -H "Authorization: Bearer $TOKEN" -H 'Content-Type: application/json' -d '{"code":"ABCD-EFGH"}'
# {"hostname":"gamebox","source_ip":"203.0.113.5","dialled_at":"2026-12-12T09:00:00Z"}

# 2. Claim it into the tenant
curl -fsS -X POST https://appd.example.org/api/tenants/7/servers/claim \
  -H "Authorization: Bearer $TOKEN" -H 'Content-Type: application/json' -d '{"code":"ABCD-EFGH","name":"vm-1"}'
# {"id":"…","name":"vm-1"}   (the credential goes to the server, not to you)
```

- The hostname is the server's own word and is only a hint; the source address and time are what `appd` saw. Pairing is trust on first use: whoever holds the code and claims it gets the server's connection, so confirm the source address before claiming. Behind a trusted proxy the source address is the one the proxy appended to `X-Forwarded-For`.
- In the portal, a tenant owner (or a platform admin) opens Servers, then *Add server*, types the code, checks the hostname, source address and dial time on the confirm screen, names the server and presses *Claim*. It uses the same checks and the same 20 attempts a minute per user as the API, and a wrong or expired code gives the same generic error. Members who are not owners do not see the button. `appd agent mint` and the enroll endpoint above keep working for automation.

### Sign-in: local accounts or OIDC

`appd` signs people in one of two ways, never both at once:

- **Local accounts** (default for a small, one-group install): `appd` keeps usernames and argon2id password hashes itself. No separate identity service to run. Turn it on with `-local-accounts` (issue #132).
- **OpenID Connect**: sign-in goes through a provider you host, and `appd` keeps no passwords. Turn it on with `-oidc-issuer`. This is what the hosted platform uses, and the only mode that issues API access tokens.

Either way the browser reaches `appd` over HTTPS: the session cookie is `__Host-`/`Secure`, so plain `http://` (except loopback, for development) does not work. `-public-url` is required in both modes.

#### Local accounts

```sh
appd -db /var/lib/appd/appd.db -tls-cert /etc/appd/cert.pem -tls-key /etc/appd/key.pem \
  -local-accounts -public-url https://appd.example.org
```

1. `appd` prints a one-time bootstrap token at startup, exactly as it does with OIDC. Open `<public-url>/portal/bootstrap` **without signing in**: the page is open to anyone while nobody is a platform admin, and it takes the token plus the username and password for the first account. One submission creates the account, makes it the platform admin and signs you in. The page then answers 404 forever.
2. Add everyone else from the command line on the `appd` host (no email, no self sign-up):

```sh
sudo -u appd appd user add -db /var/lib/appd/appd.db -username alice   # prints a 20-character password once
printf '%s' "$PASSWORD" | sudo -u appd appd user add -db /var/lib/appd/appd.db -username bob -password-stdin
sudo -u appd appd user reset-password -db /var/lib/appd/appd.db -username alice
sudo -u appd appd user list -db /var/lib/appd/appd.db
```

- Usernames are 3 to 32 characters of `a-z`, `0-9`, `_`, `.` and `-`, and are lower-cased, so `Alice` and `alice` are one account. Passwords are at least 12 characters. Neither is ever a command-line argument, so it does not show in `ps`.
- Passwords are hashed with argon2id (64 MiB memory, 3 passes, 2 threads) and a 16-byte random salt, stored as a PHC string, so the cost can be raised later without a migration. Only the hash is stored; a generated password is printed once and cannot be recovered.
- A local user is an ordinary user row with issuer `appd-local` and subject the lower-cased username, so tenants, teams, sessions, roles and platform admins work exactly as they do with OIDC.
- `/login` shows a username and password form. A wrong username and a wrong password give the same message and take the same time (an unknown username still pays for a password hash), so the page never reveals which usernames exist. Failed attempts are limited to 10 per address and 10 per username in 15 minutes.
- Signing out is `POST /logout`, as with OIDC.
- **Local accounts issue no API access tokens**, so `/api/` is browser-session only, and `hostd -client login` (the OIDC device flow) does not work. `GET /auth/callback` answers 404 with an explanation. Use OIDC if a terminal client needs to sign in.
- `-local-accounts` cannot be combined with `-oidc-*` or `-platform-admins-file`; `appd` refuses to start rather than guess which mode you meant. Grant platform admins with the bootstrap token, the bootstrap page's next step, or `appd admin grant`.

### Sign-in with OIDC

`appd` can also sign users in with any standard OpenID Connect provider, and then keeps no passwords. The platform's provider is [Autentico](https://github.com/eugenioenko/autentico), self-hosted; switching providers changes the issuer URL and client settings, not code. Sign-in is off unless `-oidc-issuer` is set. For a small install that would rather not run a provider, use [local accounts](#local-accounts) instead.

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

### Hosting requests

The request step is **off by default** until provisioning exists (issue #47, issue #49). Start `appd` with `-hosting-requests` (it needs sign-in) to turn it on; without the flag, none of the routes below or the portal's request form, Requests page and navigation link exist, and they answer 404. The `hosting_requests` table, the store and the approval code stay, so turning the flag on brings back exactly the behaviour described here.

A tenant owner or admin asks for hosting access with `POST /api/tenants/{id}/hosting-requests` and a JSON body of exactly `purpose` (1 to 500 characters) and `region` (one of `us-east`, `us-west`, `eu-west`, `eu-central`, `ap-southeast`); unknown fields are rejected. A tenant has at most one pending request (409 otherwise). Tenant members read their tenant's requests with `GET /api/tenants/{id}/hosting-requests`; anyone else gets 404.

Platform admins list requests with `GET /api/admin/hosting-requests?state=pending` and decide them with `POST /api/admin/hosting-requests/{id}/approve` or `/deny`. Deciding a request that is no longer pending is 409. Signed-in users who are not platform admins get 403.

Platform admins are rows in the `platform_admins` table, granted either by redeeming the one-time bootstrap token or with `appd admin grant`. They are never taken from a token claim or a request. See [Platform admins](#platform-admins).

Approval is committed first, then one event goes to the provisioner. If the event fails, appd logs it and the approval stays committed: undoing a human decision because a downstream consumer was down would be worse, and the provisioner can reconcile from the approved requests.

### Platform admins

A platform admin can approve hosting requests, enroll and revoke servers, and open the portal's Requests page. There are two ways to become one, and neither needs a restart.

**The first admin, from the bootstrap token (issue #132).** When `appd` starts with sign-in on and nobody is a platform admin yet (the table is empty and the old file is unset), it mints a one-time token, stores only its SHA-256 with a 24-hour expiry, and prints it once to stdout with the URL to redeem it. With local accounts the same page creates the first account, as described in [Local accounts](#local-accounts).

```
Bootstrap token (shown once, valid for 24h0m0s): <token>
Redeem it at: https://appd.example.org/portal/bootstrap
```

- The token is printed once and never logged again; the log line names only the URL. A token minted by an earlier start is replaced, so the newest is the only one that works.
- Sign in, open `<public-url>/portal/bootstrap`, paste the token and submit. On success, in one transaction, your user becomes a platform admin with `granted_by = bootstrap` and the token is spent. An expired, used or wrong token answers one generic error, and each user gets 5 attempts per 10 minutes.
- **The page answers 404 once any platform admin exists**, so it cannot be used to guess tokens after setup.

**Everyone after that, from the command line (issue #132).** `appd admin` edits the database directly, so `appd` need not be running:

```sh
appd admin list -db /var/lib/appd/appd.db                              # id, name, granted_at, granted_by
appd admin grant -db /var/lib/appd/appd.db -user 7                    # refuses an unknown user
appd admin revoke -db /var/lib/appd/appd.db -user 7                   # refuses one who is not an admin
```

Getting the user id: sign in once and read `id` from `GET /api/me`, or run `appd admin list` to see who is already an admin. A grant takes effect on the next request; there is nothing to restart.

**The `-platform-admins-file` flag is deprecated.** It still works for one release, read-only, so existing setups keep working: a user named there is a platform admin even with no table row. `appd` logs a deprecation warning at startup when the flag is set, and it is no longer needed to bootstrap. Move its identities across with `appd admin grant`, then drop the flag; it will be removed in a future release.

```sh
# old way, deprecated
install -m 600 /dev/null /etc/appd-platform-admins
printf '%s\n' 'https://auth.example.org|operator-subject' > /etc/appd-platform-admins
appd ... -platform-admins-file /etc/appd-platform-admins
```

### Portal

With sign-in on, `appd` serves a signed-in portal at `/portal/`: Overview, Servers, Team and Settings behind one persistent shell, plus, with `-hosting-requests`, a Requests page for platform admins (the request step is off by default, see [Hosting requests](#hosting-requests)). Signing in lands there, and an anonymous visit redirects to `/login`. Pages are server-rendered Go templates that work without JavaScript; [htmx](https://htmx.org) upgrades the hosting-access card and the request rows to partial updates.

- Navigation and actions come from your role in the current workspace, read from the database on every request: your personal workspace by default, or another one you belong to with `?tenant=<id>`. A member never receives controls for actions they cannot perform, and the matching requests are refused with 403. Settings, for example, is for owners and admins only.
- With `-hosting-requests`, platform admins get a Requests page at `/portal/admin/requests`: the pending hosting requests with the workspace, who asked, the purpose, region and date, and Approve and Deny buttons for each row. A pending, approved or denied filter narrows the list. The link appears in the navigation only for platform admins, which appd decides server-side from the database grant or the deprecated `-platform-admins-file`; everyone else gets 403, and deciding a request that is no longer pending shows "Already decided" with its state.
- With `-hosting-requests`, approving or denying from the portal goes through the same service call as `POST /api/admin/hosting-requests/{id}/approve`, so the approval event is emitted once, after the decision is committed, by one implementation.
- With `-hosting-requests`, the Overview shows hosting access (the state of the workspace's request, when it was decided, and for a denied request the reminder that the workspace may ask again) and, for owners and admins, the form to ask for it. The Team page is described below.
- A workspace switcher under the navigation lists every workspace you belong to, each linking to its Team page with `?tenant=<id>`. It appears only when you belong to more than one.
- The Servers page lists the workspace's enrolled servers: each one's name, the state the server last reported (never a state a command assumed), whether it is connected, and the three enrollment checks (`connected`, `ready`, `reachable`) with pass, fail or retry and a reason. A workspace with no server says so instead of inventing one. The status of every server refreshes every 5 seconds through `GET /portal/servers/status?tenant=<id>`, a fragment behind the same sign-in and membership check as the page, so only the status region changes and a result message on the card is not lost.
- Owners and admins get a Start and a Stop form on each server, labelled with the server's name. The buttons work without JavaScript; htmx upgrades them to swap that server's card in place. The role is re-read from the database on the post, so a member is refused with 403 even if they send it by hand; a server enrolled for another workspace is 404 and is never commanded. The result is stated plainly: `Start sent: <outcome>`, `Not sent: the server is not connected.`, `Sent, but no answer came back. It may have run; check the status.`, `Refused: this server's credential was revoked.`, `Busy: another command is still running.`, or `Refused: <reason>`. A command result never reads Running; only the observed state does.
- Each server card also shows what is installed, such as `343 cars · 50 tracks`, linking to `/portal/servers/<id>/content?tenant=<id>`: tracks (name, layout count, author) and cars (name, author), sorted by name, each with a Kunos or Third-party badge and a `q` text filter (issue #18). The list comes from `hostd -content-dir`: hostd scans the game's content folder and sends it to `appd` over the agent channel in chunks of at most about 32 KiB, once the scan finishes and again on every reconnect; `appd` bounds it (5000 cars, 2000 tracks, 50 layouts per track, strings clipped to 128 bytes), keeps the last complete list per server in memory, and shows "Content not reported" for a server that never sent one (no `-content-dir`). Only members of the server's workspace can open the page; anyone else gets 404. An `appd` older than this release closes the channel on the unknown `inventory` frame, so upgrade `appd` before running `hostd` with `-content-dir` and `-agent`.
- htmx 2.0.11 is vendored under `internal/app/portal/static/` and embedded in `appd`; it is never loaded from a CDN. Its SHA-256 is `d6fdc75f204e6bdefa99b69bf1e6d4ac69b8a364f77929f45c13476b4000f717`, recorded in `htmx.min.js.sha256` and pinned by a test, so the file cannot change silently.
- Every portal response sends `Content-Security-Policy` with `script-src 'self'` (no inline script, no `unsafe-eval`), `frame-ancestors 'none'`, `X-Content-Type-Options: nosniff` and `Referrer-Policy: same-origin`. Authenticated pages are `Cache-Control: no-store`.
- Accessibility: skip link, landmarks, visible focus, labelled controls, `aria-current` on the active navigation item, notices announced with `role="status"`/`aria-live`, and everything reachable by keyboard.

#### Team page

The Team page at `/portal/team` shows the workspace's team. It follows the same rule as every other page: the role is read from the database on each request, so the page only renders the controls that role may use, and the matching write is refused server-side anyway.

- **Your personal workspace** has no member list and cannot be invited to. The page says so and offers a *Create a team* form; creating one redirects to the new team's Team page (`/portal/team?tenant=<id>`).
- **A team** lists its members with their roles. Owners and admins also see a rename form and *Create invite link*. The invite link (`<public-url>/portal/invites/accept?token=<token>`, a read-only field you copy by hand) is shown on that one response only: it is never rendered again and never logged.
- **Remove** appears only where the service would allow it: an owner may remove anyone but themselves, an admin only plain members. Owners additionally get a role select (admin/member) per non-owner member, *Transfer ownership* and *Delete team*; both irreversible actions need a confirmation checkbox that the server also checks. Everyone except the owner gets *Leave team*.
- **Invitations** use `GET /portal/invites/accept?token=...`, which only shows a confirm form so that a mail scanner following the link cannot join; `POST` to the same path accepts the invite and redirects to the team. An expired, used or unknown token answers 404 with one message, *This invite link is not valid. Ask for a new one.*, and joining a team you are already in says *You are already in this team.* The token is echoed nowhere but the hidden field, is never logged, and the page is served with `Referrer-Policy: no-referrer`.
- Forms work without JavaScript; htmx swaps the same panel in place, and a write that changes workspace (`create`, `delete`, `leave`) answers htmx with `HX-Redirect`. A non-member opening a team's page gets 404.

### Teams

A team is a tenant of kind `team`; creating one makes the caller its only owner. Roles are ordered owner, admin, member, and are always read from the database for the signed-in user: no request body can grant a role or name another actor. A non-member asking about a team gets 404, never a hint that it exists; a member without the role gets 403.

| Endpoint | Who | What it does |
| --- | --- | --- |
| `POST /api/teams` `{name}` | any signed-in user | Creates a team (1 to 64 characters after trimming); the caller becomes owner. |
| `PATCH /api/teams/{id}` `{name}` | owner or admin | Renames the team. |
| `DELETE /api/teams/{id}` | owner only | Deletes the team, its memberships and its pending invites. |
| `GET /api/teams/{id}/members` | any member | Lists user id, name and stored role. |
| `POST /api/teams/{id}/invites` | owner or admin | Returns a one-time invite token and its expiry. |
| `POST /api/invites/accept` `{token}` | any signed-in user | Joins the team as a member. |
| `PATCH /api/teams/{id}/members/{userID}` `{role}` | owner only | Sets a member's role to `admin` or `member`. |
| `DELETE /api/teams/{id}/members/{userID}` | owner or admin | Removes a member; anyone may remove themselves except the owner. |
| `POST /api/teams/{id}/transfer` `{user_id}` | owner only | Hands ownership to an existing member; the old owner becomes admin. |

- An invite token is 32 random bytes, base64url encoded, valid for 7 days, and usable once. appd stores only its SHA-256 hash; the token appears in the response once and is never logged. An expired, used or unknown token all answer 404, and joining a team you already belong to answers 409 without spending the invite.
- Exactly one owner per team. The owner cannot leave without transferring ownership first (409), and nobody can demote or remove the owner by another route.
- Personal tenants are not teams: this API can never delete or rename one, and never issues an invite into one.

### Teams

A team is a tenant of kind `team`; creating one makes the caller its only owner. Roles are ordered owner, admin, member, and are always read from the database for the signed-in user: no request body can grant a role or name another actor. A non-member asking about a team gets 404, never a hint that it exists; a member without the role gets 403.

| Endpoint | Who | What it does |
| --- | --- | --- |
| `POST /api/teams` `{name}` | any signed-in user | Creates a team (1 to 64 characters after trimming); the caller becomes owner. |
| `PATCH /api/teams/{id}` `{name}` | owner or admin | Renames the team. |
| `DELETE /api/teams/{id}` | owner only | Deletes the team, its memberships and its pending invites. |
| `GET /api/teams/{id}/members` | any member | Lists user id, name and stored role. |
| `POST /api/teams/{id}/invites` | owner or admin | Returns a one-time invite token and its expiry. |
| `POST /api/invites/accept` `{token}` | any signed-in user | Joins the team as a member. |
| `PATCH /api/teams/{id}/members/{userID}` `{role}` | owner only | Sets a member's role to `admin` or `member`. |
| `DELETE /api/teams/{id}/members/{userID}` | owner or admin | Removes a member; anyone may remove themselves except the owner. |
| `POST /api/teams/{id}/transfer` `{user_id}` | owner only | Hands ownership to an existing member; the old owner becomes admin. |

- An invite token is 32 random bytes, base64url encoded, valid for 7 days, and usable once. appd stores only its SHA-256 hash; the token appears in the response once and is never logged. An expired, used or unknown token all answer 404, and joining a team you already belong to answers 409 without spending the invite.
- Exactly one owner per team. The owner cannot leave without transferring ownership first (409), and nobody can demote or remove the owner by another route.
- Personal tenants are not teams: this API can never delete or rename one, and never issues an invite into one.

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
