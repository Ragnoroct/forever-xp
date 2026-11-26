# Forever XP

WoW Forever XP tracker with a Windows Setup app, a local command-line client,
and a Discord bot. Setup installs the tracker and syncs the characters you
choose for the Discord board.

## Set up a player PC

1. Get the Setup EXE and HTTPS server address from your board operator. Save
   the EXE in a folder you can keep, such as `Documents\Forever XP`. Most
   Windows PCs use x64. Set the `FOREVER_XP_SERVER_ORIGIN` user environment
   variable to the HTTPS server address. Open Setup to find WoW Forever and
   install the tracker. Setup shows its version in the window title.
2. Open the private Discord board. Click **Link Channel** or run `/xp-link`
   in its channel. Paste the private code into **Channel Links** in Setup and
   click **Link Channel** within ten minutes. Setup shows your Discord name
   and the channel it linked. Repeat with a fresh code from each board you
   want to link.
3. In WoW Forever, log in to the character you want to share and type `/reload`
   in WoW chat. If **Forever XP Tracker** is missing from WoW's AddOns list,
   restart WoW once. When updating the tracker during play, reload a second
   time to write a save using the new version.
4. In Setup, go to **Characters**, choose the saved character and channel,
   and click **Add**. Wait for the character and XP to appear on the board,
   or click **Refresh levels** in Discord. WoW writes later saves when you
   `/reload`, log out, or exit.

Each character shares to one channel. In an existing row, choose a different
unshared character, a different channel, or both, then click **Apply**.
Servers without character replacement still allow channel changes. Use
**Remove** to stop sharing the character, or use
**Unlink** to remove this PC's access to a channel while preserving shares
already on the board. In the bot's private code reply, click **PC links** and
confirm **Disconnect all PCs** to revoke this Discord account's PC links and
unused codes.

Use **Level range** on the shared Discord board to exclude or include one of
your characters in the two-level comparison. Excluded characters stay visible
with their XP.

Channel managers can use **/xp-ignore add-character** with a full character
name or **/xp-ignore add-player** with Discord’s username picker. The board
still shows those characters and their XP. Their Difference column shows a
dash, and they are omitted from the two-level gap and catch-up calculations.
Use **/xp-ignore list** to view the rules and **/xp-ignore remove-character**
or **/xp-ignore remove-player** to remove one.

With **Run in background** on, closing the window hides Setup and keeps XP
syncing. Double-click the tray icon or reopen the same Setup EXE to show the
window again. With background mode off, closing the window exits Setup.
If Setup starts with Windows, it opens visibly when background mode is off.
Hover over **Run in background** to see Setup’s recent median RAM and CPU usage.

Use **Show tray icon** in **Run Doctor** to hide or show Setup in the notification
area. To stop sync, choose **Quit** in the tray menu or in **Run Doctor**.
**Start with Windows**, **Run in background**, **Auto-update**, and
**Show tray icon** default to on. GitHub updates require a configured release
channel.

If your character is missing, check that the tracker is enabled for that
character in WoW and `/reload` again. If Setup rejects a code, get a fresh
one from the Discord board for your Setup connection. If Setup shows
**err: server unavailable**, it keeps the PC link and retries. Use **Run Doctor**
to choose a different WoW folder or copy a support report with versions and
connection status. Send the report to the board operator if the problem persists.

Each PC links with a private Discord code. Server status and character sync
require the saved PC credential. Use Setup 0.3.1 or later for servers that
require credentials for status. Replacing an older Setup executable preserves
the saved PC link. The server operator configures the Discord bot credential
on the server.

## Windows Setup in C#

Run the build from the Forever XP repository in PowerShell with Python 3.11
or later.

```powershell
python .\setup-csharp\build-native.py
```

