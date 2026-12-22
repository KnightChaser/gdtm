<div align="center">
  <img src="build/appicon.png" alt="gdtm logo" width="96" />
  <h1>gdtm — Google Drive Transfer Manager</h1>
  <p>
    A standalone Windows 11 x64 desktop application for <strong>reliable, resumable, checksum-verified large-file transfers</strong> between your local filesystem and Google Drive.
  </p>
  <p>
    <img src="https://img.shields.io/badge/go-%2300ADD8.svg?style=for-the-badge&logo=go&logoColor=white" alt="Go" />
    <img src="https://img.shields.io/badge/Wails-red?style=for-the-badge&logo=wails&logoColor=white" alt="Wails" />
    <img src="https://img.shields.io/badge/react-%2320232a.svg?style=for-the-badge&logo=react&logoColor=%2361DAFB" alt="React" />
    <img src="https://img.shields.io/badge/typescript-%23007ACC.svg?style=for-the-badge&logo=typescript&logoColor=white" alt="TypeScript" />
    <img src="https://img.shields.io/badge/vite-%23646CFF.svg?style=for-the-badge&logo=vite&logoColor=white" alt="Vite" />
    <img src="https://img.shields.io/badge/sqlite-%2307405e.svg?style=for-the-badge&logo=sqlite&logoColor=white" alt="SQLite" />
    <img src="https://img.shields.io/badge/Google%20Drive-4285F4?style=for-the-badge&logo=googledrive&logoColor=white" alt="Google Drive" />
    <img src="https://img.shields.io/badge/Windows%2011-%230079d5.svg?style=for-the-badge&logo=windows11&logoColor=white" alt="Windows 11" />
  </p>
</div>

Verified in real-world usage with multi-day, multi-reboot **273+ GiB** Google Drive uploads and full streaming SHA-256 verification.

---

## Showcase

| Live Transfer & Chunk Telemetry | Source SHA-256 Fingerprinting |
| :---: | :---: |
| <img src="docs/assets/screenshots/transfer-live.jpg" alt="Live transfer telemetry" width="440" /> | <img src="docs/assets/screenshots/hashing-progress.jpg" alt="SHA-256 hashing progress" width="440" /> |
| *Dual progress bar, buffered chunk activity, live ETA & speed* | *Real-time streaming SHA-256 scan with throughput & ETA* |

| Dedicated Queue Tab & FIFO Pipeline | Google Drive Explorer |
| :---: | :---: |
| <img src="docs/assets/screenshots/queue-pipeline.jpg" alt="Queue FIFO pipeline" width="440" /> | <img src="docs/assets/screenshots/drive-explorer.jpg" alt="Google Drive Explorer" width="440" /> |
| *Live FIFO pipeline, queue progress & safe `Queued`/`Paused` reordering* | *In-folder search, sorting, on-demand preview & batch download* |

| History & Lifetime Statistics | Transfer Details & Checksums |
| :---: | :---: |
| <img src="docs/assets/screenshots/history-stats.jpg" alt="History and lifetime stats" width="440" /> | <img src="docs/assets/screenshots/transfer-details.jpg" alt="Transfer details modal" width="440" /> |
| *Lifetime totals, filters, Unicode sort & SHA-256 verification status* | *Exact byte counts, timestamps & one-click copyable SHA-256 hashes* |

| Global Speed Graph | Windows System Tray |
| :---: | :---: |
| <img src="docs/assets/screenshots/speed-graph.jpg" alt="Global speed graph" width="440" /> | <img src="docs/assets/screenshots/system-tray.jpg" alt="Windows system tray" width="440" /> |
| *qBittorrent-style upload/download graph (`1m`–`3h`)* | *Minimize-to-tray background transfers with live progress tooltip* |

---

## Key Features

