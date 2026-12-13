# Run hostd and AssettoServer as a container

One image runs `hostd`, which runs AssettoServer. Use it on a host without systemd, or if you prefer containers to [`install.sh`](../linux/README.md). It works with Docker (with Compose) and with Podman, including rootless.

There is no published image. You build it from a checkout of this repository, so one release tag pins both `hostd` and AssettoServer. Each build downloads AssettoServer from the version and sha256 in [`deploy/linux/assettoserver.env`](../linux/assettoserver.env), the same file `install.sh` uses, and fails if the checksum doesn't match. This project never redistributes the AssettoServer binary. `linux/amd64` only.

## Build

From the repository root, on the release tag you want:

```bash
docker build -f deploy/container/Containerfile -t hostd:local \
  --build-arg GO_VERSION="$(cat .go-version)" .
# or: podman build -f deploy/container/Containerfile -t hostd:local --build-arg GO_VERSION="$(cat .go-version)" .
```

To upgrade, check out the new tag, rebuild, and recreate the container. Your config and state volumes stay.

## Prepare the config

Copy `deploy/linux/examples/cfg` next to the compose file as `deploy/container/cfg`. Edit `server_cfg.ini` as described in the [Linux guide](../linux/README.md#2-edit-the-config), and set `ADMIN_PASSWORD` to at least 8 characters. The config directory is mounted read-only and the container runs as UID 10001, so the files must be readable by it (`chmod 644`, directory `755`).

The cfg directory must also contain `data_track_params.ini`. AssettoServer looks for it only there and, when it is missing, tries to download it into `cfg/`, which fails on a read-only mount and stops the server. The image carries a copy pinned to a commit and checked by sha256 at build time. Copy it out once after building:

```bash
docker run --rm --entrypoint cat hostd:local /usr/share/hostd/data_track_params.ini > deploy/container/cfg/data_track_params.ini
```

## Pick a network mode

| Mode | Use it when | File |
|---|---|---|
| **B. Tailscale sidecar (recommended)** | Almost always | `compose.tailscale.yaml` |
| **A. Public or LAN** | You want players to connect directly | `compose.yaml` |
| **C. Host Tailscale** | The host already runs `tailscaled` | see below |

### B. Tailscale sidecar (recommended)

A `tailscale/tailscale` container joins your tailnet, and `hostd` shares its network namespace. The container becomes its own tailnet node: **no game port is published on the host, so the server is never reachable from the public internet.** Only people on your tailnet (or those you share the node with) can join. Players use the node's `100.x` address in Content Manager, and hostd's invite link shows it.

```bash
export TS_AUTHKEY=...   # a Tailscale auth key; keep it out of git
docker compose -f deploy/container/compose.tailscale.yaml up -d --build
```

hostd gets the sidecar's socket through the shared `ts-socket` volume and calls the `tailscale` CLI built into the image with `--socket` (`hostd -tailscale-socket`). The CLI version in the image (`TS_VERSION` in the Containerfile) should match the sidecar's tag; the compose file pins both.

To serve the admin screen on the tailnet, change `-listen` to `-listen=tailnet:8080`, add `-allow-tailnet` and `-admin-password-file`, and mount a password file (12+ characters, mode 0400, owned by 10001).

### A. Public or LAN

```bash
docker compose -f deploy/container/compose.yaml up -d --build
```

Publishes `9600/udp`, `9600/tcp` and `8081/tcp`, one-to-one: the invite link carries the port and Content Manager connects to it directly. Open them in your firewall and router. Reachability will report the tailnet as unavailable, which is expected without Tailscale. The admin screen stays on the container's loopback; the portal is the control surface and `docker exec` is the break-glass path. If you change the ports in `server_cfg.ini`, change them in `compose.yaml` too.

### C. Host Tailscale

Run the container with `network_mode: host` (Linux only), mount the host socket read-only, and point hostd at it:

```yaml
network_mode: host
volumes:
  - /var/run/tailscale/tailscaled.sock:/var/run/tailscale/tailscaled.sock:ro
command: [..., "-tailscale=/usr/local/bin/tailscale", "-tailscale-socket=/var/run/tailscale/tailscaled.sock"]
```

(`command:` replaces the image's default flags; copy them from `compose.tailscale.yaml`.) The container then uses the host's ports directly. Check that nothing else on the host uses 9600 or 8081.

## Join appd

Pairing is the default way to enroll (issue #132): start with `-agent <appd-url>` and no credential, read the pairing code from `docker logs`, and enter it in the portal under **Add server**. The credential is stored in the state volume, so it survives `down` and `up`. Losing the volume means pairing again.

Until pairing ships in your appd, or for automation, mount a credential minted with `appd agent mint` as a secret. `hostd` refuses a credential file that group or others can access, and Docker and Podman secrets default to `0444`, so set the mode and owner:

- **Compose:** the host file is bind-mounted with its own owner and mode, so set them on the host: `sudo install -o 10001 -g 10001 -m 0400 cred.txt agent-credential`. Then uncomment `secrets:` in the compose file and pass `-agent-credential-file=/run/secrets/agent` and `-agent=https://...`.
- **Podman:** `podman secret create agent cred.txt`, then `--secret agent,uid=10001,mode=0400` (mounted at `/run/secrets/agent`).

## What is mounted where

| Path in the container | What | Notes |
|---|---|---|
| `/opt/assettoserver/cfg` | your config, read-only | `server_cfg.ini`, `entry_list.ini`, `extra_cfg.yml`, `data_track_params.ini` |
| `/opt/assettoserver/content` | custom cars and tracks (optional) | also pass `-content-dir=/opt/assettoserver/content` |
| `/var/lib/assettoserver` | named volume, writable | `admins.txt`, `blacklist.txt`, `whitelist.txt`, `logs/`, `cache/`, and hostd state (`hostd/`, the paired credential, via `$STATE_DIRECTORY`). The image links AssettoServer's write paths here, so the root filesystem stays read-only. Use a named volume: it is seeded from the image. A bind mount must already contain `logs/`, `cache/` and the three empty `.txt` files |

The container drops all capabilities, sets `no-new-privileges`, runs under an init process (so a stray AssettoServer child is reaped), restarts unless stopped, and gets 30 seconds to stop (hostd stops AssettoServer on SIGTERM, within its own grace period). A Stop from the portal stops AssettoServer inside, not the container.

## Rootless Podman

Rootless Podman works; all ports are above 1024. Bind mounts need the right owner: add `:U` to a volume (or run with `--userns=keep-id:uid=10001,gid=10001`) so UID 10001 owns your config, and add `:Z` on SELinux hosts:

```bash
podman run -d --name hostd --init --read-only --cap-drop ALL \
  --security-opt no-new-privileges:true --tmpfs /tmp --stop-timeout 30 \
  -v ./cfg:/opt/assettoserver/cfg:ro,U,Z -v hostd-state:/var/lib/assettoserver \
  -p 9600:9600/udp -p 9600:9600/tcp -p 8081:8081/tcp hostd:local
```

If the build fails on `chown`, your user's subuid range doesn't reach 10001 (check `podman unshare cat /proc/self/uid_map`). Widen it in `/etc/subuid`, or build with `--build-arg ACSERVER_UID=1001` (any mapped UID) and use that UID in place of 10001 everywhere above.

Mode B needs `/dev/net/tun` in the sidecar; rootless Podman may need `--device /dev/net/tun` and a kernel that lets your user open it.

## Test it

`bash deploy/container/smoke-test.sh` builds the image, starts it with `examples/cfg`, waits for `"state":"Running"`, then stops it and checks for a clean exit (no SIGKILL). It uses `docker` or `podman`, whichever it finds (`CONTAINER_ENGINE` overrides).
