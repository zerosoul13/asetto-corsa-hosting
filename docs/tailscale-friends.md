# Let friends join over Tailscale

AssettoServer is reachable over your [Tailscale](https://tailscale.com) tailnet with no ports opened to the internet. Before a friend can join, they need access to the machine that runs `hostd`. There are two ways to give it, with a tradeoff.

## Two ways to let a friend in

**Share one machine (recommended).** In the Tailscale admin console, find the machine that runs `hostd` and use its Share option to share it with your friend. They get access to that one machine, not your whole tailnet.

**Invite your friend to your tailnet.** In the Tailscale admin console, use the invite option to invite your friend. When they accept, they join your tailnet. They can then see your other devices too, unless your ACLs restrict them.

## What travels over the tailnet

Only the game ports and the AssettoServer HTTP port:

- TCP 9600 and UDP 9600: the game.
- TCP 8081: AssettoServer HTTP, used by Content Manager for join and lobby info.

Never the RCON port (`HTTP_PORT + 1` by default, so 8082; see issue #171). Never the `hostd` admin page, which stays on this PC only (127.0.0.1:8180 on Windows).

## Firewall

**Windows.** Tailscale's own `Tailscale-In` rule already allows the tailnet when its network category is Private. If it is not, run `firewall.ps1` as administrator: it creates three inbound Allow rules limited to `AssettoServer.exe` and the Tailscale range `100.64.0.0/10`, and never opens an RCON port. The full steps and the check for the network category are in [Windows host: let friends in over Tailscale](../deploy/windows/README.md).

**Linux.** If the server runs UFW, it must allow TCP 9600, UDP 9600 and TCP 8081 on the `tailscale0` interface. See [Ports and firewall](../deploy/linux/README.md#ports-and-firewall).

## How the friend joins

The server card in the portal has a Join link. Content Manager opens it with the server's tailnet address and port.

Or your friend adds the server's tailnet address and port (HTTP 8081 by default) in Content Manager by hand.

## If your friend can't connect

Check in this order:

1. Both devices are on the tailnet, or the machine is shared with your friend.
2. On Windows, the firewall rules from the [Windows guide](../deploy/windows/README.md) exist, and the Tailscale network is Private.
3. The server shows "Players can join: Yes" in the portal.
4. The Reachability card on `hostd`'s page shows Reachable.
