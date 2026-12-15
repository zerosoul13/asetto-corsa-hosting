# Race against AI

The AI cars on your server can race you, instead of driving around like traffic. This needs **RubberbandPlugin**, a plugin for AssettoServer. We don't ship the plugin: you install it yourself, and hostd detects it.

## What you need

- **AssettoServer 0.0.54.** The plugin depends on that version's internals. After an upgrade of AssettoServer, AI stays off until the plugin supports the new version.
- **RubberbandPlugin**, from the [ACServerWrapper releases](https://github.com/KevinVermln/ACRustServerWrapper/releases).
- **An AI line for your track layout** (`ai/fast_lane.ai`). Most Kunos tracks and many mods include one in your game install, and hostd can copy it to the server for you.

## Install the plugin

1. Download `ACServerWrapper-<version>.zip` from the [releases page](https://github.com/KevinVermln/ACRustServerWrapper/releases). The release lists a SHA-256 for the zip. Check it in PowerShell:
   ```powershell
   Get-FileHash .\ACServerWrapper-0.7.0.zip -Algorithm SHA256
   ```
2. Unzip it and copy the folder `ACServerWrapper\plugins\RubberbandPlugin\` into the `plugins\` folder next to `AssettoServer.exe`. You should end up with:
   ```
   <server>\plugins\RubberbandPlugin\RubberbandPlugin.dll
   ```
   You only need the plugin folder, not the rest of the wrapper.
3. Nothing else to do. hostd notices the plugin within a few seconds, and the plugin stays off until you turn on AI opponents.

## Check it worked

- **hostd's screen** shows the **AI** card with AssettoServer 0.0.54 and the plugin version.
- **In the portal**, the server's **Configure** page shows **AI opponents**. If it doesn't, the page says why in one sentence, for example "RubberbandPlugin not installed" or a version that doesn't match.

## Give the layout an AI line

AssettoServer reads AI lines only from `content\tracks\<track>\ai\` in the server folder, never per layout. If the layout you picked has no AI line on the server:

- **Your game install has one:** use **Copy AI line from your game install**, either on the portal's Configure page (owners and admins) or on hostd's screen. hostd copies that layout's `ai\` folder into the server's track folder and remembers which layout it is for.
- **Your game install has none:** AI can't run on that layout. Pick another layout or track.

For a track with several layouts, the server holds one layout's AI line at a time. Copy again after switching layouts.

## Turn AI on

On the server's **Configure** page, under **AI opponents**, choose the number of AI cars, a difficulty (Easy, Medium, Hard, Expert or Impossible) and whether they may overtake, then press **Apply**.

- A running server asks before it restarts, as for any config change.
- AI cars take their own grid slots, so your server's total is your players plus the AI cars, up to the layout's pit boxes.
- A setup that includes AI can be saved as a preset, such as "Thursday GT3 vs Hard AI".

To turn AI off, clear **AI opponents** and apply.

## License

RubberbandPlugin is a separate program by its own authors, under the GNU Affero General Public License v3.0, the same license as AssettoServer. Its source is at [ACRustServerWrapper/plugins-src/RubberbandPlugin](https://github.com/KevinVermln/ACRustServerWrapper/tree/main/plugins-src/RubberbandPlugin), and its license ships in the release zip as `LICENSE.txt`. This repository contains none of its code. hostd only detects the plugin and writes its settings into `extra_cfg.yml`.
