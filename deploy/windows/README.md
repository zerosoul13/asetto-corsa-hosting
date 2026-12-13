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

## Verify

- hostd's reachability screen (and the portal card) shows `Firewall TCP 9600`, `Firewall UDP 9600` and `Firewall TCP 8081` as passed. hostd rereads the rules every few minutes, and never changes them or asks for administrator rights.
- In PowerShell: `Get-NetFirewallRule -Group 'Asetto Corsa Hosting (tailnet)' | Format-Table DisplayName, Enabled`.
- Ask a friend on another tailnet device to join. A passing check is evidence, not proof: UDP cannot be probed from this machine.

## Linux

Linux hosts use UFW instead: see [Ports and firewall](../linux/README.md#ports-and-firewall).
