# Forever XP server

The Go server runs the Discord bot and a loopback device API. Start with one
private Discord test channel. Run the Windows pilot for same-PC testing.

## Discord pilot

1. Create a bot application in the [Discord Developer Portal](https://discord.com/developers/applications).
   Configure Guild Install with the `bot` and `applications.commands` scopes.
2. Invite the bot to your server. In the intended private text channel, deny
   **View Channel** to `@everyone`, grant access to the players, and give the
   bot **View Channel**, **Send Messages**, **Attach Files**, and **Read Message
   History**. The channel manager who sets up the first board needs **Manage
   Channels**. Leave the bot's administrator permission and privileged intents disabled.
3. Copy the private channel link from Discord. In
   `https://discord.com/channels/GUILD_ID/CHANNEL_ID`, the first ID is the
   server and the second is the channel. Put those IDs in the settings below.
4. Start the service, then run `/xp-board` in the private channel as the
   channel manager. Repeat in each configured channel. The shared board posts
   once and the bot edits it as XP arrives.

### Start a Windows pilot

Open PowerShell in the repository root. Replace the two ID placeholders.
The token prompt keeps the token out of command history and gives it to the
server locally. Stop the pilot with Ctrl+C.

```powershell
go build -o .\dist\forever-xp-server.exe ./server
$env:FOREVER_XP_DISCORD_GUILD = 'GUILD_ID'
$env:FOREVER_XP_DISCORD_CHANNELS = 'CHANNEL_ID'
$env:FOREVER_XP_DB = Join-Path (Get-Location) 'forever-xp-pilot.db'
$pilotToken = Read-Host 'Discord bot token' -AsSecureString
$env:FOREVER_XP_DISCORD_TOKEN = [System.Net.NetworkCredential]::new('', $pilotToken).Password
try {
    .\dist\forever-xp-server.exe
} finally {
    Remove-Item Env:\FOREVER_XP_DISCORD_TOKEN
    $pilotToken.Dispose()
}
```

In a second PowerShell window, check that the device API is listening. A
request without a device credential returns an empty HTTP 404. Open
[native Setup in local pilot mode](../README.md#local-discord-pilot) to link
with a Discord code and check the authenticated connection.

```powershell
curl.exe -sS -o NUL -w '%{http_code}\n' http://127.0.0.1:8080/api/v1/status
```

| Variable | Meaning |
| --- | --- |
| `FOREVER_XP_DISCORD_TOKEN` | Bot token. Store it privately on the host. |
| `FOREVER_XP_DISCORD_GUILD` | ID of the Discord server. |
| `FOREVER_XP_DISCORD_CHANNELS` | Comma-separated private text channel IDs. |
| `FOREVER_XP_DISCORD_USERS` | Optional extra allowlist. By default the private channel grants access. |
| `FOREVER_XP_DB` | Database path. Defaults to `forever-xp.db` in the working directory. |
| `FOREVER_XP_LISTEN` | Device API loopback listener. Defaults to `127.0.0.1:8080`. |

**Refresh levels** or **/xp-refresh** updates the board from the latest uploads and gives you a
private copy of the same chart. Use **Refresh levels** on that reply to update
it in place, or **Open shared board** to jump to the shared message. A channel
manager can run **/xp-board** again to restore a deleted board.

The chart shows full character names, gray dots on a whole-level grid, and
signed differences such as `+1.8 lvl`. Longer names wrap to fit. The chart
uses the lowest eligible saved primary as `0 lvl`, or the lowest eligible
saved character when there are no eligible primary saves. The green bar and
yellow dashes show the range through `+2 lvl`, including on solo charts.
Pending saves are labeled, and long rosters show up to 18 chart rows with an
overflow count. The text roster shows exact XP and when WoW last saved it.

Click **Level range** on the shared board and choose one of your shared
characters to exclude or include it. The character stays on the board with
its XP either way. The setting follows the character if you move it to another
board. If all saved characters are excluded, their levels still plot and the
guide and differences are blank.

Members with **Manage Channels** can use **/xp-ignore** in a configured
private channel. **add-character** matches the full character name regardless
of case. **add-player** uses Discord’s username picker and applies to every
character from the selected account, including after the user's username
changes. These rules are saved per board. Ignored characters keep their XP
and chart dots and show a dash in the Difference column.
Use **/xp-ignore list** to see the rules and **remove-character** or
**remove-player** to remove a rule. A character counts again when all matching
rules are removed and its owner has included it in **Level range**.

The bot posts one message when the same group of eligible saved primaries comes
back within two levels. It uses the same XP-based levels as the chart. Changes
to party membership or range eligibility set a fresh baseline. The message
links to the board and uses no mentions.

Players can use **/xp-link** in the channel or **Link Channel** on the roster
to get a private one-time code. The reply shows the board and when the code
expires. The code is valid for ten minutes. Paste it into **Channel Links**
in Forever XP Setup, then click **Link Channel**. Setup shows the player's
Discord display name and lets them choose where to share each character.
Repeat for each board they want to link.

Stop sharing a character to remove it from its board. Unlinking a board
removes this PC's access while leaving existing shares and links on other
PCs in place. In the private code reply, **PC links** opens a confirmation.
Choose **Disconnect all PCs** there to revoke that account's device
credentials and unused codes.

If Discord denies command registration, the server prints an install link
targeted to the configured server. A member with Manage Server permission
can open it to authorize the bot and its commands.

### First live check

1. Run `/xp-board` as the channel manager and open the posted board. Have a
   player click **Link Channel**. Confirm only the player sees the code reply.
2. Have the player follow [the player setup steps](../README.md#set-up-a-player-pc)
   with one character. Confirm the board shows its name, saved time, exact
   XP and chart. Check **Refresh levels** returns a private chart with a link
   to the shared one.
3. Restart the service. From the same Setup window, sync a later WoW save and
   confirm the existing board updates without asking for a fresh code. Check
   **Run Doctor** if Setup reports a connection error.
4. Verify HTTPS from a second player PC and repeat pairing and a later save. The operator
   retains the Discord bot token on the host. Player PCs link with one-time
   channel codes.

The [isolated integration test](../README.md#verify-setup-with-the-go-service)
covers the application flow with fixture Discord interactions. Live Gateway
registration and permissions, WoW discovery and `/reload`, hosted DNS and
TLS, and second-PC pairing need the live check above.

## Device API

| Method and path | Request and response |
| --- | --- |
| `GET /api/v1/status` | Authenticated connection check. Returns `service` (`forever-xp`), the integer `api_version`, `channel_linking`, and `character_replacement`. The startup log records the build version. |
| `POST /api/v1/channel-links` | Send `{"code":"…"}`. Returns `device_token`, `discord_username` (the display name), and `channel_id`. Include the existing bearer to add another channel for the same Discord account. `/api/v1/pair` is an alias. |
| `GET /api/v1/channel-links` | Returns links held by this device, including board IDs and whether they are currently accessible. Shows board names when accessible. A temporarily throttled access check returns HTTP 503 so Setup retries. |
| `DELETE /api/v1/channel-links/{id}` | Removes this device's channel link, even if the channel is no longer accessible. Returns HTTP 204 if the link is already absent. The device remains signed in. |
| `PUT /api/v1/characters` | Send an array of `game_key` and `display_name` values. Updates the owner's catalog. |
| `GET /api/v1/characters` | Returns the owner's catalog with server character IDs, a `tracking` flag, and `channel_id` when assigned to an accessible board linked to this device. |
| `GET /api/v1/channels` | Returns linked private tracker channels the owner can still view and their primary selection in each. |
| `PUT /api/v1/characters/{id}/channel` | Send `{"channel_id":"…"}` to share a character or move it between linked boards, or `{"channel_id":null}` to stop sharing. Changing an assignment requires access to its current linked board. If `character_replacement` is true, also send `replace_with_character_id` and `expected_channel_id` to replace the current character while setting the destination `channel_id` in one transaction. The replacement must be owned by the same account and unassigned. A stale source or occupied replacement returns HTTP 409. |
| `PUT /api/v1/channels/{id}/selection` | Legacy selection replaces the owner's character list and optional `primary_character_id` on one linked board. An empty list clears the selection. A character already shared to another board returns HTTP 409. |
| `PUT /api/v1/characters/{id}/snapshot` | Send `saved_at`, `level`, `xp`, and `max_xp` for a linked character. Optional metadata is `addon_version`, `capture_event`, and `client_version`. |

Use `Authorization: Bearer <device_token>` for status, catalogs, selections,
XP, and existing channel links. The one-time Discord code authorizes the
first link. The API returns an empty HTTP 404 for missing, invalid, expired,
or revoked credentials, and for unknown routes and unsupported methods.
Requests denied by channel or account scope return an empty HTTP 403.
Setup checks authenticated status after linking the PC.

## Storage

[`schema.sql`](schema.sql) defines the initial SQLite schema for channel
selections and XP. Enable SQLite foreign keys on every server connection.
Store Discord IDs as strings and times as Unix seconds. The server applies
schema migrations on startup. Existing records keep their original XP and
timestamps with empty strings for unknown metadata. Existing device links
inherit boards where the owner previously selected characters. Old unscoped
codes expire on migration. If a character was selected on multiple boards, the
migration keeps a primary assignment first, then uses the smallest channel ID
to break ties. Characters start eligible for the level range. Deploy the app
and Discord broker from the same build so the broker can serve the new controls.

## Channel selections

Each character can be shared to one board at a time. A board can include
several characters from the same player. It can use one of them as primary for
party level-gap calculations. Moving a character removes it from its previous
board and adds it to the new board in one transaction.

## Character identity and XP

The catalog stores an opaque server character ID and a stable game character
key per owner. Display names can change. Verify the game key on live Forever
before implementing registration and send only the chosen catalog metadata.

Uploads require a revocable device credential, a character assigned to one of
that device's linked boards, and current Discord access to the board. Store the
latest snapshot per character. An explicitly shared character carries its latest
snapshot when moved. Accept a newer save time on upload, keep the receipt time
separately, and preserve the newer snapshot if an older upload retries.

`saved_at` is the WoW server time when the addon captured the snapshot.
`received_at` is the host time when the server accepted the upload. In
`latest_character_snapshots`, `addon_version` identifies the Lua that
captured it, `capture_event` records the WoW event, and `client_version`
identifies the Windows uploader. The server sets `server_version` itself.
Those fields are stored with the accepted snapshot and omitted from the
Discord board.
