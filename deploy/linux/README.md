# Deploy to an existing Linux server

Run `hostd` and AssettoServer on a Linux server you already have, such as a Proxmox VM or any x86_64 box. Players then join over Tailscale with Content Manager. Tested on Ubuntu 24.04 with `hostd` v0.1.1 and AssettoServer 0.0.54 (#42).

`install.sh` does every step below, and it is safe to run again to update or change the config. [Manual install](#manual-install) lists the same steps by hand.

## What you need

- An x86_64 Linux server with systemd and `apt-get`. Tested on Ubuntu 24.04 with 2 vCPU and 4 GB RAM. Other Ubuntu and Debian releases should work but are untested.
- SSH access as a user with sudo.
- Tailscale on the server and on each player's PC, so players can reach it.
- On your own PC, the GitHub CLI (`gh`) signed in to this repository. The repository is private, so the server can't download releases by itself.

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

## 1. Prepare the config

On your PC, copy the examples and edit them:

```bash
cp -r deploy/linux/examples/cfg my-server-cfg
```

- **`server_cfg.ini`:**
  - Set `ADMIN_PASSWORD`, at least 8 characters. AssettoServer refuses shorter ones, and the installer refuses the `CHANGE_ME` placeholder.
  - Set `PASSWORD` if players should need a password to join. Leave it empty for an open server.
  - Change `NAME`, `TRACK` and `CONFIG_TRACK` (the layout, empty for the default), and the sessions, as you like.
  - Keep `MAX_CLIENTS` equal to the number of slots in `entry_list.ini`.
- **`entry_list.ini`:** add or remove `[CAR_n]` slots. Number them from 0 with no gaps. `MODEL` is a car folder name, such as `ks_mazda_miata`.
- **`extra_cfg.yml`:** leave it as it is unless you know you need more.

An existing AssettoServer config works too, even one from Windows: use its `cfg/` folder instead. The installer reads only `server_cfg.ini`, `entry_list.ini` and `extra_cfg.yml`.

## 2. Download hostd

On your PC:

```bash
mkdir hostd-release && gh release download v0.1.1 -R zerosoul13/asetto-corsa-hosting \
  -p 'hostd-v0.1.1-linux-amd64.tar.gz' -p SHA256SUMS -D hostd-release
```

The installer checks the archive against `SHA256SUMS`, so keep the two files together.

## 3. Copy to the server and install

```bash
scp -r deploy/linux my-server-cfg hostd-release <user>@<server>:
ssh <user>@<server> 'sudo ./linux/install.sh --cfg my-server-cfg --hostd-archive hostd-release/hostd-v0.1.1-linux-amd64.tar.gz'
```

The installer:

1. Checks the config first, and changes nothing if it is incomplete.
2. Installs `libicu`, which AssettoServer needs, and creates the `acserver` system user.
3. Verifies and installs `hostd` to `/usr/local/bin/hostd`.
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

## Run it

| Task | How |
|---|---|
| Open the admin screen (start, stop, match setup) | `ssh -L 8080:127.0.0.1:8080 <user>@<server>`, then http://localhost:8080. It listens on the server only and has no login. |
| Status | `systemctl status hostd` |
| Logs (hostd and the game server) | `journalctl -u hostd -f` |
| Change the config | Edit your copy, then run `install.sh --cfg ...` again. It restarts only if something changed. |
| Update hostd | Download the new release (step 2), then run `install.sh --hostd-archive ...` again. |
| Stop or start | `sudo systemctl stop hostd` stops the game server cleanly. `sudo systemctl start hostd` starts both. |

`hostd` restarts automatically after a crash. It starts at boot and starts the game server with it (`-auto-start`).

## Cheat protection

Without `content/`, AssettoServer can't check players' car data, so the example sets `MissingCarChecksums: true`. To enforce the checks, copy each car's `content/cars/<car>/data.acd` from your Assetto Corsa install to `/opt/assettoserver/content/cars/<car>/` on the server. Then set `MissingCarChecksums: false` and run the installer again. Only copy content you own, for your own group's server.

## Manual install

On a distribution without `apt-get`, do what `install.sh` does:

1. Install `libicu`, `curl` and `tar`.
2. Create the user: `useradd --system --home /opt/assettoserver --shell /usr/sbin/nologin acserver`.
3. Install `hostd` from the release archive to `/usr/local/bin/hostd` (mode 755), after checking it with `sha256sum -c SHA256SUMS --ignore-missing`.
4. Download AssettoServer: `https://github.com/compujuckel/AssettoServer/releases/download/v0.0.54/assetto-server-linux-x64.tar.gz`. Check its SHA-256 (`1067344bd8a98e1fa3575c43a55dcc9ce64f4da20ae6db6da335715e4187e36f`) and unpack it to `/opt/assettoserver`.
5. Copy the three config files to `/opt/assettoserver/cfg/` with mode 640.
6. `chown -R acserver:acserver /opt/assettoserver`.
7. Copy `hostd.service` to `/etc/systemd/system/`, then `systemctl daemon-reload && systemctl enable --now hostd`.

## Remove

```bash
sudo systemctl disable --now hostd
sudo rm -rf /etc/systemd/system/hostd.service /usr/local/bin/hostd /opt/assettoserver
sudo userdel acserver
```
