# ASG Bot

ASG Bot is a local WhatsApp companion for Windows or Android Termux. It responds
only in explicitly allowed groups, provides commands and reminders, explains
recognized tone indicators, and can optionally accept queued messages through
an authenticated HTTP API. Ordinary group messages are not stored. The SQLite
database stores the linked-device session, WhatsApp client state, reminders,
identity mappings, and outbound API jobs.

## Meet Monitor browser extension

The companion Google Meet extension is in [`meet-monitor/`](meet-monitor/).
For operators, keep the bot configured with
`ASG_BOT_MEET_CODE=jpy-ymgz-tdo`, set the extension Bot API URL to
`/v1/meet-events`, and let the extension derive `/v1/meet-state` and
`/v1/meet-command` on the same origin. After any code or settings change, reload the unpacked extension and
refresh every open Meet tab. Click the extension button for the Meet Monitor
popup, then use **Open Monitor** when you want the persistent side panel.
Use `/status` to verify monitor state, `/incall` to list participants,
`/pingcall` to mention the WhatsApp group with the current roster, and
`/meet <message>` to post into Meet
chat. See
[`meet-monitor/README.md`](meet-monitor/README.md) for the compact extension
runbook, including the `30s` heartbeat, `45s` content stale window, `90s`
server-offline threshold, silent reconnect baseline, and troubleshooting.

## Prerequisites

- Windows PowerShell, or Termux on Android.
- Go 1.26 (`go version` must report `go1.26.x`).
- A WhatsApp account and phone able to scan a linked-device QR code.

The current build uses the pure-Go `modernc.org/sqlite` driver. A C compiler and
CGO are not required. `github.com/mattn/go-sqlite3` may appear in `go.sum` as a
transitive module, but it is not the database driver imported by this program.

Run all commands below from the repository root. Download dependencies once:

```powershell
go mod download
```

## Configuration

The process reads `config.local.json` from the repository root when present.
Set `ASG_BOT_CONFIG_FILE` to use another JSON file. Environment variables
override matching file values, so secrets can remain in the environment while
stable group IDs live in the ignored local file. Copy `config.example.json` to
`config.local.json` as a starting point; never commit the local file.

| Variable | Required | Format and default |
| --- | --- | --- |
| `ASG_BOT_CONFIG_FILE` | No | Path to a JSON configuration file. Defaults to optional `config.local.json`. |
| `ASG_BOT_ADMIN_NUMBERS` | Yes | Comma-separated WhatsApp phone numbers containing digits only, including country code but no `+`, spaces, or punctuation. These users may run `/die`. |
| `ASG_BOT_ALLOWED_GROUPS` | Yes | Comma-separated numeric WhatsApp group JIDs in `<digits>@g.us` form. Messages from every other chat are ignored. Display names are not accepted. |
| `ASG_BOT_ACCOUNTABILITY_GROUP` | No | Numeric JID for the main Accountability Subscribers group. It is automatically added to the allowed groups. |
| `ASG_BOT_ACCOUNTABILITY_CALENDAR_ENABLED` | No | Enables read-only Google Calendar timing sync. Defaults to `false`. |
| `ASG_BOT_ACCOUNTABILITY_CALENDAR_ID` | With Calendar sync | ID of the dedicated calendar shared with the service account. |
| `ASG_BOT_ACCOUNTABILITY_CALENDAR_CHAT_ID` | With Calendar sync | WhatsApp group JID containing the matching exercise routines. It must be in the allowed groups. |
| `ASG_BOT_ACCOUNTABILITY_CALENDAR_CREDENTIALS_FILE` | With Calendar sync | Absolute path to an untracked Google service-account JSON key. |
| `ASG_BOT_DB_PATH` | No | SQLite file path. Defaults to `whatsmeow.db` in the current directory. |
| `ASG_BOT_LOG_LEVEL` | No | One of `TRACE`, `DEBUG`, `INFO`, `WARN`, `ERROR`, or `DISABLED`. Defaults to `INFO`; values are case-sensitive. |
| `ASG_BOT_API_ENABLED` | No | Case-insensitive literal `true` or `false`; no other aliases are accepted. Defaults to `false`. |
| `ASG_BOT_API_ADDR` | No | Listen address used when the API is enabled. Defaults to `127.0.0.1:8080`. Keep the loopback host when using a local tunnel. |
| `ASG_BOT_API_TOKEN` | When API enabled | Bearer token containing at least 32 characters. Generate a random secret; never commit or expose it in extension source. |
| `ASG_BOT_API_TARGET_GROUP` | When API enabled | Legacy API destination setting; Meet reflection uses the Meet notification group below. |
| `ASG_BOT_MEET_NOTIFICATION_GROUP` | No | Destination for every Meet-originated event and message. Defaults to the first allowed group other than the Accountability group. |
| `ASG_BOT_API_ALLOWED_ORIGINS` | No | Comma-separated exact `chrome-extension://<extension-id>` origins. Empty denies browser cross-origin requests while allowing clients that send no `Origin`, such as curl. |
| `ASG_BOT_ATTENDANCE_ENABLED` | No | Enables the private dashboard at `/attendance/`. Requires the API and defaults to `false`. |
| `ASG_BOT_ATTENDANCE_SESSION_SECRET` | When attendance enabled | Random session-signing secret containing at least 32 characters. |

