# Windows host: let friends in over Tailscale

**Tailscale's own `Tailscale-In` rule already allows the tailnet when its network is Private.** Check with `Get-NetConnectionProfile -InterfaceAlias Tailscale` (`NetworkCategory`). If it says `Public`, either switch it to Private or run `firewall.ps1` as described below.

If neither is true, Windows Firewall blocks inbound connections by default, and friends on your tailnet need TCP 9600 and UDP 9600 (the game) and TCP 8081 (Content Manager's join and lobby info). Without them the portal says "Players can join: Not yet", and hostd's reachability screen shows `Firewall UDP 9600` or `Firewall TCP 8081` as failed.

## Fix it

1. Open PowerShell as administrator (right-click, "Run as administrator").
2. From your server folder (the one that holds `AssettoServer.exe` and `cfg\server_cfg.ini`):

   ```powershell
   powershell -ExecutionPolicy Bypass -File C:\path\to\firewall.ps1
   ```

   Or pass the folder: `firewall.ps1 -ServerDir D:\ac-server`. Use `-AssettoExe` if the executable is somewhere else.

The script reads `TCP_PORT`, `UDP_PORT` and `HTTP_PORT` from `cfg\server_cfg.ini` and creates three inbound Allow rules in the group "Asetto Corsa Hosting (tailnet)". Each rule is limited to `AssettoServer.exe` and to the Tailscale range `100.64.0.0/10`, so nothing is opened to your LAN or the internet. It never opens an RCON port. Run it again after you change a port: it replaces the group's rules, but only once the executable, config and ports all check out. To remove them: `firewall.ps1 -Remove`.

## Live controls: block the RCON port

hostd can send admin commands (set the time, change the weather, kick, ban) to AssettoServer over RCON, when you start it with `-live-controls`. AssettoServer opens its RCON port on every address and cannot bind it to loopback, and Tailscale's `Tailscale-In` rule lets the whole tailnet reach every local port. So hostd turns live controls on only after it finds a firewall rule that blocks that port, and keeps them off, with the reason on its screen, until you add one.

From the same folder, as administrator:

```powershell
powershell -ExecutionPolicy Bypass -File C:\path\to\firewall.ps1 -Rcon 8082
```

Use the port hostd will use: `-rcon-port`, or `HTTP_PORT + 1` (8082 with the default 8081). The script creates one inbound Block rule for that TCP port on every network profile, in the group "Asetto Corsa Hosting (RCON block)", and refuses a game port. Block beats Allow, so the port stays closed to the tailnet and the LAN; only programs on this PC reach it. It never creates an Allow rule for it, and the RCON port is not part of the join link or the reachability checks. `firewall.ps1 -Remove` deletes this rule too. When hostd turns RCON on it records the port in `cfg/.hostd-rcon` next to `server_cfg.ini`; if you later start hostd without `-live-controls` it resets a `RconPort` that matches that file to 0, and only warns about any other `RconPort`, which it treats as yours.

## Verify

- hostd's reachability screen (and the portal card) shows `Firewall TCP 9600`, `Firewall UDP 9600` and `Firewall TCP 8081` as passed. hostd rereads the rules every few minutes, and never changes them or asks for administrator rights.
- In PowerShell: `Get-NetFirewallRule -Group 'Asetto Corsa Hosting (tailnet)' | Format-Table DisplayName, Enabled`.
- For live controls: `Get-NetFirewallRule -Group 'Asetto Corsa Hosting (RCON block)' | Format-Table DisplayName, Enabled, Action`, and from another tailnet device a TCP connect to the RCON port must fail.
- Ask a friend on another tailnet device to join. A passing check is evidence, not proof: UDP cannot be probed from this machine.

## Linux

Linux hosts use UFW instead: see [Ports and firewall](../linux/README.md#ports-and-firewall).
