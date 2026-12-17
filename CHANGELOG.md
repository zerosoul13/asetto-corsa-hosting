# Changelog

## Unreleased

### Highlights

- **See who is on the server, and kick a player from the portal (issue #173).** The server card lists each connected driver by name and car, and follows them within one status poll. Owners and admins get Kick next to each name, which asks first, naming the player. Members see the list with no controls, and nobody sees Steam IDs. Every confirmed kick goes into the live-changes audit. Ban is left out: AssettoServer 0.0.54's ban is permanent and has no unban, so it waits for an unban path.

### Upgrade notes

1. **Database migration 0012** rebuilds `live_actions` so it also accepts `kick`. Existing rows, the index and the append-only trigger are kept.
2. Upgrade appd and hostd together. The controls appear only when hostd is this version and runs with `-live-controls` (see issue #171). An older hostd shows no controls, and the card says why. A hostd from before issue #173 sends no player list: the card shows the count alone, with no kick.

### Added

- **Player list on the status frame.** hostd reads AssettoServer's loopback `/JSON|` entry list next to `/INFO`, with the same rules: loopback only, no proxy, 512 KiB cap. The car slot of each driver is its index in that list, which is the session id kick takes. Names and cars are cleaned of control and bidi characters and cut to 32 and 48 characters on both hostd and appd, and the page escapes them. A status frame carries at most 64 players.
- **Kick live command.** It takes the car slot and the name the person confirmed, never a name alone: AssettoServer would match a name loosely against every player. appd refuses unless its last player list has that name in that slot. hostd then reads `/JSON|` again right before sending and refuses if the slot changed hands. AssettoServer 0.0.54's `whois` reply has no name, so the list is the check. The server's success reply names the player's Steam profile. hostd replaces it with its own "Player kicked.", so the Steam ID never leaves the host. hostd refuses a `ban` live command as unsupported and does not list it in its capability.

## v0.5.9 (2026-12-16)

### Highlights

- **Change the time, the weather and chat live from the portal (issue #172, PR #223).** While the race runs, an owner or admin sets the time of day, picks one of the server's weathers, or broadcasts a message to everyone on the server, from the server card, with no restart. The card shows AssettoServer's reply and lists the last 10 live changes. Members see the weathers and the changes, without the controls. Changes last until the next restart.

### Upgrade notes

1. **Database migration 0011** adds the `live_actions` table, the audit record of every live change: who, which server, the command and its arguments (broadcast text included), when, and the result. It keeps the newest 200 per server. Back up appd's database first. On Windows, stop appd and copy `appd.db*` (issue #170).
2. Upgrade appd and hostd together. The controls appear only when hostd is this version and runs with `-live-controls` (see issue #171). An older hostd shows no controls, and the card says why.

### Added

- **Live command on the agent channel.** A `live` command carries typed `settime` (HH:MM), `setweather` (id) and `say` (up to 200 characters) arguments. appd checks it before sending and hostd checks it again before RCON. The result carries the server's reply. Only AssettoServer's own success text ("Time has been set.", "Weather configuration has been set.") counts as confirmed. Its error texts count as refused, and anything else is shown as answered but not confirmed.
- **Weathers in the live-controls capability.** hostd lists `[WEATHER_0]`, `[WEATHER_1]` and so on, up to the first missing id, the way AssettoServer loads them. `setweather` refuses any other id.
- **Live controls come on with the server.** hostd evaluates them again as soon as the server enters Running, and retries every 5 seconds while they are off, so the portal no longer waits up to a minute after a start.

### Documentation

- **Let friends join over Tailscale (issue #60, PR #222).** A new guide, `docs/tailscale-friends.md`, linked from Get started.

### Fixed

- **`appd backup` works on Windows (issue #170).** It failed with "sync …: Access is denied" because Windows needs write access to flush a file and cannot flush a directory. The file is now opened read-write before the flush on Windows, and the directory flush is skipped there. Linux behaviour is unchanged.

## v0.5.8 (2026-12-16)

### Highlights

- **hostd's Open portal button now opens a portal you can sign in to (issue #217, PR #218).** In v0.5.7 it linked to the address hostd uses to reach appd (`http://127.0.0.1:8190` on a Windows install), and appd refused sign-in there. It now links to appd's `-public-url`.

### Upgrade notes

1. No database migration. Back up appd's database anyway. On Windows, stop appd and copy `appd.db*` (issue #170).
2. Upgrade appd before hostd. The new link needs both at v0.5.8. With an older appd, hostd keeps the old link.

### Fixed

- **Open portal uses appd's public URL (issue #217).** appd sends a `welcome` frame with its `-public-url` when a hostd connects. hostd accepts only http or https with a host, no user info, query or fragment, and at most 2048 bytes. The banner links to `<public-url>/portal/servers`. An older appd sends no welcome and the link falls back to the agent URL. An older hostd ignores the new frame.

## v0.5.7 (2026-12-16)

### Highlights

- **One place to manage your server (issue #213, PR #215).** hostd's own page (http://127.0.0.1:8180 on a Windows install) is now a status page for this PC. A banner sends you to the portal, where the match, AI, invites and race controls live. Every value comes from real state, and a value hostd doesn't know reads "Unknown".

### Upgrade notes

1. No database migration. Back up appd's database anyway. On Windows, stop appd and copy `appd.db*` (issue #170).
2. Upgrade appd before hostd, as usual. Nothing changes on the agent channel.

### Changed

- **hostd's page is a status page (issue #213).**
  - **Banner:** "Manage this server in your portal", linking to the paired appd. While pairing it shows the code and the steps; when unpaired, the steps to pair.
  - **Cards:**
    - **Server:** state, uptime, players and current session.
    - **This match:** read from `server_cfg.ini` on disk, with car names from the content scan.
    - **Join:** the address and invite links.
    - **Reachability and firewall:** checked again each time the server starts. An older result is labelled "checked before the server started".
    - **Agent channel:** connected since, last heartbeat, and down since.
    - **Last config change.**
    - **Recent server errors:** the last 5 error lines from the server's output, kept in memory only. .NET stack frames are skipped so the message stays, and long lines are cut to 300 characters.
    - **Software:** the hostd, AssettoServer and RubberbandPlugin versions.
  - **Advanced:** the local match setup, the AI line copy and the live controls moved under "Advanced (offline fallback)".
  - **Updates in place:** player and session changes update in place, and open disclosures and focus survive a reload.
  - **Narrow screens:** the page works at 360 px.
  - **`/api/status`:** it also returns players, session, the last heartbeat and whether the reachability result predates the current run.
- **README Get started describes one path:** local accounts and the portal. It explains why appd and hostd are separate. Signing in with an identity provider (OIDC, Autentico) moved to an Advanced section.
- **Portal wording** calls hostd "the agent on your PC".

## v0.5.6 (2026-12-16)

### Highlights

- **Race with friends and AI, start to finish (issue #201, PR #208, PR #209, PR #210).** Pick Race weekend or Free roam on the Match page. Then use Start race and Back to practice from the server card, because AssettoServer 0.0.54 never ends a race by itself. The card shows the session the server is in right now.
- **hostd logs every config change it is asked for (issue #207, PR #211).** Each apply, AI line copy and race control writes one line with the outcome and, if refused, the reason shown to you.

### Upgrade notes

1. No database migration. Back up appd's database anyway. On Windows, stop appd and copy `appd.db*`, because `appd backup` fails there (issue #170).
2. Upgrade appd before hostd, as usual.
   - Race weekend and Free roam need a v0.5.6 hostd. With an older hostd, the portal hides those fields and the race controls, and leaves the session keys alone.
   - An older hostd sends no session, so the card shows none.

### Added

- **Race weekend or free roam, and race rules (issue #201, part 1).** The Match page, in the portal and on hostd's own screen, picks a session mode: Race weekend runs the sessions you set (at least one), and Free roam is one open practice with `INFINITE=1`, with `[QUALIFY]` and `[RACE]` removed. It also sets the race rules that AssettoServer 0.0.54 acts on: `[RACE] IS_OPEN` (closed or open), `RACE_EXTRA_LAP`, `START_RULE` and the optional pit window. Each is bounded and written only when the value it reads as changes. Keys that do nothing on 0.0.54 (`LOOP_MODE`, `PICKUP_MODE_ENABLED`, `LOCKED_ENTRY_LIST`, `RACE_OVER_TIME`, `RESULT_SCREEN_TIME`, `REVERSED_GRID_RACE_POSITIONS`, `QUALIFY_MAX_WAIT_PERC`) are never written. A rule value AssettoServer reads as a flag (`IS_OPEN=true`) or cannot parse no longer stops the config from loading. Mode and rules round-trip through history and presets, and members see them in words. hostd reports a `race_sessions` capability; the portal shows and sends the new fields only to a hostd that reports it, and a match without them leaves those keys alone, so older appd and hostd keep working.
- **Start race and Back to practice (issue #201, part 2).** AssettoServer 0.0.54 never ends a race by itself and has no admin or RCON command that changes the session, so the server card's race controls restart the running server into the session asked for. Start race moves the `[PRACTICE]` and `[QUALIFY]` sections, verbatim with their comments and extra keys, into `cfg/.hostd-race-sessions` and restarts into the race alone; pressed again it restarts the race. Back to practice puts them back where they were and restarts at the first session; every other byte of `server_cfg.ini`, `entry_list.ini` and `extra_cfg.yml` stays as it was. The stash is written and removed under the apply lock, only once the save it belongs to succeeded, and a normal apply or restore drops it. Both go through the restart guard: with players connected, or a count that is unknown, the portal asks first. hostd reports a `race_controls` capability and whether sessions are set aside; the portal shows the controls only to a hostd that reports it, only while the server is Running a race weekend, and Back to practice only when there is something to go back to.
- **The current session on the server card (issue #201, part 3).** hostd reads the session id from AssettoServer's `/INFO` (Practice 0, Qualify 1, Race 2, as AssettoServer 0.0.54 numbers them), sends it only while the server is Running, and appd drops it when the server stops, disconnects or goes quiet. The card reads "Session: Race" and, for a match with more than one session, the order of sessions. The order is hidden when it doesn't include the current session. Screen readers hear "then" instead of the arrows. An older hostd sends nothing and the card shows nothing extra.

### Fixed

- **hostd now logs refused config applies and AI copies (issue #207).** Every `apply`, `copy_ai`, `race_now` and `practice` command writes one INFO line `agent command` with the action and an outcome of applied, unchanged, refused or failed. A refused or failed line also gives the reason the user was shown. Lines name the track and layout when the command has one, and an apply says whether AI was asked for. Credentials, join details and the rest of the match are never logged.

## v0.5.5 (2026-12-15)

### Highlights

- **Turning on AI on a new track just works (issue #200, PR #205).** Pick a track, tick "Add AI opponents" and save: if the server has no AI line for that layout but your game install does, the portal copies it first and then applies. If neither has one, the save is refused up front with the reason.
- **Live controls, behind a switch (issue #171, PR #199).** hostd can drive AssettoServer's RCON (set time, set weather, broadcast, kick, ban, whois) from this machine only. Off by default: start hostd with `-live-controls`, and it turns on only when the RCON port is proven closed to the network.
- **A shared look for the portal and hostd (issue #192, PR #204).** One set of colour, type and spacing tokens and one base stylesheet, the foundation of the redesign (issue #191).

### Upgrade notes

1. No database migration. Back up appd's database anyway (on Windows, stop appd and copy `appd.db*`: `appd backup` fails there, issue #170).
2. Upgrade appd before hostd, as usual. The automatic AI line copy uses the existing `copy_ai` command, so it works with a v0.5.4 hostd too.
3. Live controls stay off unless you pass `-live-controls`. To use them, first close the RCON port (default `HTTP_PORT`+1, or `-rcon-port N`) to the network: on Windows run `deploy/windows/firewall.ps1 -Rcon N` as administrator; on Linux see `deploy/linux/README.md`. Without that, hostd refuses, resets `RconPort` to 0 and says why.

### Added

- **Live controls over RCON (issue #171, PR #199).** New `internal/rcon` client that dials 127.0.0.1 only, authenticates with the server's admin password, and sends an allowlist of commands (`settime`, `setweather`, `say` up to 200 characters, `kick`, `ban`, `whois`). With `-live-controls`, hostd writes `RconPort` to `extra_cfg.yml` (marked in `cfg/.hostd-rcon` so it only ever resets a port it set) and reports a `live_controls` capability. A fail-closed guard checks the port is blocked first: on Windows, a Block rule for every network profile with no narrowing conditions; on Linux, UFW with IPv6 on and no rule that opens the port; containers are refused. If the port is not proven closed, hostd resets `RconPort` to 0 before the server starts. `deploy/windows/firewall.ps1 -Rcon N` creates that Block rule, and `-Remove` deletes it.
- **Design tokens and a shared base stylesheet (issue #192, PR #204).** `tokens.css` and `base.css` are served to both appd (`/portal/static/`) and hostd (`/static/`). Colours, type, spacing and radii are defined only there, every text pair meets WCAG 2.2 AA, focus rings are visible and motion respects `prefers-reduced-motion`. A test fails the build if a colour or pixel font size appears anywhere else.

### Fixed

- **Saving AI on a track without a server AI line (issue #200, PR #205).** The save was refused with "This layout has no AI line on the server", so the owner had to copy the line and save again, and a second save without AI looked like AI had vanished. The portal now copies the line from the game install and then applies, stops and says why if the copy fails, and refuses before anything is sent when no AI line exists anywhere.
- **Release binaries are built from a clean tree (PR #198).** v0.5.4's appd reported `+dirty` because an untracked build folder was in the checkout. The release now refuses any binary that is not built from the tagged commit with no local changes.

## v0.5.4 (2026-12-14)

### Highlights

- **Race against AI (issue #176).** On a server running AssettoServer 0.0.54 with RubberbandPlugin, turn on "AI opponents" on the Configure page, pick how many AI cars and a difficulty (Easy to Impossible), and race them. The card shows "AI: Hard, 3 cars".
- **AI lines copied for you (issue #181).** If the chosen layout has no AI line on the server, copy it from your game install with one button, on the portal's Configure page or hostd's screen.
- **Install guide:** `docs/race-against-ai.md`.

### Upgrade notes

1. No database migration in this release. Back up appd's database anyway (on Windows, stop appd and copy `appd.db*`: `appd backup` fails there, issue #170).
2. Upgrade appd before hostd, as usual. An older appd ignores the new AI fields; an older hostd reports no AI capability, so the portal hides the AI section.
3. RubberbandPlugin is a separate download under AGPL-3.0; this project does not ship it. See `docs/race-against-ai.md`.

### Added

- **Race against AI from the match setup (issue #179, issue #180).** A match can carry AI opponents: a number of AI cars, a difficulty (Easy to Impossible) and an overtaking option. hostd writes them through the same apply path as every other match change (backup, restore, restart confirmation, base version): `AI=fixed` slots in `entry_list.ini`, and `EnableAi`, `RubberbandPlugin` in `EnablePlugins`, race `AiParams` and the plugin's configuration document in `extra_cfg.yml`. Turning AI off reverts the slots, `EnableAi` and the plugin entry and keeps other plugins. Owners and admins get an "AI opponents" section on the Configure page, shown only when the server reports it can run AI; members see it read-only. The server card shows "AI: Hard, 5 cars", and presets and history carry the AI setup ("vs Hard AI (6)"). A form without the AI section (hostd's own screen, or the portal when the server cannot do AI) keeps the current AI; the restart confirmation names it ("AI: 5 cars, Hard"). Turning AI off sets `EnableAi` to false and drops the plugin from `EnablePlugins`; the race `AiParams` values and the plugin's configuration document stay in `extra_cfg.yml`.
- Added AI racing detection and the AI line copy (issue #178, issue #181). `hostd` reports an `ai` capability on its config frame: the AssettoServer version (read from the executable's file version, never by running it), whether `plugins/RubberbandPlugin/RubberbandPlugin.dll` is installed and its version, and for each track layout with an AI line, whether the server and the game install (`-content-dir`) have `ai/fast_lane.ai` and how many `fast_lane_rbN.ai` overtaking lines the server has. AI is available only on AssettoServer 0.0.54 with the plugin, and otherwise says why ("RubberbandPlugin not installed", "AssettoServer 0.0.55: the AI plugin supports 0.0.54 only"). `appd` keeps it with the config (`agents.Service.AI`) and treats an older `hostd`, which sends none, as not available; unknown fields are ignored, so either side can be upgraded first. When the layout of the current match has no AI line on the server but the game install has one, `hostd`'s screen says "This layout has no AI line on the server." and offers "Copy AI line from your game install", which copies that layout's `fast_lane.ai` and `fast_lane_rbN.ai` into the server's `content/tracks/<track>/ai/` folder, the only place AssettoServer 0.0.54 reads (it ignores the layout), and reports the capability again. For a multi-layout track, hostd records the layout in `ai/.hostd-layout`, swaps the whole folder atomically when you copy another layout, and counts a layout as served only when the marker names it; a line without a marker is left alone and reported as "for an unknown layout". The copy refuses links and paths that leave the layout folder, never replaces a line the server already has, writes only under the server folder, and leaves no partial files. A new `copy_ai` agent command runs the same copy for the portal. `hostd` never downloads, bundles or installs the plugin.
- **Copy AI line button on the portal (issue #181, PR #188).** Owners and admins can copy the chosen layout's AI line from their game install from the Configure page; hostd does the copy over the agent channel.
- **Comment-preserving `extra_cfg.yml` editor (issue #177).** hostd changes `extra_cfg.yml` key by key and keeps comments, order, unknown keys and plugin documents byte for byte.
- **Install guide for RubberbandPlugin (issue #182).** `docs/race-against-ai.md`.

### Fixed

- **A refused AI setup is now impossible to miss (PR #189).** When AI cars do not fit, for example 18 players on an 18-pit-box track, the Configure page opens with "Not applied" and the problem, and the AI card says how many pit boxes are left before you save. Before, the refusal was one small line near the bottom and the page looked saved.
- **AI settings are submitted on layouts that show the Copy AI line button (PR #189).** The copy form was nested in the config form, so browsers dropped the AI fields.

## v0.5.3 (2026-12-14)

### Highlights

- **Set up the race from the portal (issue #50).** Change track, cars, players and sessions on a server's Configure page. A running server asks before it restarts, and names how many players are connected.
- **History and presets (issue #63).** Every change is kept. Restore any of them, or save one as a preset like "Thursday GT3" and apply it in one click.
- **See who is on (issue #162).** The card shows "N / M players", and Stop asks first when people are driving.
- **Players can join, for real (issue #164).** On Windows, hostd checks the firewall before the card says friends can join.
- **The Join button opens Content Manager (issue #160).**

### Upgrade notes

1. Back up appd's database first (`appd backup`): this release adds migration `0010_config_versions`, which runs on startup.
2. Upgrade appd before hostd, as usual. An older appd skips the new `config` frame and the new status fields, logging a skipped-frame warning, so a newer hostd still connects. With an older hostd, the Configure page and the player count stay empty.
3. Windows hosts: if the card says "Not yet: Windows Firewall blocks …", follow `deploy/windows/README.md`.

### Added

- **Windows Firewall check and rules script (issue #164).** On Windows, `hostd` now reads the firewall (read-only PowerShell, at startup and every few minutes, never elevated) and adds `Firewall TCP 9600`, `Firewall UDP 9600` and `Firewall TCP 8081` to its reachability checks. A blocked port makes the state Unreachable and the portal says "Players can join: Not yet" with the fix. New `deploy/windows/firewall.ps1` creates the inbound rules for `AssettoServer.exe`, from the Tailscale range only, and `-Remove` deletes them. See [deploy/windows](deploy/windows/README.md).
- **Connected players on the server card, and a confirmation before Stop drops them (issue #162).** While a server is running, `hostd` reads the player count from AssettoServer's local `/INFO` every few seconds and sends it with its status (new optional `players` and `max_players` fields; an older appd ignores them). The card shows "N / M players". Stopping a server that has players now asks "Stop now? N players will be dropped." first; appd refuses an unconfirmed Stop when it believes players are connected, so the check does not rely on the page.
- **Match setup from the portal (issue #50).** Owners and admins can change a server's track and layout, cars, max players and practice, qualify and race sessions from a new Configure page on the server's card; members see the same setup read-only. Only the cars and tracks the server reported are selectable. A running server asks "Apply and restart now? Connected players will be dropped." before it restarts, and the card shows "Restarting…" until it is Running again. hostd reports its current config in a new `config` frame (the match, a version hash of `server_cfg.ini` and `entry_list.ini`, whether the passwords are set, never the passwords, and the outcome of the last apply), and an apply carries the version it was based on: hostd refuses it as stale when the files changed on the host in between. The track list also now carries each layout's id and pit box count in the inventory. An older appd skips the new frames; an older hostd shows the page as unavailable. hostd's own match form and the portal now share one parser, so the same input writes the same files. The portal's apply tells hostd whether it may restart a running server (`allow_restart`), and hostd refuses, under its own lock, a restart nobody confirmed. Applying a config that matches the files already on disk saves and restarts nothing and says "No changes", in the portal and on hostd's screen.
- **Config history and presets (issue #63).** Every config change applied from the portal is now stored in appd as a version: the match, who applied it, when, the config version before and after, and how it ended (applied, or restart failed once hostd reports it). Applies that changed nothing or were refused are not recorded, and passwords are never stored (a match holds none). Owners and admins see the history on the server's Configure page, newest first, keeping the last 50 unnamed versions per server, and can **Restore** any entry or **Save as preset** under a name (1 to 64 characters, unique per server ignoring case, up to 20 per server). Presets are kept for good and listed at the top with a one-click **Apply preset** and **Delete preset**. Restore and presets go through the same apply as the form: based on the config version of the page you clicked on (a change on the host since then is refused as stale), with the same restart confirmation naming the connected players, and "No changes" when the setup already matches. Members see no history or presets. Needs a database migration (`0010_config_versions`), applied automatically when appd starts.

### Fixed

- **The Windows Firewall check works when hostd runs in the background.** PowerShell's progress output overflowed the check's error buffer and the check reported "Could not read Windows Firewall rules: short write". It now drops output past the cap and turns progress output off. Found by the release smoke test.
- **"Reachable" no longer hides a blocked Windows Firewall (issue #164).** The reachability probes dial from the same machine, so a firewall that blocked UDP 9600 or TCP 8081 for friends still showed Reachable. The new firewall checks close that gap.
- **Join in Content Manager works for the owner (issue #160).** The portal's Join button and the invite text now use an `https://acstuff.ru/s/q:race/online/join` link, which opens Content Manager, instead of the `acmanager://` link that did not work.

## v0.5.2 (2026-12-13)

### Highlights

- **Join and share from the portal (issue #155).** A running server's card now says which server and machine it is, has a **Join in Content Manager** button over your tailnet, a copyable address, the server password for workspace members, ready-to-paste invite text for friends, and whether players can join. Technical details moved behind an owner-only Details section.
- **hostd shows its link to the portal.** hostd's own screen says whether it is connected to appd, waiting for pairing (with the code), or retrying.

### Upgrade notes

1. Upgrade appd before hostd, as usual. An older appd ignores the new `join` frame, so a newer hostd still works against it, just without join details on the card, and it logs a skipped-frame warning about every 30 seconds until it is upgraded.

### Added

- **Join info reaches the portal (issue #155, slice 1).** While a server is running, `hostd` reports its name, track, cars, tailnet address, ports, password, reachability result and tailnet Content Manager invite to appd over the agent channel (new `join` frame). appd keeps only the latest, drops it when the server stops or disconnects, and never logs the password. The server card's "reachable" check now shows the real result instead of "not reported over the channel yet". The portal does not show the join details yet.
- `hostd`'s own screen has a Platform line: not configured, waiting for pairing (with the code), connected to appd, or disconnected and retrying.
- **Joinable server card (issue #155, part 2).** A running server's card names the server and the machine it runs on, and offers a "Join in Content Manager" link, the copyable `ip:port`, a password reveal and copy for every member of the workspace, a "Copy invite for friends" text (never with the password), a "Players can join" line and a short tailnet help line. Raw checks, the state hint, Connected and Last seen (now relative) moved into an owner and admin only Details section.

## v0.5.1 (2026-12-12)

### Fixed

- Fixed pairing with built-in accounts: `appd -local-accounts` never connected the pairing channel, so Add server answered every code with "404 page not found" and the claim API was off. OIDC mode was not affected. A test now signs in with a local account and looks a code up through the portal.

## v0.5.0 (2026-12-12)

### Highlights

- **See what's on your server before you join.** Each server in the portal shows its installed cars and tracks, with a filterable content page, so friends can check they have the same content before connecting (issue #18).
- **Connect a server with a code.** Start `hostd` with `-agent <url>`, then enter the code it prints under Servers → Add server. No credential to copy (issue #132).
- **No identity provider needed.** Built-in username and password accounts with `appd -local-accounts`; OIDC stays optional.
- **Safe first setup.** A one-time token printed at startup makes the first platform admin.
- **Works over your tailnet.** The agent channel accepts plain HTTP between tailnet addresses or a TLS-terminating proxy (`-trusted-proxy`).
- **Run hostd in a container** with Docker or Podman, and appd now ships for Windows too.

### Upgrade notes

1. **Back up the database** before upgrading (`appd backup`). Migrations 0007 to 0009 run at startup and have no down migration; restore the backup to roll back.
2. **Upgrade appd before hostd.** A v0.5.0 `hostd` with `-content-dir` sends its inventory, which an older appd treats as an unknown frame and disconnects.
3. **Move platform admins into the database.** `-platform-admins-file` still works read-only in this release and is removed in v0.6.0: run `appd admin grant -db … -user <id>` for each admin, then drop the flag. It cannot be combined with `-local-accounts`.
4. **A bootstrap token is printed only when no platform admin exists.** On an existing install with admins, nothing is printed.
5. **The hosting-request step is off by default.** Pass `-hosting-requests` to keep it; its data is kept either way.
6. **Re-run `install.sh`** on Linux servers to get the hostd unit's `StateDirectory`; existing `--agent-credential-file` setups keep working.

### Changed

- Paused the hosting-access request step until provisioning exists (issue #133, issue #47, issue #49). It is now off by default and turned on with the new `appd -hosting-requests` flag (which requires `-oidc-issuer`). Without the flag, the portal's `POST /portal/hosting-requests`, `GET /portal/admin/requests` and `POST /portal/admin/requests/{id}/{decision}` routes and the hosting-request JSON API (`/api/tenants/{id}/hosting-requests` and `/api/admin/hosting-requests...`) are not registered and answer 404, and the Overview's request card and the admin Requests link are not rendered. The `hosting_requests` table, store and approval code are unchanged (no migration), and the flag restores today's behaviour.

### Added

- Added a container image for `hostd` and AssettoServer (issue #129): `deploy/container/` has a Containerfile, `compose.yaml`, a Tailscale-sidecar `compose.tailscale.yaml` and a smoke test. The root filesystem is read-only; config is mounted read-only and all state, including the credential pairing delivers (`$STATE_DIRECTORY`), lives in one named volume. Works with Docker and rootless Podman.
- Added the installed cars and tracks to the portal (issue #18): each server card shows `N cars · M tracks` (or "Content not reported") and links to `GET /portal/servers/{serverID}/content?tenant=N`, which lists tracks (name, layout count, author) and cars (name, author) sorted by name with a Kunos or Third-party badge and a `q` text filter, visible only to members of the server's workspace (anyone else gets 404). `hostd` sends the result of its `-content-dir` scan over the agent channel as new `inventory` frames of at most about 32 KiB (a batch id, part index and total, and a slice of cars and tracks; `MaxFrameBytes` is unchanged), after the scan finishes and on every reconnect, and sends nothing without `-content-dir`. `appd` assembles the parts in order, bounds them (5000 cars, 2000 tracks, 50 layouts per track, 1024 parts, strings clipped to 128 bytes), discards an incomplete or invalid batch, keeps the last complete inventory per server in memory with no migration, and now skips garbled or unknown frames (closing only after 16 in a row) instead of closing the channel on the first. Upgrade `appd` before `hostd`: an older `appd` closes the channel on the unknown frame type.
- Added the onboarding docs and deploy changes (issue #132, slice 5): the README now opens with a four-step Get started (run `appd` with local accounts and HTTPS, redeem the bootstrap token, add users, pair a server by code) with OIDC, minted credentials and the enroll endpoint as advanced sections. `install.sh --agent-url URL` on its own now pairs by code: it adds `-agent URL` to `hostd` through the drop-in and says to read the code with `journalctl -u hostd -f`; `--agent-credential-file` still installs a credential and is an error without `--agent-url`. The URL check now mirrors `hostd -agent` (https, or http for loopback, tailnet addresses and `.ts.net` names) and runs before the installer asks for root. `hostd.service` gained `StateDirectory=hostd` (mode 0700) so the paired credential is saved in `/var/lib/hostd`.
- Added the portal's Add server flow (issue #132, slice 4): an owner (or a platform admin) opens *Add server* on the Servers page, types the code `hostd` printed, checks the hostname (shown as the server's own claim), source address and dial time, names the server and claims it, then lands back on the Servers page. It calls the same `auth.Service` `LookupPair` and `ClaimPair` the API now uses, so authorization (non-members 404, members 403), the 20 attempts a minute per user, and the single generic "invalid or expired" answer are shared and not repeated in the portal; the form posts are covered by the same-origin check like every other portal write. A malformed JSON body to the claim API calls now answers 400 before the role check.
- Added the `hostd` side of pairing (issue #132, slice 3): `hostd -agent <url>` with no `-agent-credential-file` dials `appd`'s pairing endpoint under the same URL and dial-time transport checks as the agent channel, prints `Pair this server: enter code ABCD-EFGH in the portal, valid 10 minutes`, and saves the credential `appd` delivers to `agent-credential` in `-agent-state-dir` (mode 0600 in a 0700 directory; default `$STATE_DIRECTORY`, else `<server-dir>/.hostd`). A restart reuses the saved credential, an expired code is replaced with backoff, and hostd checks the state directory is writable before it pairs. `-agent-credential-file` keeps working and skips pairing.
- Added the appd side of pairing a server by code (issue #132, slice 3): `/agent/v1/pair` issues 8-character Crockford base32 codes that live 10 minutes, work once, and are kept in memory only as a keyed hash, capped at 4 pending per source address and 64 overall, under the agent channel's transport rules. A tenant owner (or a platform admin, for any tenant) confirms with `POST /api/tenants/{id}/servers/claim/lookup` and claims with `POST /api/tenants/{id}/servers/claim`, which mints a tenant-bound credential and delivers it down the waiting connection once; a wrong, expired or used code gives one generic 404, attempts are limited to 20 a minute per user, non-members get 404 and members without the role 403. `appd agent mint` and the enroll endpoint are unchanged. The `hostd` side follows.
- Added built-in local accounts (issue #132, slice 6), so a small self-hosted install signs people in without running an identity provider. `appd -local-accounts -public-url https://...` serves a username and password form at `/login` and keeps no provider; `-oidc-issuer` still works exactly as before and the two modes are exclusive, so `appd` refuses to start with both. A local user is an ordinary `users` row with issuer `appd-local` and subject the lower-cased username, so tenants, teams, sessions and platform admins are unchanged. Passwords are argon2id (64 MiB, 3 passes, 2 threads) with a 16-byte random salt, stored as a PHC string in the new `local_credentials` table (migration 0009) so the cost can be raised later without a migration; usernames are 3 to 32 characters of `a-z0-9_.-` and passwords at least 12 characters. A wrong username and a wrong password give one generic error and take the same time, since an unknown username still pays for a hash, and failures are limited to 10 per address and 10 per username in 15 minutes. While no platform admin exists, `/portal/bootstrap` is open to an anonymous visitor and creates the first account from the bootstrap token, grants it platform admin and signs it in, in one step; the signed-in OIDC redeem path is unchanged, and the page is 404 once any admin exists. `appd user add|reset-password|list -db PATH` manages accounts directly in the database, following `appd admin`: a password is generated and printed once, or read with `-password-stdin`, and is never a command-line argument. Local accounts issue no API access tokens, so `/api/` is browser-session only, `GET /auth/callback` explains that there is no provider, and `hostd -client login` stays OIDC-only. Browser sign-in still needs HTTPS either way, because the session cookie is `__Host-`/`Secure`.
- Added platform-admin bootstrap and management (issue #132), so the first admin no longer needs the `-platform-admins-file` and a restart. `appd` now stores platform admins in a `platform_admins` table (migration 0008, `granted_by` is `bootstrap` or `cli`) and, on startup with no admin present, mints a one-time 32-byte token, stores only its SHA-256 with a 24-hour expiry, and prints it once to stdout with `<public-url>/portal/bootstrap`. Redeeming it there makes the signed-in user an admin in one transaction and spends the token; expired, used and wrong tokens give one generic error, each user is limited to 5 attempts per 10 minutes, and the page answers 404 once any admin exists. `appd admin grant|revoke|list -db PATH [-user ID]` manages admins directly in the database, refuses unknown users, and works without `appd` running. `-platform-admins-file` keeps working read-only for one release and logs a deprecation warning when set.
- Added two more ways to protect the agent channel (issue #132, slice 1): `appd -trusted-proxy <CIDR>` accepts plain HTTP from a TLS-terminating proxy when its direct peer is in the CIDR and it sent `X-Forwarded-Proto: https` (`X-Forwarded-For` is never read, and `/0` is refused), and plain HTTP is accepted when both the connection's local and remote addresses are tailnet addresses (`100.64.0.0/10`, `fd7a:115c:a1e0::/48`). `hostd -agent` now allows `http://` for tailnet IPs and `.ts.net` names, and at dial time refuses a plain-http connection whose resolved address is not loopback or a tailnet IP (so a `.ts.net` name resolved by public DNS never receives the credential). `appd` logs the accepted transports at startup; `-tls-cert` and `-agent-insecure-http` are unchanged. Browser sign-in still needs HTTPS (its cookies are `__Host-`/`Secure`), so this covers servers only.

## v0.4.0 (2026-12-12)

### Added

- Added the portal's Team page (issue #40): a personal workspace explains itself and offers a *Create a team* form, while a team shows its member list with the controls the caller's role allows, read from the database each time. Owners and admins rename and mint one-time invite links (shown on that response only), an invite page confirms by POST and never on GET, and the owner can change roles, transfer ownership or delete the team behind a server-checked confirmation checkbox. A workspace switcher lists the user's teams, and htmx enhances the same no-JavaScript forms.
- Added the portal's hosting-request screens (issue #46): platform admins get a Requests page at `/portal/admin/requests` with a pending/approved/denied filter, and Approve and Deny buttons that swap the row under htmx or redirect back without JavaScript. The navigation shows Requests only to platform admins, decided server-side; a signed-in non-admin gets the portal's 403 page and their POSTs are refused. Approval and denial call the same `auth.Service.DecideHostingRequest` as the API, so the approval event is emitted by one implementation, after commit. A second decision answers 409 with "Already decided: <state>", and the Overview hosting card now shows the decision time and reminds a denied workspace that it may ask again. The Requests table has a caption, scoped column headers and per-row button labels such as "Approve request from <tenant>".
- Added the portal Servers page (issue #50, part 1): each of the workspace's servers shows the state it last reported, whether it is connected, and its `connected`/`ready`/`reachable` checks with a reason, refreshed every 5 seconds from `GET /portal/servers/status` without touching the rest of the card. Owners and admins get Start and Stop forms per server, labelled with the server's name; the role and the server's tenant are re-checked server-side on the post, so a member gets 403 and another workspace's server 404 and is never commanded, and the result is reported honestly without ever claiming Running.
- Added the server-enrollment API (issue #61): a platform admin mints a tenant-bound server credential with `POST /api/admin/tenants/{id}/servers` (shown once, only its SHA-256 stored) and revokes it with `DELETE /api/admin/servers/{agentID}`; tenant members list their servers, with live state and staged enrollment checks, at `GET /api/tenants/{id}/servers`. `install.sh` gained `--agent-url` and `--agent-credential-file`, which enroll a server through a systemd drop-in instead of editing `hostd.service`.

## 2026-12-11

### Added

- Added `deploy/linux/install-appd.sh`, `appd.service` and an example `appd.env`: one script installs appd as a hardened systemd service (dedicated user, release checksum check, config never overwritten), and the Linux deploy README has a runbook for HTTPS (`tailscale cert` or a public certificate), Autentico, the first platform admin and connecting hostd. Nothing was deployed.
- Added the appd portal shell (issue #80): Overview, Servers, Team and Settings with navigation and actions rendered from the caller's role in the current tenant, so a member gets no controls they cannot use and write requests are refused server-side. Pages are server-rendered Go templates with vendored htmx 2.0.11 (SHA-256 pinned by a test), a `script-src 'self'` content security policy, and skip link, landmarks and `aria-current` navigation. Signing in now redirects to `/portal/`, and `GET /` redirects there too.
- Added team creation (issue #40): signed-in users create a team and become its owner, with owner/admin/member roles; owners and admins invite people through one-time tokens (only the SHA-256 hash is stored), members join by accepting an invite, and owners rename, delete, change roles or transfer ownership. Non-members always get 404 and members without the role get 403.
- Added hosting-access requests (issue #46): tenant owners and admins submit a purpose and region, members read their tenant's requests, and platform admins listed in `-platform-admins-file` list, approve or deny them. Approval emits an event after the database commit; an event failure is logged and the approval stays committed.

## 2026-12-09

### Added

- Extended the TLA+ lifecycle model with agent-channel commands, reconnects and stale heartbeats, checking that the server is never shown Running unless observed ready and that no command is applied twice; CI also checks that a seeded replay-after-reconnect bug is caught.
- Added the initial platform proof-of-concept design, including:
  - Windows for the immediate proof of concept and Linux VMs as the scalable hosting target.
  - Go across the host agent and cloud control plane.
  - Local-only host lifecycle administration and an eventual tenant dashboard.
  - Tailscale-first private game connectivity with a manual public-fallback option.
  - Grafana Alloy, VictoriaLogs, and VictoriaMetrics as future operational observability components.
  - Portability requirements for machine-readable driving-performance data and later AI review.
- Added a private GitHub Actions quality-gate design with:
  - A persistent, single-job Linux self-hosted runner.
  - Maintainer approval for untrusted pull requests.
  - Isolated networking and no production-network access.
  - Required Go, integration, TLA+, mutation, vulnerability, dependency, and secret checks.
  - GitHub rulesets enforcing pull-request checks and least-privilege workflow permissions.
- Added user-onboarding design artifacts covering account creation, personal tenant creation, operator-approved hosting access, OIDC, host enrollment, and tenant isolation.
- Added the web interface design for separate admin operations and tenant dashboards, including role enforcement, lifecycle state, stale-data handling, accessibility, and a 60-second minimum refresh interval.
- Added a Grafana Alloy monitoring design covering:
  - Alloy on game hosts and in the control-plane environment.
  - VictoriaLogs and VictoriaMetrics as private operational backends.
  - Pull-based fleet configuration and an OSS Alloy Fleet Manager evaluation.
  - Alloy pipeline catalogs for endpoints, URLs, ports, process checks, and service-specific extensions.
  - Single-node Victoria services with bounded retention and backups for the proof of concept.
  - Tenant-isolated approved summaries while keeping raw host logs admin-only.
  - Deferred catalog inheritance precedence and effective-configuration merge rules.

### Changed

- Clarified that instance lifecycle controls are restricted to platform administrators; tenant users receive a read-only statistics dashboard.
- Clarified that process state and network reachability are separate UI states.
- Clarified that missing or stale data is displayed as Unknown or with the last successful update time, never as zero.
- Clarified that tenant performance telemetry requires consent and is separate from operational logs and metrics.
- Clarified that the first monitoring catalog can provide vetted defaults and service-specific overrides through Fleet Management.

### Documentation

- `docs/assetto-corsa-hosting-design.md`
- `docs/github-actions-quality-gates-design.md`
- `docs/user-onboarding-design.md`
- `docs/web-user-interface-design.md`
- `docs/grafana-alloy-monitoring-design.md`

## 2026-12-10

### Added

- Added a polished onboarding UI design for:
  - A premium enterprise visual direction with balanced workspace density.
  - A persistent role-aware application shell and responsive navigation.
  - A centered, trustworthy OIDC sign-in surface.
  - Separate setup and read-only tenant dashboard sections.
  - Quiet precision styling, geometric humanist typography, and tabular numerals.
  - Icon-and-text semantic states with accessible recovery actions.
  - Near-white and cool-gray surfaces, crisp borders, minimal elevation, restrained motion, and reduced-motion support.
  - A small accessible component library with strict design tokens.
- Added the first Go component: the host lifecycle service for one Assetto Corsa server process (PR #2), including:
  - A lifecycle state machine (Stopped, Starting, Running, Stopping, Failed) defined as one transition table, with a single supervisor goroutine that serializes commands and process events.
  - Idempotent commands: a repeated Start or Stop does nothing, and events from an earlier process attempt are ignored.
  - No automatic restart: an unexpected exit shows Failed with exit details and waits for an explicit Retry.
  - Running only once the server reports ready, using a configurable log-line probe (`-ready-log`) and a timeout that kills a server that never becomes ready (`-ready-timeout`, default 60s).
  - An `os/exec` process adapter that stops the server gracefully, then kills it after a grace period. On Windows it kills at once, because Windows has no graceful stop signal for a console process.
  - The `hostd` binary with a local-only admin screen for Start, Stop, Retry, status, a failure banner, separate Reachability (Unknown until a probe exists), and recent transitions.
  - Local-only protections: loopback-only listening, Host-header checks against DNS rebinding, same-origin and CSRF checks on every command, and a strict Content Security Policy.
  - Structured logs for accepted commands and state transitions, with nothing logged for routine status reads.
  - Tests for the transition table, the supervisor, a real child process, and the HTTP handler. The UI was also checked in a headless browser and with axe accessibility checks.
- Added an explicit `hostd -allow-tailnet` opt-in to bind the unauthenticated admin screen to a Tailscale IP, with startup and page warnings; public and LAN addresses remain refused.
- Added host reachability checks for Tailscale and game-server endpoints, plus copyable internet and Tailscale invite links (PR #5).
- Added required CI quality gates on the private runner, pinned tool versions, and a bounded TLA+ lifecycle model (PR #1).
- Added an on-demand Podman runner for CI (PR #4).

### Known limitations

- The Windows stop path and the recommended AssettoServer ready line (`Starting update loop with an update rate of`) are not yet verified on a real Windows host.
- Without `-auto-start`, hostd starts in Stopped. It does not detect or adopt a server left running by an earlier hostd; stopping hostd stops the managed server.
- The admin screen has no login; it listens on loopback by default, while `-allow-tailnet` explicitly grants control to users on the host's tailnet.
- Start/stop metrics and persistent transition history are not implemented yet.

### Changed

- Expanded the onboarding UI design to cover the complete visual system, layout hierarchy, responsive behavior, and component baseline.

### Documentation

- `docs/onboarding-ui-design.md`

## 2026-12-11

### Breaking

- **The admin screen over Tailscale now needs a password (#57).** A hostd started with `-allow-tailnet` and a Tailscale `-listen` address no longer starts until you also pass `-admin-password-file`. To upgrade, create an owner-only file holding 12 or more characters and add `-admin-password-file /path/to/file` to the hostd command or systemd `ExecStart`. See [the README](README.md#admin-screen-over-tailscale). Loopback setups, the default, need no change.

### Added

- Added personal tenants to `appd` (#45): the first authenticated request creates one personal tenant with its user as owner; `/api/tenants` lists only the caller's memberships, and non-members receive 404 for tenant details.
- Added OpenID Connect sign-in to `appd` (#44): browser sign-in with authorization code and PKCE, server-side sessions, bearer access tokens for `/api/`, `GET /api/me`, and `hostd -client login`, the OIDC device flow for players. It is off unless `-oidc-issuer` is set, works with any standard provider (the chosen one is self-hosted Autentico), and keeps no passwords. New `users` and `sessions` tables (migration 0003). See [the README](README.md#sign-in-with-oidc).
- Added an `apply` action to the agent channel: appd can send a bounded, strictly decoded match to hostd, which uses the local config applier and returns validation problems without writing invalid configuration.
- Added a runner maintenance routine with owner and intervals to docs/private-github-runner.md (#71).
- Added runner/deploy.sh --count N to run several CI runners on one host, with start.sh and stop.sh acting on all of them (#105).
- Added `-version` flags to hostd and appd (#98).
- Added a Linux CI smoke test that builds `hostd`, runs it with the real AssettoServer 0.0.54, verifies readiness, and checks clean shutdown (#54).
- Added an optional Discord server-ready webhook notification, configured through `HOSTD_DISCORD_WEBHOOK`, with an optional voice invite (`-discord-voice`).
- Added `hostd -auto-start` to start the game server when hostd starts (PR #22).
- Added `-listen tailnet:PORT` to resolve this host's Tailscale IPv4 address; this still requires the explicit `-allow-tailnet` opt-in (PR #23).
- Added `hostd -admin-password-file`: the admin screen now requires that password (HTTP Basic, any username) for requests that arrive off loopback, and hostd refuses to start on a non-loopback `-listen` without it (#57). Loopback is unchanged.
- Added installed car and track inventory to the host screen, classifying content as Kunos, third-party, or do not share (PR #29).
- Added a tag-triggered release workflow that publishes Windows and Linux hostd artifacts with SHA-256 checksums.
- Added match setup (`/config`): pick track and layout, cars, max players and sessions from installed content only; "Save and apply" validates everything, rewrites only changed keys, regenerates `entry_list.ini`, and restarts a running server (Stop, save, Start), with "Restore previous config" from the `.bak` copies if it does not come back (#8, #10).
- Added Content Manager download offers for mod content (#21): hostd writes `cfg/cm_content/content.json` from the operator's `cfg/hostd-downloads.json` at startup and before every Start. Only third-party content over https is offered; Kunos and do-not-share content is refused with a reason on the host screen, which also warns when `extra_cfg.yml` lacks `EnableServerDetails: true`.
- Added a report-only `scorecard` CI job that compares per-package coverage, cyclomatic complexity, and mutation efficacy with `quality/baseline.json` in the job summary; `go run ./tools/scorecard update` ratchets the baseline (#33).
- Added loopback `/metrics` lifecycle counters and readiness/stop duration histograms for hostd (#55).
- Added a Linux deployment for existing servers (#42): `deploy/linux/install.sh` installs or updates `hostd` and AssettoServer 0.0.54 (checksum-verified) as the hardened `hostd.service` systemd unit, and is safe to re-run. It comes with example configs and a step-by-step guide in `deploy/linux/README.md`. Validated on an Ubuntu 24.04 Proxmox VM: a player joined over Tailscale, systemd restarts hostd after a crash, and stopping it stops the game server cleanly.
- Added the `appd` application server skeleton (#43): `-listen`, `-db` and `-log-level` flags, JSON logs, `GET /healthz` backed by a database ping, graceful shutdown on SIGINT/SIGTERM, and a pure-Go SQLite store (`modernc.org/sqlite`) with embedded, versioned, idempotent migrations. The release workflow also publishes `appd` for Linux. It has no product features yet.
- A failed reachability check now names the port and the likely fix: "refused" means the game server isn't running, "no answer" points at a firewall. The Linux deploy guide gained a ports and firewall section (#56).
- Added `appd backup` and `appd restore` (#59): `appd backup -db PATH -dir DIR [-keep 14]` writes a consistent online copy named `appd-YYYYMMDDTHHMMSSZ.db` and prunes to the newest N, `appd restore -backup FILE -db PATH` refuses to overwrite an existing database and verifies the backup before placing it. `appd serve` is the existing behaviour, and flags with no subcommand still serve. `deploy/linux` gains a daily `appd-backup.timer`/`.service` example and `restore-drill.sh`, which proves a restored database serves `/healthz`.
- Added the agent channel (#48). `hostd -agent <appd url> -agent-credential-file <file>` dials out to appd and keeps one authenticated connection (HTTP/1.1 upgrade, then newline-delimited JSON). Status and heartbeats go up; start and stop commands come down and run through the lifecycle supervisor like local ones. hostd reconnects with capped, jittered exponential backoff. appd mints credentials with `appd agent mint -db PATH -name NAME` (printed once, stored only as a SHA-256 hash) and revokes them with `appd agent revoke -db PATH -id ID`; a revoked VM is refused on its next connect, any command to it is refused at once, and its live connection is cut off within 30 seconds. A VM whose heartbeats stop shows as Unknown, never its last state. appd serves the channel only over TLS (`-tls-cert`, `-tls-key`); with `-tls-cert` the whole appd listener, including `/healthz`, is TLS. `-agent-insecure-http` is for local development.
- Added an interactive map of the codebase at `docs/floorplan/index.html`, published to GitHub Pages by the `pages` workflow and linked from the README. It covers every subsystem, file and screen with a plain-language name and description, the connections between them, six guided flows and the recent work.

### Changed

- Commands sent to hostd without a returned result are now reported as outcome unknown, because they may have run.
- The quality scorecard now enforces its baseline and is a required check: a coverage, complexity or mutation regression blocks the merge (#68). Two complexity regressions that merged while it was report only were fixed first.
- Moved the roadmap to GitHub milestones and issues. Design docs now keep decisions and rationale only and link to the issues that track the work.
- CI skips the quality gates on documentation-only changes (#69). A required `changes` job classifies the diff with rename detection off, so renaming code to `.md` still runs every gate. `secret-scan` always runs.
- The Linux deploy guide now clones the public repository and lets `install.sh` download `hostd` itself; `--hostd-archive` remains for servers that cannot reach this repository.