Whitespace around comma-separated entries is removed, but empty entries are
invalid. Obtain the numeric group JID from trusted WhatsApp/whatsmeow diagnostic
output before starting the bot; do not substitute the group's display name.
All Meet reflection—including presence, media, `/w`, and debug chat—uses the
Meet notification group. The Accountability group receives no Meet reflection.

The JSON file accepts the equivalent keys `adminNumbers`, `allowedGroups`,
`accountabilityGroup`, `accountabilityCalendarEnabled`,
`accountabilityCalendarId`, `accountabilityCalendarChatId`,
`accountabilityCalendarCredentialsFile`, `dbPath`,
`logLevel`, `apiEnabled`, `apiAddr`,
`meetCode`, `apiToken`, `apiTargetGroup`, `meetNotificationGroup`, and
`apiAllowedOrigins`, `attendanceEnabled`, and `attendanceSessionSecret`.
The legacy `attendanceEmail` and `attendancePasswordHash` keys are accepted but
ignored. Unknown keys are rejected to catch configuration typos.

Example for the current PowerShell session:

```powershell
$env:ASG_BOT_ADMIN_NUMBERS = "15551234567,15557654321"
$env:ASG_BOT_ALLOWED_GROUPS = "120363012345678901@g.us"
$env:ASG_BOT_ACCOUNTABILITY_GROUP = "120363012345678902@g.us"
$env:ASG_BOT_DB_PATH = (Join-Path $PWD "whatsmeow.db")
$env:ASG_BOT_LOG_LEVEL = "INFO"
```

### Exercise accountability Calendar

Use a dedicated Google Calendar rather than granting access to a personal
calendar:

1. Enable Google Calendar API in a Google Cloud project and create a service
   account with a JSON key.
2. Create a calendar such as `Exercise Accountability` and share it read-only
   with the service account's `client_email`.
3. Copy the calendar ID from Google Calendar settings.
4. Store the JSON key outside the repository with owner-only file permissions,
   then configure the four Calendar settings above.
5. Event titles must exactly match an existing routine name, such as `Gym`,
   `Swimming`, `Walk to office`, `Walk home`, or `Daily correctives`.

The bot synchronizes at startup and every two minutes. Event start and duration
override that occurrence; moving or deleting an event moves or skips it.
All-day events and unknown titles are ignored. Calendar access is read-only.

Routine administrators can also use:

- `/routine list`
- `/routine move Gym today 6pm`
- `/routine set Gym Tue Thu 6pm`
- `/routine pause Swimming until Jan 3`
- `/routine skip Walk to office tomorrow`

Enable the API for a desktop session with a randomly generated token:

```powershell
$bytes = New-Object byte[] 48
[Security.Cryptography.RandomNumberGenerator]::Fill($bytes)
$env:ASG_BOT_API_TOKEN = [Convert]::ToBase64String($bytes)
$env:ASG_BOT_API_ENABLED = "true"
$env:ASG_BOT_API_ADDR = "127.0.0.1:8080"
$env:ASG_BOT_API_TARGET_GROUP = "120363012345678902@g.us"
$env:ASG_BOT_MEET_NOTIFICATION_GROUP = "120363012345678901@g.us"
$env:ASG_BOT_API_ALLOWED_ORIGINS = "chrome-extension://abcdefghijklmnop"
```

For an isolated acceptance run, use a new temporary database:

```powershell
$env:ASG_BOT_DB_PATH = Join-Path $env:TEMP "asg-bot-$([guid]::NewGuid().ToString('N')).db"
```

Environment variables set this way last only for the current PowerShell
process. Do not commit phone numbers, group JIDs, or database files.

