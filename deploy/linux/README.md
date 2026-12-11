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
3. Downloads `hostd` (v0.1.1 by default, or `--hostd-version vX.Y.Z`), verifies it against the release's `SHA256SUMS`, and installs it to `/usr/local/bin/hostd`.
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

- `hostd-v0.1.1-linux-amd64.tar.gz` and `SHA256SUMS` from this repository's [releases](https://github.com/zerosoul13/asetto-corsa-hosting/releases).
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
sudo rm -rf /etc/systemd/system/hostd.service /usr/local/bin/hostd /opt/assettoserver
sudo userdel acserver
```
