# Deploy to an existing Linux server

Run `hostd` and AssettoServer on a Linux server you already have, such as a Proxmox VM or any x86_64 box. Players then join over Tailscale with Content Manager. Tested on Ubuntu 24.04 with `hostd` v0.1.1 and AssettoServer 0.0.54 (#42).

`install.sh` does every step below, and it is safe to run again to update or change the config. [Manual install](#manual-install) lists the same steps by hand.

## What you need

- An x86_64 Linux server with systemd and `apt-get`. Tested on Ubuntu 24.04 with 2 vCPU and 4 GB RAM. Other Ubuntu and Debian releases should work but are untested.
- SSH access as a user with sudo.
- Tailscale on the server and on each player's PC, so players can reach it.
- `git` on the server, and outbound HTTPS to GitHub. For a server without internet access, see [Offline servers](#offline-servers).

You don't need the game's `content/` folder on the server. The example config tells AssettoServer to skip car checksum checks; see [Cheat protection](#cheat-protection).

## Files

| File | What it is |
|---|---|
| `install.sh` | Installs or updates everything. Re-run it to apply changes. |
| `install-appd.sh` | Installs or updates `appd`, the platform server. See [Deploy appd](#deploy-appd). |
| `appd.service` | systemd unit for `appd`. Its flags come from `/etc/appd/appd.env`. |
| `examples/appd.env.example` | Template for `/etc/appd/appd.env`, with every flag sign-in and the agent channel need. |
| `agent-url.sh` | Helpers `install.sh` sources to check `--agent-url` and write the agent drop-in. |
| `hostd.service` | systemd unit. It runs `hostd` as the `acserver` user, which runs AssettoServer. |
| `examples/cfg/server_cfg.ini` | Server name, track, sessions, ports and passwords. |
| `examples/cfg/entry_list.ini` | One `[CAR_n]` slot per player. Players can only pick cars listed here. |
| `examples/cfg/extra_cfg.yml` | AssettoServer extras. Three lines are enough; every other key keeps its default. |

The examples run Magione with the Mazda MX-5 (`ks_mazda_miata`), which are Kunos content every player owns. AssettoServer recreates `data_track_params.ini` when it's missing, so you don't need it.

## Smoke-test hostd on Linux

From the repository root, run `bash deploy/linux/smoke-test.sh`. It builds hostd, downloads and checksum-verifies AssettoServer 0.0.54 (cached under `~/.cache/ac-smoke`), starts both without systemd, waits up to 90 seconds for **Running**, then checks that hostd and the game server stop cleanly. It enables .NET invariant globalization to avoid a `libicu` dependency where the runtime supports it; if AssettoServer still reports a missing ICU library, install the distribution's `libicu` package. Set `SMOKE_TIMEOUT` to change the readiness timeout or `SMOKE_CACHE` to change the download cache.

## 1. Get the files on the server

```bash
git clone https://github.com/zerosoul13/asetto-corsa-hosting
cp -r asetto-corsa-hosting/deploy/linux/examples/cfg my-server-cfg
```

## 2. Edit the config

- **`server_cfg.ini`:**
  - Set `ADMIN_PASSWORD`, at least 8 characters. AssettoServer refuses shorter ones, and the installer refuses the `CHANGE_ME` placeholder.
  - Set `PASSWORD` if players should need a password to join. Leave it empty for an open server.
  - Change `NAME`, `TRACK` and `CONFIG_TRACK` (the layout, empty for the default), and the sessions, as you like.
  - Keep `MAX_CLIENTS` equal to the number of slots in `entry_list.ini`.
- **`entry_list.ini`:** add or remove `[CAR_n]` slots. Number them from 0 with no gaps. `MODEL` is a car folder name, such as `ks_mazda_miata`.
- **`extra_cfg.yml`:** leave it as it is unless you know you need more.

An existing AssettoServer config works too, even one from Windows: copy its `cfg/` folder to the server instead. The installer reads only `server_cfg.ini`, `entry_list.ini` and `extra_cfg.yml`.

## 3. Install

```bash
sudo asetto-corsa-hosting/deploy/linux/install.sh --cfg my-server-cfg
```

The installer:

1. Checks the config first, and changes nothing if it is incomplete.
2. Installs `libicu`, which AssettoServer needs, and creates the `acserver` system user.
3. Downloads `hostd` (v0.5.5 by default, or `--hostd-version vX.Y.Z`), verifies it against the release's `SHA256SUMS`, and installs it to `/usr/local/bin/hostd`.
4. Downloads AssettoServer 0.0.54 for Linux, verifies its pinned checksum, and unpacks it to `/opt/assettoserver`.
5. Installs the config to `/opt/assettoserver/cfg/`, readable only by `acserver`, since it holds your passwords.
6. Installs and enables `hostd.service`, then starts it. `hostd` starts the game server.
7. Waits until `hostd` reports **Running**, then prints the invite links:

```
==> Running. Invite links (use the tailnet one over Tailscale):
    "invite":"https://acstuff.ru/s/q:race/online/join?ip=<public ip>&httpPort=8081"
    "tailnetInvite":"https://acstuff.ru/s/q:race/online/join?httpPort=8081&ip=100.x.y.z"
```

## 4. Join

- Open the **`tailnetInvite`** link in Content Manager. It uses the server's Tailscale address.
- The other link uses the public IP. It only works if the server's game ports are forwarded through your router: by default TCP and UDP 9600, plus TCP 8081 for HTTP.
- Friends need access to the server in Tailscale. In the Tailscale admin console, share the server's machine with them. That gives them access to this one machine, not your whole tailnet.

## Ports and firewall

| Port | Protocol | Used for | Needed when |
|---|---|---|---|
| 9600 | TCP | Game traffic | Players connect over Tailscale or the public internet |
| 9600 | UDP | Game traffic | Players connect over Tailscale or the public internet |
| 8081 | TCP | Join and lobby info read by Content Manager | Players use either invite link |
| 8080 | TCP, loopback only | hostd admin screen | Local access or an SSH tunnel; never open this port |

The game and HTTP ports come from `server_cfg.ini` (`TCP_PORT`, `UDP_PORT` and `HTTP_PORT`). If you change them, use the same ports in your firewall and router rules.

**Over Tailscale (the default):** no router forwarding is needed, but if the server runs a host firewall such as UFW, it must allow the ports on the `tailscale0` interface:

```bash
sudo ufw allow in on tailscale0 to any port 9600 proto tcp
sudo ufw allow in on tailscale0 to any port 9600 proto udp
sudo ufw allow in on tailscale0 to any port 8081 proto tcp
```

**For the public invite link only:** open the same ports to the internet, and forward TCP 9600, UDP 9600 and TCP 8081 to the server on your router. Skip this if everyone plays over Tailscale: it exposes the game server to anyone.

```bash
sudo ufw allow 9600/tcp
sudo ufw allow 9600/udp
sudo ufw allow 8081/tcp
```

Never forward or open port 8080.

The reachability check on hostd's screen tests these ports over Tailscale and tells the two failures apart:

- **Refused:** nothing is listening, so the game server isn't running. A firewall rule won't fix it.
- **No answer:** a firewall is likely dropping the traffic. Add the `tailscale0` rule above.

**Live controls (`hostd -live-controls`, off by default):** hostd can send admin commands (time, weather, kick, ban) to AssettoServer over RCON. AssettoServer opens its RCON port on every address, so hostd switches RCON on only when it can prove the port is closed: UFW must be active with `Default: deny (incoming)`, `IPV6=yes` in `/etc/default/ufw` (tailnet IPv6 traffic would bypass UFW otherwise), and no allow rule that could reach the port (`HTTP_PORT + 1`, or `-rcon-port`) on any interface, and no app-profile rules such as `OpenSSH`, whose ports hostd cannot check (use `ufw allow 22/tcp` instead). hostd must be able to run `ufw status verbose`, which needs root. Without that proof, or inside a container, hostd leaves RCON off and its screen says why. Do not open the RCON port. When hostd turns RCON on it records the port in `cfg/.hostd-rcon` next to `server_cfg.ini`; if you later start hostd without `-live-controls` it resets a `RconPort` that matches that file to 0, and only warns about any other `RconPort`, which it treats as yours.

On a Windows host, see [deploy/windows](../windows/README.md) instead.

## Run it

| Task | How |
|---|---|
| Open the admin screen (start, stop, match setup) | `ssh -L 8080:127.0.0.1:8080 <user>@<server>`, then http://localhost:8080. It listens on the server only and has no login. To reach it over Tailscale instead, see [Admin screen over Tailscale](../../README.md#admin-screen-over-tailscale). That requires a password file. |
| Status | `systemctl status hostd` |
| Logs (hostd and the game server) | `journalctl -u hostd -f` |
| Change the config | Edit your copy, then run `install.sh --cfg ...` again. It restarts only if something changed. |
| Update hostd | `git -C asetto-corsa-hosting pull`, then run `install.sh --hostd-version vX.Y.Z` again. |
| Stop or start | `sudo systemctl stop hostd` stops the game server cleanly. `sudo systemctl start hostd` starts both. |

`hostd` restarts automatically after a crash. It starts at boot and starts the game server with it (`-auto-start`).

## Cheat protection

Without `content/`, AssettoServer can't check players' car data, so the example sets `MissingCarChecksums: true`. To enforce the checks, copy each car's `content/cars/<car>/data.acd` from your Assetto Corsa install to `/opt/assettoserver/content/cars/<car>/` on the server. Then set `MissingCarChecksums: false` and run the installer again. Only copy content you own, for your own group's server.

## Offline servers

`install.sh` downloads AssettoServer from GitHub, so it needs outbound HTTPS. On a server without it, download both releases on another machine, copy them over, and follow [Manual install](#manual-install):

- `hostd-v0.5.5-linux-amd64.tar.gz` and `SHA256SUMS` from this repository's [releases](https://github.com/zerosoul13/asetto-corsa-hosting/releases).
- `assetto-server-linux-x64.tar.gz` from [AssettoServer v0.0.54](https://github.com/compujuckel/AssettoServer/releases/tag/v0.0.54).

`install.sh --hostd-archive FILE` exists for a server that reaches AssettoServer's releases but not this repository's.

## Manual install

On a distribution without `apt-get`, do what `install.sh` does:

1. Install `libicu`, `curl` and `tar`.
2. Create the user: `useradd --system --home /opt/assettoserver --shell /usr/sbin/nologin acserver`.
3. Install `hostd` from the release archive to `/usr/local/bin/hostd` (mode 755), after checking it with `sha256sum -c SHA256SUMS --ignore-missing`.
4. Download AssettoServer: `https://github.com/compujuckel/AssettoServer/releases/download/v0.0.54/assetto-server-linux-x64.tar.gz`. Check its SHA-256 (`1067344bd8a98e1fa3575c43a55dcc9ce64f4da20ae6db6da335715e4187e36f`) and unpack it to `/opt/assettoserver`.
5. Copy the three config files to `/opt/assettoserver/cfg/` with mode 640.
6. `chown -R acserver:acserver /opt/assettoserver`.
7. Copy `hostd.service` to `/etc/systemd/system/`, then `systemctl daemon-reload && systemctl enable --now hostd`.

## Deploy appd

`appd` is the platform server: sign-in, the portal and the agent channel that `hostd` dials. It runs on one host, apart from the game servers. `install-appd.sh` installs it as a hardened systemd service. Nothing here deploys itself: you run the script on the host you choose.

### 1. Install

Copy this folder to the host, then:

```bash
sudo ./install-appd.sh --appd-version v0.5.5
```

On a host without GitHub access, download `appd-<tag>-linux-amd64.tar.gz` and `SHA256SUMS` from the same release and pass `--appd-archive FILE`. The script checks the checksum either way.

It creates the `appd` user, `/etc/appd` (owned by root, group `appd`, mode 0750), `/var/lib/appd` (owned by `appd`), and the unit. On the first run it writes `/etc/appd/appd.env` from `examples/appd.env.example` and stops, because the example values are placeholders. Edit that file, add the files it names, and run the script again. It never overwrites `appd.env`. Secret files in `/etc/appd` (`*.pem`, `*secret*`, `platform-admins`) are set to owner `appd`, mode 0600, on every run. After a successful restart it waits for `/healthz`.

To change a flag later, edit `/etc/appd/appd.env` and run `sudo systemctl restart appd`. The unit itself never changes.

### 2. Give appd HTTPS

Browsers need HTTPS because sign-in cookies are `__Host-`/`Secure`, and `-oidc-issuer` must be https. None of the options below for servers changes that: browser sign-in always needs a TLS source (appd's own certificate, or a proxy with a certificate).

The agent channel, which carries each server's credential, is more flexible. `appd` accepts it over any of these: its own TLS (`-tls-cert` and `-tls-key`, setups (a) and (b) below), a TLS-terminating proxy named with `-trusted-proxy <CIDR>`, or plain HTTP between two tailnet addresses (always on, since WireGuard encrypts it). So a server on the tailnet can connect with `hostd -agent http://<machine>.<tailnet>.ts.net:8090` even before `appd` has a certificate.

**Behind a proxy (`-trusted-proxy`)**

Run the proxy on the `appd` host and trust only its address: add `-trusted-proxy 127.0.0.1/32` to `appd`. `appd` then accepts a plain request only from that peer when it carries `X-Forwarded-Proto: https`; it ignores `X-Forwarded-For`. A wider CIDR would let every host in it send the credential over plain HTTP, so keep it to the proxy. The channel is an HTTP upgrade, so the proxy must forward `Connection: Upgrade` and `Upgrade`:

- Caddy: `reverse_proxy 127.0.0.1:8090` forwards upgrades and sets `X-Forwarded-Proto`.
- nginx: `proxy_http_version 1.1; proxy_set_header Upgrade $http_upgrade; proxy_set_header Connection "upgrade"; proxy_set_header X-Forwarded-Proto $scheme;`.
- `tailscale serve`: it is a TLS-terminating reverse proxy that can forward WebSocket upgrades, but this has not been verified against the agent channel, nor that it sets `X-Forwarded-Proto: https`. Test a connection before relying on it. If it does not set the header, use the tailnet transport above instead.

**(a) Tailnet only, with `tailscale cert`**

Use this for a demo where only your tailnet reaches `appd`. Tailscale issues a real certificate for the machine's `.ts.net` name. Enable HTTPS certificates in the tailnet's DNS settings first.

```bash
sudo tailscale cert --cert-file /etc/appd/cert.pem --key-file /etc/appd/key.pem <machine>.<tailnet>.ts.net
sudo chown appd:appd /etc/appd/cert.pem /etc/appd/key.pem
sudo chmod 600 /etc/appd/cert.pem /etc/appd/key.pem
```

In `appd.env` set:

```
-listen 0.0.0.0:8443
-tls-cert /etc/appd/cert.pem
-tls-key /etc/appd/key.pem
-public-url https://<machine>.<tailnet>.ts.net:8443
```

- The port is 8443, not 443. The unit has no capabilities, so it cannot bind a port below 1024.
- `0.0.0.0` also listens on the LAN. Allow 8443 only on `tailscale0` in the firewall (for example `ufw allow in on tailscale0 to any port 8443`), or put the machine's tailnet IP in `-listen` (it must exist when `appd` starts; the unit starts after `tailscaled`).
- The URL keeps `:8443`. Use it for `-public-url`, in the OIDC redirect URI, and in `hostd -agent`.
- Tailscale certificates last 90 days. `appd` reads the certificate only at start. Renew with the same `tailscale cert` command, then `sudo systemctl restart appd`. Put both in a monthly cron job or systemd timer.
- Check it with `curl https://<machine>.<tailnet>.ts.net:8443/healthz` from another tailnet machine. The whole listener is TLS, so plain `http://` fails.

`tailscale serve` also works for other services on the host. Autentico, below, can use it.

**(b) A public host with its own certificate**

Point a DNS name at the host and get a certificate for it, for example with certbot in standalone mode or from your CA. Copy the chain and key to `/etc/appd/cert.pem` and `/etc/appd/key.pem`, owned by `appd`, mode 0600. Set `-listen 0.0.0.0:8443` and `-public-url` to the public name. The unit has no capabilities, so keep a port above 1024; to serve 443, forward it to 8443 in the firewall. Open that port. Renew the certificate on a schedule and restart `appd` after each renewal, because it reads the files only at start.

`appd` signs people in one of two ways, and never both at once:

- **Local accounts** (recommended for a single group on one machine): `appd` keeps the usernames and argon2id password hashes itself, so there is nothing extra to install. Skip step 3 and go to step 4.
- **OpenID Connect** with [Autentico](https://github.com/eugenioenko/autentico): `appd` keeps no passwords, and `hostd -client login` works. This is what the hosted platform uses. Do step 3, then step 4.

Browser sign-in needs HTTPS either way (the session cookie is `__Host-`/`Secure`). `hostd -client login` needs OIDC; local accounts issue no API access tokens.

### 3. Run Autentico beside it (optional, OIDC only)

For local accounts, skip this step and set `-local-accounts` and `-public-url` in `appd.env` instead of the `-oidc-*` flags. Continue at step 4.

`appd` can sign users in through [Autentico](https://github.com/eugenioenko/autentico), a self-hosted OIDC provider. Download its release from <https://github.com/eugenioenko/autentico/releases>, run it on the same host or another one, and follow its documentation to set it up. Follow its own docs for the exact steps; this runbook only covers what `appd` needs from it.

- The issuer must be an https URL that both `appd` and browsers can reach. On a tailnet, Autentico can listen on loopback and be exposed with `tailscale serve --bg --https=443 http://127.0.0.1:<autentico-port>`. The issuer is then `https://<machine>.<tailnet>.ts.net`.
- Register the `appd` client: confidential, redirect URI `<public-url>/auth/callback`. Save its secret in `/etc/appd/oidc-client-secret`, owned by `appd`, mode 0600.
- Register the `hostd-cli` client: public, with the `urn:ietf:params:oauth:grant-type:device_code` grant and token endpoint auth method `none`.
- Set `-oidc-audience` to the device client's ID (`hostd-cli`). Autentico puts the requesting client's ID in the token `aud`, and `appd` checks it. It must differ from `-oidc-client-id`.
- Set `-oidc-issuer`, `-oidc-client-id`, `-oidc-client-secret-file` and `-oidc-audience` in `appd.env`, then restart `appd`.

### 4. First platform admin

appd sets up its first platform admin with a one-time token, so there is no file to write and no restart. Start appd with sign-in configured (step 3, or `-local-accounts`), then watch its log:

```bash
sudo journalctl -u appd -n 20 --no-pager     # the token was printed to stdout at startup
```

It prints a line like:

```
Bootstrap token (shown once, valid for 24h0m0s): <token>
Redeem it at: https://<public-host>:8443/portal/bootstrap
```

The token appears once and is stored only as its SHA-256; the log keeps the URL, never the token. Then:

1. Open `<public-url>/portal/bootstrap`.
   - **Local accounts:** no sign-in first. The page creates the first account: paste the token, choose a username and a password of 12 or more characters, and submit. You are signed in as the first platform admin, and the page answers 404 forever.
   - **OIDC:** sign in at `<public-url>/login` first, then open the page and paste the token. Your account becomes a platform admin, and the Requests page appears in the navigation.
2. The page then answers 404, and the token cannot be used again. A token is valid for 24 hours and only the newest one works; restarting appd before anyone redeems it mints a new one.

Add everyone else from the command line, on the appd host:

```bash
# local accounts: create a user and get a password to hand over once
sudo -u appd appd user add -db /var/lib/appd/appd.db -username alice
sudo -u appd appd user list -db /var/lib/appd/appd.db
sudo -u appd appd user reset-password -db /var/lib/appd/appd.db -username alice

# platform admins, either mode
sudo -u appd appd admin list  -db /var/lib/appd/appd.db           # id, name, granted_at, granted_by
sudo -u appd appd admin grant -db /var/lib/appd/appd.db -user 7  # refuses an unknown id
```

With local accounts, find a user id in `appd user list`. With OIDC, sign in once and read `id` from `GET /api/me`. `appd admin revoke -db ... -user 7` removes a grant. All of these work whether or not appd is running; the change takes effect on the next request.

`-platform-admins-file` is deprecated. It still works read-only for this release, and appd logs a warning at startup when it is set, but you no longer need it to bootstrap. If you used it, list its identities, grant them with `appd admin grant`, then remove the flag from `appd.env` and the file. It will be removed in a future release, so do not set it in a new install.

### 5. Connect a game server

Pairing by code needs no credential file. On the game server, run the installer with the `appd` URL:

```bash
sudo ./install.sh --cfg my-server-cfg --agent-url https://<public-host>:8443
journalctl -u hostd -f     # Pair this server: enter code ABCD-EFGH in the portal, valid 10 minutes
```

In the portal, an owner opens **Servers**, then **Add server**, enters the code, checks the hostname and source address, names the server and claims it. `hostd` saves the credential it receives as `/var/lib/hostd/agent-credential` (mode 0600). `hostd.service` sets `StateDirectory=hostd` for this, and the saved file survives restarts. To pair again, delete it. A code lasts 10 minutes; `sudo systemctl restart hostd` prints a new one.

`--agent-url` accepts `https://`, or `http://` for a loopback host, a Tailscale address (`100.64.0.0/10`, `fd7a:115c:a1e0::/48`) or a `*.ts.net` name, such as `http://<machine>.<tailnet>.ts.net:8090`. Anything else is refused before the system is touched. The installer adds `-agent URL` to `hostd` through a drop-in at `/etc/systemd/system/hostd.service.d/agent.conf`, so `hostd.service` stays as shipped. See the README's [Get started](../../README.md#get-started) for the whole path.

**Advanced: a minted credential.** For automation, mint a credential on the `appd` host (full flow in the README's [Agent channel](../../README.md#agent-channel)), copy it to the game server, and add it to the installer:

```bash
sudo -u appd appd agent mint -db /var/lib/appd/appd.db -name vm-1 > vm-1.cred   # printed once
sudo ./install.sh --agent-url https://<public-host>:8443 --agent-credential-file vm-1.cred
```

The installer saves it as `/etc/hostd-agent-credential` (owner `acserver`, mode 0600) and names it in the drop-in. `--agent-credential-file` without `--agent-url` is an error. Delete `vm-1.cred` from the `appd` host afterwards. Revoke with `appd agent revoke`.

Back up the database with the [timer below](#back-up-and-restore-appd).

## Back up and restore appd

This applies to a VM running `appd` (the application server), not to a game server running `hostd`. `appd backup` takes a consistent copy of its SQLite database while it keeps serving.

Install the daily timer (adjust the paths in `appd-backup.service` first; put the backup directory on a second disk or mount):

```bash
sudo install -m 644 appd-backup.service appd-backup.timer /etc/systemd/system/
sudo systemctl daemon-reload && sudo systemctl enable --now appd-backup.timer
```

Backups are `appd-YYYYMMDDTHHMMSSZ.db` files (UTC). Each run keeps the newest 14 (`-keep N`) and deletes older `appd-*.db` files; nothing else in the directory is touched. With a daily timer that is two weeks of history.

To restore on a new or broken VM:

```bash
sudo systemctl stop appd
sudo mv /var/lib/appd/appd.db /var/lib/appd/appd.db.old   # skip on a new VM
sudo -u appd appd restore -backup /var/backups/appd/appd-20261211T030000Z.db -db /var/lib/appd/appd.db
sudo systemctl start appd
```

`restore` refuses to overwrite an existing database and checks that the backup opens and migrates before putting it in place. Copy the backup directory off the failed VM first if you can.

Run `./restore-drill.sh` to rehearse this end to end: it backs up a throwaway database, restores it to a fresh path, starts `appd` on it and checks `/healthz`. It needs `curl` and `sqlite3`, and Go unless you pass `--appd PATH`.

## Remove

```bash
sudo systemctl disable --now hostd
sudo rm -rf /etc/systemd/system/hostd.service /etc/systemd/system/hostd.service.d /usr/local/bin/hostd /opt/assettoserver /var/lib/hostd
sudo userdel acserver
```