## Start and pair

Start the bot:

```powershell
go run .
```

With a new database, the terminal prints `No existing session found` and a QR
code. On the phone, open WhatsApp, go to **Settings > Linked devices > Link a
device**, and scan the terminal QR code. Keep the terminal wide enough for the
code to render cleanly. Successful startup prints:

```text
WhatsApp client connected successfully!
Bot is running. Press Ctrl+C to exit.
```

The configured database persists both pairing state and reminders. Reusing its
path reconnects the existing session without another QR scan. To force fresh
pairing, stop the bot and select a new database path. Deleting the old database
also deletes its reminders and stored session.

Only exact group JIDs in `ASG_BOT_ALLOWED_GROUPS` are processed. Direct
messages and unlisted groups receive no response. Unknown slash commands are
ignored by command routing, but recognized tone indicators such as `/s` can
still trigger an automatic tone response.

## Automatic deployment on Windows

Install auto-deploy once from a clean pull of this repository:

```powershell
powershell -ExecutionPolicy Bypass -File .\scripts\deploy\install-auto-deploy.ps1 `
  -ConfigPath .\config.local.json
```

This creates a dedicated checkout at
`%LOCALAPPDATA%\ASGBotDeploy`, checks `origin/master` every minute, builds the
new bot binary without running test suites, and then updates the checkout and
restarts the bot. The current bot stays online during the build. Build failures
are recorded without replacing the running release. Scheduled checks and the
managed bot run hidden without opening terminal windows.

The installer also adds an **ASG Bot** notification-area icon at login. Its
status dot is green when the bot is online, red when offline, and amber during
deployment. Hovering shows bot status, Meet Monitor version, and deployed
commit. Right-click it to check for updates, restart the bot, open logs, or
exit the tray. Exiting the tray does not stop the bot or auto-deployer; the
icon returns at the next login or installer run.

Remove the previously loaded unpacked Meet Monitor once, then load it from:

```text
%LOCALAPPDATA%\ASGBotDeploy\meet-monitor
```

Changing the unpacked-extension path may produce a new Chrome extension ID.
If it does, update `apiAllowedOrigins` in
`%LOCALAPPDATA%\ASGBotDeploy\config.local.json` to that exact
`chrome-extension://<id>` origin. The deployer generates the extension's local
API URL and token from `config.local.json`; these credentials remain untracked
and are applied automatically by Meet Monitor.

Meet Monitor checks the GitHub manifest version every minute. After the
deployment checkout updates, it reloads itself and refreshes only configured
Meet tabs. Every extension code change must increment
`meet-monitor/manifest.json`; bot-only changes do not need a version bump.

Useful operations:

```powershell
# Status
Get-ScheduledTask -TaskName "ASG Bot Auto Deploy","ASG Bot Status"

# Run one update immediately
powershell -ExecutionPolicy Bypass -File `
  "$env:LOCALAPPDATA\ASGBotDeploy\scripts\deploy\auto-deploy.ps1" `
  -DeployRoot "$env:LOCALAPPDATA\ASGBotDeploy"

# Preview whether an update is pending
powershell -ExecutionPolicy Bypass -File `
  "$env:LOCALAPPDATA\ASGBotDeploy\scripts\deploy\auto-deploy.ps1" `
  -DeployRoot "$env:LOCALAPPDATA\ASGBotDeploy" -CheckOnly

# Uninstall the task and stop the managed bot, preserving config and logs
powershell -ExecutionPolicy Bypass -File `
  .\scripts\deploy\uninstall-auto-deploy.ps1