- **Resumable Large-File Transfers:**
  - Streams uploads directly via `io.NewSectionReader` without creating a second local copy.
  - Downloads into durable `.part` files (`File.Sync` before SQLite offset commit) using `int64` offsets for >4 GiB and multi-hundred-GiB files.
  - Survives network drops, pauses, and OS reboots: SQLite WAL (`synchronous=FULL`) checkpoints at `%LOCALAPPDATA%\gdtm\gdtm.db` recover interrupted jobs to `Paused` on startup, with durable `replace_journals` crash recovery for interrupted file replacements.
- **Bounded Parallel Small-File Transfers (`v1.4.0`):**
  - Runs small files (`<= 4 MiB` by default, configurable `1–64 MiB`) concurrently up to `maxConcurrentFiles` (`1–16`, default `4`), while larger or unknown-size files drain active slots and execute exclusively in strict FIFO order.
  - Batch upload enqueue (`EnqueueUploadBatch`) validates non-root Drive destinations once per batch; batch download enqueue (`EnqueueDownloadBatch`) tracks every selected item under one scoped producer (`selected = admitted + skipped + rejected + unattempted`) with batch-scoped replacement approvals.
  - Configurable full-jitter retry/backoff, shared monotonic `CooldownGate` (`Retry-After`), and rolling 60-second `RequestBudget` (`227,500` units/min) protect against Google Drive API rate limits.
- **End-to-End Integrity, Protected Publication & Telemetry:**
  - Streaming SHA-256 / MD5 verification with a 4 MiB read buffer (bounded to 2 concurrent whole-file hash passes), contradictory checksum detection, and live hashing progress.
  - Windows NTFS handle-protected `.part` verification through exclusive rename, hard-link/reparse-point rejection, and identity-bound single-use replacement consent.
  - Dual progress bar (server-confirmed + live buffered local I/O), 1-second live ETA countdown, 120s chunk-commit average speed, and dynamic window title / tray tooltip.
  - qBitTorrent-style global **Speed** graph (`1 min`, `5 min`, `30 min`, `3 hours`).
  - Optional `@number-flow/react` rolling number animation (`Settings → Animate numbers`, default off).
- **Live Global Bandwidth Throttle:**
  - Independently cap upload and download speeds (`KiB/s` or `MiB/s`, `0` = unlimited) in `Settings`.
  - Applies immediately to active transfers without restarting, while keeping `Pause`/`Cancel` responsive and hashing unthrottled.
- **Built-in Google Drive Explorer:**
  - In-folder filename search with bold match highlighting, Unicode + natural numeric sorting, and `Modified` timestamps.
  - Explorer-style multi-select (`Ctrl+Click`, `Shift+Click`, `Ctrl+A`, drag marquee) and batch download.
  - **On-demand file preview** (`←` / `→` / `Esc` keyboard navigation, zero background traffic when browsing).
  - Right-click context menu (`New folder`, `Rename`, `Move to trash`, `Set as Upload Destination`, `Download`, `Preview`, `Open in Google Drive`).
  - Persists your chosen upload destination across restarts (with automatic fallback to `My Drive` if removed).
- **History, Lifetime Stats & Desktop Safety:**
  - Paginated `History`, `Transfers`, `Queue`, and `Google Drive` views with a shared `PaginationBar` (including direct page jump).
  - Dedicated `Queue` tab with live FIFO pipeline visualization, global `Pause all` / `Resume all`, single-transaction bulk `Cancel` / `Remove` / `Clear queue` (paused-only safety gate), safe `Queued`/`Paused` reordering, and queue completion notifications (taskbar flash, toast, optional chime).
  - `History` tab with keyword search, Direction/Status filters, Unicode sorting, copyable `Details` modal, and persistent **Lifetime Statistics**.
  - Windows system tray hide-on-close (`X` minimizes to tray; `Quit` in tray exits), single-instance guard, DPAPI-encrypted OAuth tokens, pre-download free space & FAT32 4 GiB checks, configurable batch download conflict policy (`Auto-rename` / `Skip` / `Replace`), and manual GitHub Release update check.

---

## Quick Start

