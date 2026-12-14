# Phone runtime archive and restoration

This document records the Samsung M32 deployment that previously hosted the
ASG WhatsApp bot and headless Google Meet monitor. The phone installation was
retired on 14 December 2026 after the runtime and private data had been moved
to the Windows laptop.

## Known-working revision

The last repository revision with both tracked phone targets active was:

```text
809a023f6ac8bd7aa3b5e443c3bbb9d68104c37f
```

At that revision:

- `active-bot-target.txt` was `termux`.
- `active-meet-monitor-target.txt` was `termux`.
- Meet Monitor was version `1.12.18`.
- The native Termux Chromium minimum was `158.0.8127.36`.
- The orphaned-monitor self-healing fix from `b368455` was included.

Commit `121ec8e` was the intentional cutover that changed both active targets
to Windows. Do not change either target back to `termux` unless the phone has
first been fully restored and tested; otherwise the phone and laptop can run
the same WhatsApp linked-device database concurrently.

## What was installed

The final phone design used:

- the pre-existing Termux app (`com.termux`);
- Termux:X11 (`com.termux.x11`);
- native Termux packages `chromium`, `dbus`, `termux-x11-nightly`,
  `xorg-server-xvfb`, `python`, `curl`, `jq`, `util-linux`, and repository
  helpers;
- a persistent Chromium profile and generated unpacked Meet Monitor extension;
- Termux auto-deploy and supervisor scripts;
- Cloudflare Tunnel for the attendance site;
- Tailscale (`com.tailscale.ipn`) for remote maintenance.

Vivaldi (`com.vivaldi.browser`) was an earlier visible-browser experiment. It
was not part of the final native headless design, but was installed for this
project and retired with it.

Private phone state lived under:

```text
~/.local/share/asg-bot-deploy
```

The checkout lived at:

```text
~/ASG-bot
```

The headless browser profile, generated extension, logs, and PID files lived
below:

```text
~/.local/share/asg-bot-deploy/headless-meet
```

## Private backup

The cutover created an AES-256-CBC encrypted runtime bundle containing the
WhatsApp linked-device database, mappings, reminders, attendance history,
configuration, and optional private runtime files. A copy and its passphrase
were retained on the Windows laptop under:

```text
%LOCALAPPDATA%\ASGBotTransfer
```

That off-phone copy is the rollback source. Secrets and runtime databases are
deliberately not stored in GitHub.

## Exact historical reproduction

For investigation or exact reproduction, clone the repository and inspect the
known-working tree without changing the production targets:

```sh
git clone https://github.com/YatinAdityaT/ASG-bot.git
cd ASG-bot
git checkout 809a023f6ac8bd7aa3b5e443c3bbb9d68104c37f
```

The historical setup sequence was:

```powershell
.\scripts\deploy\install-termux-x11-adb.ps1 `
  -ApkPath C:\path\to\termux-x11-universal-release.apk
```

Then, inside Termux:

```sh
cd ~/ASG-bot
chmod +x scripts/deploy/*termux.sh scripts/deploy/headless-meet-browser.sh
./scripts/deploy/install-auto-deploy-termux.sh
./scripts/deploy/install-headless-meet-termux.sh --deploy-root "$PWD"
./scripts/deploy/run-headless-meet-termux.sh --deploy-root "$PWD" --setup
```

After signing the Meet bot account into Chromium and closing the setup browser:

```sh
./scripts/deploy/activate-headless-meet-termux.sh --deploy-root "$PWD"
./scripts/deploy/check-headless-meet-termux.sh \
  --deploy-root "$PWD" \
  --duration 1800
```

Only after the acceptance check passes should the two active-target files be
changed to `termux` and pushed.

## Recommended future restoration

Prefer current `master` over the historical checkout for a future production
restore, because current security and data-migration fixes may be newer:

1. Install Termux from its trusted source and Termux:X11 from the official
   Termux:X11 release.
2. Clone current `master` to `~/ASG-bot`.
3. Restore or create the untracked `config.local.json`.
4. Restore the encrypted runtime with a copy of the Windows import/export
   tooling, or deliberately pair a new WhatsApp linked device.
5. Run the two installers and the visible `--setup` login above.
6. Keep camera and microphone disabled and complete the 30-minute acceptance
   check.
7. Confirm `/status`, `/incall`, `/meet`, dashboard heartbeats, mappings,
   reminders, and routines.
8. Switch the tracked targets only after confirming the Windows instance is
   stopped or inactive.

Tailscale is optional and is only needed for remote ADB/maintenance. Never
expose ADB port `5555` directly to the public internet.

## Decommission procedure

The retirement procedure is:

1. Confirm both tracked active targets are `windows`.
2. Confirm an encrypted off-phone rollback bundle exists.
3. Stop the phone bot, monitor, tunnel, and supervisors.
4. Remove `~/ASG-bot` and `~/.local/share/asg-bot-deploy`.
5. Remove project-created shared-storage scripts, logs, extension exports, and
   the phone copy of the encrypted bundle.
6. Remove the added native Termux browser/X11 packages.
7. Disable Tailscale always-on VPN and battery exceptions.
8. Uninstall Termux:X11, Tailscale, and Vivaldi.
9. Keep the pre-existing Termux app itself unless the owner explicitly asks to
   remove it.
10. Verify no ASG bot, Chromium/X11, Cloudflare, or Tailscale processes remain.