```

Deployment logs are in `%LOCALAPPDATA%\ASGBotDeploy\logs`. Pass
`-RemoveFiles` to the uninstall script only when the preserved checkout,
configuration, and logs should also be deleted.

## Supported behavior

Send these exact commands in an allowed group:

- `/ping` replies `Pong!`.
- `/echo <text>` repeats the supplied text.
- `/help` lists non-admin commands.
- `/status` shows bot, WhatsApp, and Meet monitor health.
- `/incall` lists the current Meet roster. Its header defines `cam on, mic off`
  as the default and rows show only `cam off` or `mic on` exceptions.
- `/pingcall` mentions every member of the current WhatsApp group and includes
  the current Meet roster.
- `/meet <message>` posts a message to the monitored Meet chat.
- `/remind <request>` creates a reminder from natural-language time and
  message text. Supported forms include:
  - `/remind @Alex "submit the form" tomorrow at 3pm`
  - `/remind tomorrow at 3pm @Alex "submit the form"`
  - `/remind @Alex in 20 minutes to join the call`
  - `/remind me to stretch in 30 minutes`
  - `/remind in 30 minutes "stretch"`
- `/rlist` lists the sender's reminders and their numeric IDs in this group.
- `/rupdate <id> <new request>` updates one owned reminder, for example
  `/rupdate 3 tomorrow at 4 pm call Mom`.
- `/rdelete <id>` deletes one owned reminder.
- `/map` shows admin-only identity mapping help.
- `/map add @person username | Canonical Name | Meet Name` creates a mapping.
- `/map alias username | Another Meet Name` adds another Meet alias.
- `/map show username`, `/map list`, and `/map remove username` inspect and
  manage mappings. Usernames and Meet aliases are unique.
- `/die` replies and shuts down the bot, but only when sent by a number in
  `ASG_BOT_ADMIN_NUMBERS`.

Use WhatsApp's mention picker for recipient reminders; typed `@name` text
without mention metadata is not accepted. Each reminder may have at most one
mentioned recipient. With no recipient mention—including the `me` form—the
requester is the delivery target. Ambiguous input, multiple recipients,
malformed quotes, missing times, and empty reminder bodies are rejected with
usage examples rather than guessed.

The requester owns the reminder even when someone else receives it. Only the
requester can list, update, or delete it, and ownership is also scoped to the
group. Updating a reminder preserves its original recipient. At delivery, the
recipient is mentioned and the message identifies the requester, for example:

```text
@Alex Yatin asked me to remind you to "submit the form"
```

Self-reminders use:

```text
@Yatin you asked me to remind you to "stretch"
```

Messages containing a tone indicator defined in `tone/tone_commands.json`
(for example, `That was easy /s`) receive an automatic explanation. This
behavior, like commands, is limited to allowed groups.

## Message queue API

The API starts only after WhatsApp authentication succeeds. Submitted jobs are
stored in SQLite, survive restarts, and are always sent to
`ASG_BOT_API_TARGET_GROUP`. An omitted `sendAt` means immediate delivery; a
scheduled value must be a future RFC 3339 timestamp no more than one year away.
Message text is limited to 4,096 Unicode code points and request bodies to
16 KiB.

Submit from PowerShell with `curl.exe` (PowerShell's `curl` alias has different
argument handling):

```powershell
$body = @{
  text = "Queued from the desktop"
  idempotencyKey = [guid]::NewGuid().ToString()
} | ConvertTo-Json -Compress

$job = curl.exe --fail-with-body -sS `
  -H "Authorization: Bearer $env:ASG_BOT_API_TOKEN" `
  -H "Content-Type: application/json" `
  --data-binary $body `
  http://127.0.0.1:8080/v1/messages | ConvertFrom-Json

curl.exe --fail-with-body -sS `
  -H "Authorization: Bearer $env:ASG_BOT_API_TOKEN" `
  "http://127.0.0.1:8080/v1/messages/$($job.id)"
