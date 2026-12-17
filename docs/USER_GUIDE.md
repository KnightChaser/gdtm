# User Guide (`gdtm` — Google Drive Transfer Manager)

## Prerequisites

- **OS:** Windows 11 x64 (or Windows 10 x64 with WebView2).
- **Microsoft Edge WebView2 Runtime:** Pre-installed on Windows 11. If missing, install the [Evergreen Standalone Installer](https://developer.microsoft.com/en-us/microsoft-edge/webview2/).

## Installation, Launch & Uninstall

- **Standalone binary:** Place `gdtm.exe` in any folder (e.g., `C:\Program Files\gdtm\`) and launch it.
- **Optional NSIS Installer:** If built with `-Installer` (requires NSIS `makensis`), run the generated installer. Uninstalling removes the application binary while **preserving** `%LOCALAPPDATA%\gdtm` by default so your transfer checkpoints and preferences are not lost.

## Data Paths

- **SQLite database & checkpoints:** `%LOCALAPPDATA%\gdtm\gdtm.db` (WAL mode, `synchronous=FULL`).
- **Downloads:** Written to `<target>.<jobId>.part` in the destination directory and atomically renamed to `<target>` only after verification succeeds.

## First Upload & Download

1. Complete [OAUTH_SETUP.md](OAUTH_SETUP.md) and sign in via **Settings**.
2. **Upload:**
   - (Optional) Open **Google Drive** tab, browse to your target folder, and click **Set as Upload Destination**.
   - On **Transfers**, click **↑ Upload files** and select one or more local files.
3. **Download:**
   - Open **Google Drive** tab, locate a binary file (Google-native Docs/Sheets/Slides and shortcuts are disabled with an explanation), click **Download**, and choose a local destination folder.

## Queue Controls & Telemetry Settings

- **Single active job:** `gdtm` runs one active transfer at a time in FIFO order.
- **Controls:** Use **Pause**, **Resume**, **Cancel**, and **Details** on the active transfer card.
- **Settings:** Configure **Unit system** (`IEC` vs `SI`), **Speed unit** (`MiB/s`, `MB/s`, `Mbps`), **Percent precision** (`0–6`), and **Chunk size** (`4–256 MiB`, default `64 MiB`). Changes to chunk size apply to new jobs only.

## Session Expiry & Failure Recovery

- **Upload session expiry:** Google Drive resumable upload sessions expire after ~1 week of inactivity. If a session expires (`404`/`410`), `gdtm` first checks whether the pre-generated file ID already committed; otherwise it enters `ActionRequired` (`session_expired`) and asks for your approval before restarting from 0.
- **Crash / Reboot recovery:** On startup, any jobs that were in-flight (`Preparing`, `Transferring`, `RetryWaiting`, `Verifying`, `Pausing`, `Cancelling`) are automatically recovered to `Paused` with their last durable `ConfirmedOffset`. Click **Resume** to probe the server and continue without re-sending the confirmed prefix.

## Troubleshooting

- **Disconnected / 401 `invalid_grant`:** Re-authenticate in **Settings → Sign in with Google** using the same Google account.
- **Download `target_exists`:** `gdtm` refuses to overwrite existing local files by default. Move/rename the existing file or choose another directory.
- **Corrupt database:** `gdtm` runs `PRAGMA quick_check` on startup and refuses to destructively reset a corrupt `gdtm.db`. Back up `%LOCALAPPDATA%\gdtm\gdtm.db` before investigating.