1. Download `gdtm.exe` (and `SHA256SUMS.txt` to verify) from [GitHub Releases](https://github.com/KnightChaser/gdtm/releases).
2. Follow the step-by-step **Google Cloud OAuth Setup** in [docs/USER_GUIDE.md](docs/USER_GUIDE.md) to create your personal Desktop OAuth JSON (free, no billing required).
3. Launch `gdtm.exe`, open **Settings → Account & OAuth**, paste your JSON, click **Import OAuth JSON**, and click **Sign in with Google**.
4. Drag and drop files onto the **Transfers** tab (or click **↑ Upload files**), or browse **Google Drive** to download.

---

## Repository Layout

```text
/
  main.go                # Wails v2 desktop entrypoint & single-instance guard
  wails.json             # Wails build configuration
  internal/
    app/                 # Wails-bound App shell, JobView formatting, stats, update check
    auth/                # Desktop OAuth 2.0 (PKCE) & DPAPI token management
    checkpoint/          # Pure-Go SQLite repository, migrations & crash recovery
    drive/               # Google Drive REST API v3 client (transfers, metadata, thumbnails)
    e2e/                 # End-to-end integration tests
    integrity/           # Streaming SHA-256/MD5 hashing & secret redaction
    metrics/             # Speed estimator, preferences & unit/ETA formatters
    platform/            # Windows DPAPI, tray, disk space/FAT32 checks & safe paths
    transfer/            # FIFO Manager, state machine, Uploader, Downloader & BandwidthLimiter
  frontend/
    src/                 # React 18 + TypeScript + Vite UI (local Geist Mono font)
  scripts/               # Build, test, and packaging PowerShell scripts
  docs/                  # User guide, architecture, roadmap, security & release notes
```

---

## Build, Test & Packaging (Windows 11 x64)

### Prerequisites
- **Go:** 1.26+ (`go version`)
- **CGO / GCC (for `-race` tests):** MinGW-w64 / TDM-GCC (`gcc --version`)
- **Node.js & npm:** Node 22+ (`node -v`, `npm -v`)
- **Wails v2 CLI:** `go install github.com/wailsapp/wails/v2/cmd/wails@latest`
- **Microsoft Edge WebView2 Runtime:** Pre-installed on Windows 11

### Run Tests
```powershell
./scripts/test.ps1
```
Or individually (prepare `frontend/dist` before Go builds/tests):
```powershell
npm --prefix frontend run build
npm --prefix frontend test
go vet ./...
go test -race -count=1 ./...
```

### Build & Package
```powershell
./scripts/package.ps1
```
Runs `npm ci && npm run build`, compiles `build/bin/gdtm.exe` via `wails build -clean -platform windows/amd64 -ldflags "-s -w"`, and generates `build/bin/SHA256SUMS.txt`.

---

## Local Data & Uninstalling

`gdtm` runs as a standalone executable and stores all local state (SQLite checkpoint database `gdtm.db` / WAL files, preferences, and DPAPI-encrypted OAuth credentials) strictly under `%LOCALAPPDATA%\gdtm\`, plus temporary `.part` files in your chosen download directory for in-progress downloads. You can open or wipe this folder from **Settings → Local Data**, or delete `gdtm.exe` and `%LOCALAPPDATA%\gdtm\` to uninstall cleanly.

---

## Scope & Known Limitations

- `gdtm` targets personal **My Drive** only; Google Workspace **Shared Drives** (Team Drives) are not supported.
- Google-native documents (Docs, Sheets, Slides) and Google Drive shortcuts are not supported for direct binary transfer.
- Recursive folder upload/download is not supported (select individual or multiple files).

---

## Documentation

- [User Guide (with Step-by-Step Google OAuth Setup)](docs/USER_GUIDE.md)
- [OAuth Setup Quick Reference](docs/OAUTH_SETUP.md)
- [Architecture](docs/ARCHITECTURE.md)
- [Roadmap](docs/ROADMAP.md)
- [Security Model](docs/SECURITY.md)
- [Release Notes](docs/RELEASE_NOTES.md)
- [Third-Party Licenses](docs/THIRD_PARTY_LICENSES.md)