```

For a scheduled request, include a timestamp such as
`"sendAt":"2026-10-27T09:30:00+05:30"`. Submission returns `202 Accepted`.
Status is one of `pending`, `sending`, `sent`, or `failed`.

### Google Meet events

The Meet Monitor extension submits its raw event records to
`POST /v1/meet-events` using the same bearer token. The extension remains
configured against `/v1/meet-events` and derives `/v1/meet-state` on the same
server for heartbeat and monitor status snapshots. It polls
`/v1/meet-command` to deliver messages queued by `/meet <message>`. The server validates,
deduplicates, formats, and queues events for the configured target group:

Ordinary Meet chat is local-only. Participants use `/w <message>` in Meet to
send that message to WhatsApp. The extension's temporary Debug mode reflects
all Meet chat for troubleshooting.

- `🎥 Alex joined the call.`
- `🎥 Alex left the call.`
- `🎙️ Alex muted their mic.`
- `🎙️ Alex unmuted their mic.`
- `📷 Alex turned their camera on.`
- `📷 Alex turned their camera off.`
- `💬 Alex said: Hello`

The endpoint never accepts a destination; every event goes through the same
persistent single-group outbound queue. Replaying an identical event returns
the existing job.

The `idempotencyKey` must be stable across client retries. Repeating the same
key and payload returns the existing job; reusing a key with different text or
schedule returns `409 Conflict`. Delivery is best-effort at-least-once. A
stable WhatsApp message ID reduces duplicates after a crash, but cannot
transactionally couple WhatsApp delivery to SQLite. Send failures retry up to
five times with delays of 5 seconds, 30 seconds, 2 minutes, and 10 minutes;
the fifth failed attempt becomes `failed`.

All routes, including `/healthz`, require the bearer token. The service also
limits each remote address to 120 requests per minute. Treat the token, database,
group JIDs, and API responses as secrets. Do not log request bodies or tokens,
put tokens in URLs, commit them, or embed them in a distributed extension.
Use a per-install secret storage mechanism for the extension.

### Private attendance dashboard

When attendance is enabled, accepted Meet roster snapshots are converted into
durable attendance spans in the existing private SQLite database. The dashboard
at `/attendance/` provides day, week, month, and year views in IST. It excludes
the monitor account, resolves configured Meet aliases to canonical names, and
marks monitor outages as unknown gaps instead of claiming that someone left.
The browser API never returns WhatsApp JIDs, phone numbers, or Google
participant IDs.

The dashboard also records camera on/off and microphone muted/unmuted spans
from each accepted Meet snapshot. Day view combines call presence and media
state into one color-coded timeline per person, with known-state duration
totals beside it. The timeline always covers the full day and leaves monitor
downtime blank and uncounted; activity resumes on the same person's row after
monitoring returns. Media history starts when this schema is deployed because
older snapshots did not retain state transitions.

The dashboard refreshes every five seconds, in step with the bot and Meet
monitor heartbeats. Green Bot and Meet monitor lights mean their latest
heartbeat is fresh; the bot allows 15 seconds and the Meet monitor allows
45 seconds because Chromium may throttle its timer while the screen is off.
A red light means the corresponding heartbeat exceeded that window.

Every mapped member can sign in with their WhatsApp number and receives a
six-digit code from the bot in a private chat. Codes expire after 10 minutes,
are single-use, allow at most five attempts, and are rate-limited per number.
Complete phone numbers and codes are stored only as keyed hashes; the challenge
retains a masked phone hint for the verification screen. A signed, secure
session cookie grants access to the full group dashboard; the bearer token
used by the Meet extension is not exposed to the browser. Put the signing
secret only in the private runtime configuration:

```json
{
  "attendanceEnabled": true,
  "attendanceSessionSecret": "at-least-32-random-characters"
}
```

For `attendance.yatin-aditya.in`, create a remotely managed Cloudflare Tunnel
and add a public hostname with service
`http://127.0.0.1:8080`. Cloudflare creates the DNS route. Copy the tunnel token
to a private file in Termux and install it without putting the token in Git or
shell history:

```sh
umask 077
cat >"$HOME/attendance-tunnel.token"
# Paste the token, press Enter, then Ctrl-D.
./scripts/deploy/configure-attendance-tunnel-termux.sh \
  --token-file "$HOME/attendance-tunnel.token"
rm -f "$HOME/attendance-tunnel.token"
```

The phone deploy supervisor starts and recovers this named tunnel. Its private
token is stored at
`~/.local/share/asg-bot-deploy/attendance-tunnel.token`; logs are written to
`~/.local/share/asg-bot-deploy/logs/attendance-tunnel.log`. Cloudflare Access
can be added as a second authentication layer later.

### Chrome extension and Cloudflare Tunnel

Copy the installed extension ID from `chrome://extensions` and configure its
exact origin as `chrome-extension://<extension-id>`. Keep
`ASG_BOT_API_ALLOWED_ORIGINS` empty until browser access is required. CORS is a
browser boundary, not authentication; every extension request still needs the
bearer token.

Meet Monitor protects the token from content-script access, persists
not-yet-accepted events in local extension storage, and retries them with
backoff. It sends queued events sequentially to avoid exhausting the API's
per-address rate limit. Use HTTPS for remote URLs; plain HTTP is accepted only
for `localhost`, `127.0.0.1`, or `::1` development endpoints.

Keep the bot bound to `127.0.0.1`. Configure Cloudflare Tunnel to forward one
HTTPS hostname to `http://127.0.0.1:8080`; do not expose port 8080 directly on
the LAN or Internet. TLS terminates at Cloudflare and the loopback hop remains
local to the device. Cloudflare Access is recommended as a second
authentication layer, but it does not replace the application bearer token.
Restrict the tunnel hostname to this service and configure a catch-all
not-found rule. Consult current Cloudflare documentation for tunnel
installation, credentials, DNS, and Access policy because those commands and
dashboards can change.

