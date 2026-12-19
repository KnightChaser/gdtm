# Release Notes — `gdtm v1.0.0`

**Date:** 2026-12-19  
**Target:** Windows 11 x64 (`windows/amd64`)

`gdtm v1.0.0` is the first stable release of **Google Drive Transfer Manager**, verified with a multi-reboot, multi-hour **273 GiB** real-world Google Drive upload and full SHA-256 verification.

## Highlights

- **Resumable Large-File Transfers:** Streams uploads via `io.NewSectionReader` (no second local copy) and downloads into durable `.part` files (`File.Sync` before SQLite offset commit) with `int64` offsets supporting >4 GiB and multi-hundred-GiB files.
- **Crash, Reboot & Network Recovery:** SQLite WAL + `synchronous=FULL` checkpoints at `%LOCALAPPDATA%\gdtm\gdtm.db` recover interrupted jobs to `Paused` on startup; uploads probe the server (`Content-Range: bytes */T`) and downloads truncate uncommitted `.part` tails. Includes `R10` retry/resume after auth/permission/quota resolution.
- **Integrity & Telemetry:** Streaming SHA-256/MD5 verification with a 4 MiB read buffer, contradictory checksum detection (`R11`), hashing progress (`R12`), 120s chunk-commit ETA estimation, live buffered + confirmed dual progress bar, dynamic window title & tray tooltip, and a qBitTorrent-style global `Speed` graph (`1m` / `5m` / `30m` / `3h`).
- **Desktop Integration & Safety:** Windows system tray hide-on-close, single-instance mutex guard, drag-and-drop file upload in `Transfers`, pre-download free disk space & FAT32 4 GiB checks, ~7-day upload session expiry warning, and Settings `Local Data` (`Open data folder` / confirmed `Clear local data`).
- **Standalone UI:** Wails v2 + React/TypeScript UI with locally bundled Geist Mono font, `Transfers`, `Google Drive`, `History` (paginated with bulk delete & single-column copyable Details modal), `Speed`, and `Settings` tabs.

## Reproducible Build

```powershell
./scripts/package.ps1
```

Produces `build/bin/gdtm.exe` and `build/bin/SHA256SUMS.txt`.