The first build downloads the pinned .NET SDK, Microsoft linker, and Windows
SDK libraries into the local build cache. The script uses them without an
administrator prompt. It outputs one native `forever-xp-setup.exe` in
`dist/setup-win-x64`. Use `--arch x86` or `--arch arm64` to change targets.
Set the `FOREVER_XP_SERVER_ORIGIN` user environment variable before opening a
normal build. Use an HTTPS origin such as `https://tracker.example` with no URL
path. For local pilot testing, use the command under [Local Discord pilot](#local-discord-pilot).
The player can double-click the configured EXE from a normal Windows account. Setup reads
FXP1–3 save files and sends XP and capture metadata for characters assigned to
linked boards. Up and down arrows on rows set the display order on this PC.
Hover over **Status** to see the individual checks. Prepared Setup updates can
apply while the window is hidden.

Setup 0.3.5 builds as a native Windows executable for x64, x86, and Arm64.
Background refresh keeps available sharing and Doctor actions clickable. A
click that needs server access runs after the current refresh finishes.
If character sync fails while Setup is connected, it keeps the loaded
sharing actions available while it retries.
The x64 and x86 apps use the isolated mock tests below for the folder picker,
tracker installation and update, Discord pairing, selected-only uploads,
settings, restart, and outage recovery. The C# and Go clients read each
other's test PC links. Clean standard-user Windows 10/11 Home and Pro, native
32-bit Windows 10, and Arm64 runtime testing remain open.

### Prepare a GitHub release

Use the public repository that will host the Windows update assets. Build all
three assets with that repository embedded as their update channel.

```powershell
python .\setup-csharp\build-native.py --release --update-repo OWNER/REPO
```

Create a stable release with a tag matching the tracker TOC version, such as
`v0.3.5`. That version drives Setup's assembly and file versions. The build
checks that the Lua runtime version matches it. Attach the three EXEs from
`dist/setup-release` using their generated
filenames. Each Windows client selects the asset for its own architecture and
verifies the SHA-256 digest published by GitHub. Standard local builds can use
`--update-repo OWNER/REPO` to opt into this channel.

For signed releases, Authenticode-sign and timestamp each EXE before uploading
it. Use your Windows SDK SignTool and installed code-signing certificate. For
example, from the repository root, substitute your certificate's thumbprint.

```powershell
signtool sign /sha1 THUMBPRINT /fd SHA256 /tr https://timestamp.digicert.com /td SHA256 .\dist\setup-release\forever-xp-setup-win-x64.exe
signtool verify /pa .\dist\setup-release\forever-xp-setup-win-x64.exe
```

Once the matching tag is on GitHub and any signing is complete, attach the
assets with GitHub CLI.

```powershell
$releaseAssets = (Get-ChildItem .\dist\setup-release -File -Filter 'forever-xp-setup-win-*.exe').FullName
gh release create v0.3.5 $releaseAssets --repo OWNER/REPO --verify-tag --title 'Forever XP Setup 0.3.5'
```

After Setup is signed, it accepts updates signed with the same trusted
certificate. The updater leaves an installed signed app in place if Windows
cannot verify the replacement.

### Watch an isolated Setup test

After building Setup, run this from the Forever XP repository.

```powershell
python .\tests\setup-qa.py
```

The read-only **Forever XP Setup QA** window shows the current test step and
captured Setup window. Move or resize the viewer where you want it. Leave it
open to watch later runs in the same window, or close it from the title bar.
Use `--arch x86` to test the x86 build, or `--headless` to run without the viewer.

The runner uses a private Win32 desktop, a temporary WoW folder, and a mock
API on loopback. It sends actions to Setup's controls directly and keeps the
host desktop active. The native folder-picker capture masks its file list
and navigation. The viewer uses Windows PowerShell and the built-in Windows
desktop libraries.

### Verify Setup with the Go service

Run this from the repository root in PowerShell on a Windows 10/11 PC with
AF_UNIX support and Python 3.11 or later. Build Setup first. Substitute the
x86 EXE path to repeat on an x86 build.

```powershell
$env:FOREVER_XP_TEST_SETUP = (Resolve-Path .\dist\setup-win-x64\forever-xp-setup.exe).Path
go test ./server -run '^TestNativeSetupIntegration$' -count=1 -v
```

The test starts the production Go app, broker handlers, and disk-backed SQLite
on disposable local sockets. A Discord test fixture supplies interactions and
receives the bot's Discord REST messages. Native Setup runs on a private
Windows desktop with empty link and settings files, a supplied fixture WoW
path, and synthetic WoW saves. The test covers private board creation, single-use
codes, two channel links on one PC, selected-only XP, the shared and private
chart, moving and removing a share, service interruption, saved-link recovery,
and device revocation. See the [operator guide](server/README.md#first-live-check)
for the live Discord and player-PC checks.

### Test Setup by hand

On a PC with Windows child sessions enabled, open the local QA desktop from
the Forever XP repository. The desktop window can stay open between tests.

```powershell
powershell.exe -NoProfile -STA -ExecutionPolicy RemoteSigned -File .\tests\open-qa-desktop.ps1
```

Use `-WallpaperPath` to display a local image while Windows connects. The
window fits the whole image at its original aspect ratio. If you signed in
before child sessions were enabled, Windows may prompt for your account
credentials. Click **Retry** after a failed connection to reuse the window.

The launcher matches the child desktop to its monitor's Windows scale and
requests a native pixel area when you resize the viewer. An app can extend
past the visible desktop in a small window.

Open a terminal inside **Forever XP QA Desktop**, navigate to the Forever XP
repository, and start Setup against the mock service.

```powershell
python .\tests\setup-qa.py --manual
```

The mock window title shows its version and ends in **(Test)**. Use
`ABCDEFGHIJKLMNOP` to link **#forever-party** and `QRSTUVWXYZABCDEF` to
link **#weekend-party**.
The mock folder has two sample characters. Choose **Quit** in Doctor or the
tray to remove the temporary profile. The child desktop shares the Windows
user's files, so use the mock command for fixture-based testing.

## Run on Windows

Put `forever-xp.exe` in a writable folder and run it in PowerShell.

```powershell
.\forever-xp.exe discover
.\forever-xp.exe watch
```

`discover` prints the Forever install and config paths. It checks a running
Forever client first, then the Battle.net registry and common install folders.
`watch` can install the addon while WoW is open. Try `/reload` after installation.
If Forever XP Tracker is missing from the in-game AddOns list, restart WoW once
so it can discover the new addon. Once the addon is loaded, `/reload`, logout,
or exit saves the current level and XP. The client polls every five seconds and
prints completed saves. Updates to existing Lua files can install while WoW is
open and load on `/reload`. Changes to the addon's load configuration apply
when WoW closes.
With no arguments the executable runs `watch`. Ctrl+C stops it.

Use `install` to install or update once, or `scan` to print one existing
snapshot. All commands accept `-config path` after the
command name.

The client creates `config.txt` next to the executable. Edit it in Notepad and
restart the client to apply changes.

```ini
# Blank uses automatic discovery. An absolute parent folder also works.
wow_path=D:\Games\WoW\_forever_

# Blank shows the latest recorded character.
character=First Surname
```

The addon captures level and XP when entering the world, gaining XP, or
leveling up. WoW writes the last valid capture through its SavedVariables
mechanism on `/reload`, logout, or exit. The addon samples while in the world
and accepts a zero XP maximum only when WoW confirms the level cap. After
updating from an older addon version during play, use `/reload` to load the
update and `/reload` again to write a fresh snapshot. The client reads only
its own save files and treats them as data. Each new client build carries its
own addon version and can update an older managed copy.

The current capture format (`FXP3`) records the Lua addon's version, the WoW
server time in Unix seconds, and the event that triggered the reading. The
client still reads `FXP1` and `FXP2` records and leaves fields that those
formats lack unknown. Update the pilot server before the Windows client, and
the Windows client before the addon, when upgrading an existing pilot.

## Build

Use Go 1.25 or later and build on Windows.

```powershell
$env:CGO_ENABLED = '0'
go test ./...
go build -o dist/forever-xp.exe .
```

## Windows setup demo

Double-click `dist/forever-xp-setup-demo.exe`. The demo automatically finds WoW
Forever, opens a native Windows folder picker with **WoW folder**, and shows the
latest local save. Enter `PARTY123` to try **Link PC** and **Reconnect**.
Pairing is simulated, and selections reset when the window closes.

Build the separate preview executable on Windows with Go:

```powershell
$env:CGO_ENABLED = '0'
go build -tags setupdemo -ldflags '-H windowsgui' -o dist/forever-xp-setup-demo.exe .
```

## Local Discord pilot

Follow the [Discord operator guide](server/README.md#discord-pilot) to run the
bot on your own PC. On the same PC, open the native Setup EXE in PowerShell
with the loopback server origin. This opens **Forever XP Setup** for the live
pilot, where you can use codes from its Discord board.

```powershell
.\dist\setup-win-x64\forever-xp-setup.exe --server http://127.0.0.1:8080
```

Follow [Set up a player PC](#set-up-a-player-pc) from step 2. Windows protects
the saved PC link for the current user and server origin. Get a fresh code
when switching from the local pilot to the hosted HTTPS origin. The character
picker shows the WoW ruleset before the name, such as `PVP | First Last`.
Older saves without a ruleset show `Pending | First Last`.