### Termux operation

Install Termux from F-Droid or GitHub, then install the required packages,
clone the repository, create the private runtime directory, and build:

```sh
pkg update
pkg install git golang openssl termux-api
git clone https://github.com/YatinAdityaT/ASG-bot.git "$HOME/asg-bot-src"
cd "$HOME/asg-bot-src"
mkdir -p "$HOME/asg-bot"
go build -o "$HOME/asg-bot-src/asg-bot" .
```

Keep the database in Termux's private home directory rather than shared
storage. Export the same variables shown above using shell syntax:

```sh
export ASG_BOT_ADMIN_NUMBERS='15551234567'
export ASG_BOT_ALLOWED_GROUPS='120363012345678901@g.us'
export ASG_BOT_DB_PATH="$HOME/asg-bot/whatsmeow.db"
export ASG_BOT_LOG_LEVEL='INFO'
export ASG_BOT_API_ENABLED='true'
export ASG_BOT_API_ADDR='127.0.0.1:8080'
export ASG_BOT_API_TOKEN="$(openssl rand -base64 48)"
export ASG_BOT_API_TARGET_GROUP='120363012345678901@g.us'
export ASG_BOT_API_ALLOWED_ORIGINS=''
```

Start the built bot with:

```sh
cd "$HOME/asg-bot-src"
./asg-bot
```

Run from the source directory so the executable can read
`tone/tone_commands.json`; keep only mutable runtime data in `$HOME/asg-bot`.

Persist the generated token in a private, mode-`600` environment file instead
of generating a new value at every boot. Do not place secrets directly in a
world-readable Termux:Boot script. Install the official Termux:API companion
and its Termux package from the same trusted source as Termux. Before starting
the bot, run `termux-wake-lock`; release it with `termux-wake-unlock` only after
shutdown. In Android settings, disable battery optimization for Termux and
allow background activity. Android can still stop background processes, so
monitor the service and expect queued jobs to resume after restart.

For boot startup, install the official Termux:Boot companion from the same
source as Termux, open it once, and place an executable launcher under
`~/.termux/boot/`. The launcher should acquire the wake lock, source the
private environment file, change to the repository or binary directory, and
start the bot and tunnel with logs redirected to private files. Test the
launcher interactively before relying on reboot behavior.

#### Termux auto-deploy

The included Termux deployer polls `origin/master`, builds an update in a
detached staging worktree, fast-forwards the checkout, restarts the bot, and
rolls back the executable if the new process exits during startup. Mutable
state, logs, the executable, and the private config are stored under
`~/.local/share/asg-bot-deploy`.

Use a phone-specific config. Its `dbPath` should be an absolute private Termux
path such as `/data/data/com.termux/files/home/asg-bot/whatsmeow.db`. Initially
use only the testing group and set `apiEnabled` to `false`; running two bot
instances in the same groups produces duplicate responses.

After installing and opening the Termux:Boot companion once:

```sh
cd /path/to/your/repository
git pull
pkg install git golang termux-api
chmod +x scripts/deploy/*termux.sh
./scripts/deploy/install-auto-deploy-termux.sh \
  --config ./config.phone.json
```

The installer deploys immediately, starts a background supervisor, and creates
`~/.termux/boot/asg-bot-auto-deploy`. Disable battery optimization and allow
background activity for Termux, Termux:API, and Termux:Boot.

Inspect status without keeping the bot attached to a terminal:

```sh
tail -f ~/.local/share/asg-bot-deploy/logs/auto-deploy.log
tail -f ~/.local/share/asg-bot-deploy/logs/bot.stdout.log
cat ~/.local/share/asg-bot-deploy/runtime/deployed-commit.txt
```

The first WhatsApp pairing QR is written to `bot.stdout.log`. Display that log
in Termux and scan the QR from the WhatsApp account's primary phone.

#### Choose the active bot host

Only the platform named in
`scripts/deploy/active-bot-target.txt` runs the WhatsApp bot process. Valid
values are `windows` and `termux`. Both auto-deployers continue pulling and
building updates; the inactive host stops only its bot process, so the Windows
Meet extension and deployment tasks remain available.

To switch hosts, change the file to exactly one target, commit it, and push to
`master`. Both hosts apply the selection on their next one-minute poll.

#### Port the phone runtime to Windows

The runtime transfer scripts preserve the linked WhatsApp session, mappings,
reminders, attendance history, configuration, Calendar credentials, and
Cloudflare tunnel token. They do not copy the Android Chromium profile or local
assistant model.

First update the phone checkout and create an encrypted cutover bundle. The
`--cutover` flag pauses the phone bot, Meet monitor, tunnel, and local assistant
before SQLite is backed up, preventing the laptop and phone from running the
same WhatsApp session:

```sh
cd ~/ASG-bot
git pull
chmod +x scripts/deploy/export-runtime-termux.sh
./scripts/deploy/export-runtime-termux.sh \
  --cutover \
  --output "$HOME/storage/downloads/asg-bot-port.tar.gz.enc"
```

Choose a strong transfer passphrase and copy the encrypted file from the
phone's Downloads folder to the laptop. From a clean Windows clone, import it:

```powershell
powershell -ExecutionPolicy Bypass -File `
  .\scripts\deploy\import-runtime-windows.ps1 `
  -BundlePath "$HOME\Downloads\asg-bot-port.tar.gz.enc"
```

The importer rewrites phone-only absolute paths, installs Windows auto-deploy,
and leaves the Windows bot inactive while Git still targets Termux. If a tunnel
token was present, install the dashboard tunnel from elevated PowerShell:

```powershell
powershell -ExecutionPolicy Bypass -File `
  .\scripts\deploy\install-attendance-tunnel-windows.ps1
```

Load the Meet Monitor from
`%LOCALAPPDATA%\ASGBotDeploy\meet-monitor`, sign in to Google Meet, and update
`apiAllowedOrigins` in the imported config if the extension ID changed. After
sign-in, install its persistent Chrome task using the signed-in profile
directory shown on `chrome://version`:

```powershell
powershell -ExecutionPolicy Bypass -File `
  "$env:LOCALAPPDATA\ASGBotDeploy\scripts\deploy\install-meet-monitor-windows.ps1" `
  -ProfileDirectory "Profile 7"
```

The task starts Meet Monitor at login, allows it to run on battery, and
restarts Chrome after a failed exit. It uses synthetic media devices, and the
extension confirms that both camera and microphone are off before joining.
The Windows auto-deployer also watches monitor health every minute; after
three continuous minutes offline it restarts the monitor, with a ten-minute
cooldown to prevent restart loops. Then perform the single coordinated cutover:

```powershell
powershell -ExecutionPolicy Bypass -File `
  .\scripts\deploy\switch-active-host.ps1 -HostName windows
```

Both deployers apply the tracked target within one minute. Verify `/ping`,
`/status`, `/incall`, the dashboard, and one test reminder before deleting the
encrypted bundle. To cancel before switching, resume the phone with:

```sh
./scripts/deploy/export-runtime-termux.sh --resume-only
```

#### Headless Meet Monitor on Termux

The phone can run native Termux Chromium on an Xvfb virtual display. This keeps
the Meet page and extension rendered while Android's physical display is fully
off. The WhatsApp bot host and Meet monitor host are selected independently:

The retired Samsung M32 deployment, exact known-working commit, restoration,
and decommission steps are archived in
[`docs/phone-runtime-runbook.md`](docs/phone-runtime-runbook.md).

- `scripts/deploy/active-bot-target.txt` selects the WhatsApp bot.
- `scripts/deploy/active-meet-monitor-target.txt` selects the Meet browser.

Keep the bot target on `termux`. The monitor target defaults to `windows` so
publishing the runtime does not activate an unconfigured phone or create
duplicate events.

With the phone connected, install the runtime:

```powershell
.\scripts\deploy\install-termux-x11-adb.ps1 `
  -ApkPath C:\path\to\termux-x11-universal-release.apk
```

Use an official Termux:X11 APK from the Termux project and keep the APK version
compatible with the `termux-x11-nightly` package installed in Termux.

```sh
cd ~/ASG-bot
git pull
chmod +x scripts/deploy/*termux.sh scripts/deploy/headless-meet-browser.sh
./scripts/deploy/install-headless-meet-termux.sh \
  --deploy-root "$PWD"
```

Install and open the Termux:X11 Android app. Perform the one-time visible
Google login with the same persistent profile used by the headless runtime:

```sh
./scripts/deploy/run-headless-meet-termux.sh \
  --deploy-root "$PWD" \
  --setup
```

After confirming that Meet opens and the extension is loaded, close Chromium
and mark the profile ready:

```sh
./scripts/deploy/activate-headless-meet-termux.sh \
  --deploy-root "$PWD"
```

Change `scripts/deploy/active-meet-monitor-target.txt` to `termux`, commit, and
push. The existing auto-deployer starts the headless browser supervisor without
opening a terminal. Disable or close the old Vivaldi Meet tab before cutover.

For a 30-minute physical-screen-off acceptance:

```sh
./scripts/deploy/check-headless-meet-termux.sh \
  --deploy-root "$PWD" \
  --duration 1800
```

Logs are private under
`~/.local/share/asg-bot-deploy/headless-meet/logs`. To roll back without
affecting the phone bot or its database, change only
`active-meet-monitor-target.txt` back to `windows`.

## Stop

Press **Ctrl+C** in the running PowerShell window. The bot cancels its scheduler,
stops and waits for the API, waits for scheduler work, disconnects WhatsApp,
closes SQLite, and prints `Shutting down bot...`. The admin-only `/die` command
performs the same application shutdown after its reply is sent.

## Verify

Run the automated gates from the repository root:

```powershell
gofmt -d .
go vet ./...
go test ./...
go build ./...
git diff --check
git status --short
```

`gofmt -d .` should print nothing. The vet, test, build, and diff-check commands
should exit successfully. `git status --short` is informational and should show
only changes you intentionally made.

## Live acceptance

Automated tests do not authenticate with WhatsApp. Complete this check manually:

1. Set valid admin numbers and the test group's numeric JID.
2. Set `ASG_BOT_DB_PATH` to a new temporary path as shown above.
3. Run `go run .`, scan the QR code, and confirm the connected/running messages.
4. In the allowed test group, verify `/ping`, `/echo acceptance`, and `/help`.
5. Create a self-reminder due in a few minutes, use `/rlist` to get its ID,
   update it with `/rupdate`, and confirm the updated reminder mentions you at
   delivery.
6. Create a reminder for one mentioned participant. Confirm its acknowledgement,
   requester-only visibility in `/rlist`, exact recipient mention and requester
   attribution at delivery, and that the recipient cannot update or delete it.
7. Create another reminder and delete it with `/rdelete`; confirm it disappears
   from `/rlist`.
8. Confirm ambiguous input and a request with multiple mentions return usage
   examples without creating reminders.
9. Send a tone indicator such as `Acceptance test /s` and confirm the automatic
   explanation.
10. Confirm the same commands are ignored in an unlisted group.
11. Confirm the bot log contains no SQLite lock errors.
12. Press Ctrl+C and confirm clean shutdown.

For message-queue release acceptance, use a controlled maintenance window.
Never start a second process against the active production database. Stop the
old process cleanly, preserve and reuse its database, enable the API with a new
32-or-more-character random token and loopback address, and initially leave
browser origins empty. Confirm the existing WhatsApp session authenticates and
existing reminders still work. Then:

1. Verify an invalid bearer token returns `401`.
2. Submit one immediate job with a unique idempotency key and verify it appears
   exactly once in the configured target group.
3. Submit one job scheduled a few minutes ahead and verify it appears exactly
   once at the expected time.
4. Poll both status URLs until each reports `sent`.
5. Submit a synthetic event to `POST /v1/meet-events`, poll the returned job,
   and confirm the formatted Meet message appears exactly once.
6. Confirm the logs contain no SQLite lock errors.
7. Stop the process cleanly before restoring normal service configuration.

## Troubleshooting

### HTTP 405 or “client outdated”

WhatsApp rejects stale client protocols with HTTP 405. Confirm the selected
whatsmeow version and update it before rebuilding:

```powershell
go list -m go.mau.fi/whatsmeow
go get go.mau.fi/whatsmeow@latest
go mod tidy
go test ./...
go build ./...
```

Review and commit the resulting `go.mod` and `go.sum` changes separately. If
the error remains, use a new temporary database to force QR pairing. Do not
delete the normal database unless losing its stored session and reminders is
acceptable.

### Configuration error

Startup reports the exact invalid variable. Admin entries must be digits only;
group entries must be numeric JIDs ending in `@g.us`; the log level must use one
of the uppercase values above. Set both required variables before retrying.

### QR code cannot be scanned

Enlarge the terminal, use a standard dark-on-light terminal theme, and retry
with a fresh database path. Ensure the phone has network access and that the
terminal stays open while pairing.

### Database cannot be opened

Use an absolute path in a writable directory, ensure its parent directory
exists, and make sure another process is not holding the database. Preserve the
same path across normal restarts if pairing and reminders must persist.