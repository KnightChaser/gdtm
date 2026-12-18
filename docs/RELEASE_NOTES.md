# Release Notes — `gdtm v0.9.0-rc1`

**Date:** 2026-12-18  
**Target:** Windows 11 x64 (`windows/amd64`)

## What's New in `v0.9.0-rc1`

- **Pre-Download Disk Space & FAT32 Checks:** Verifies available volume free space (`GetDiskFreeSpaceEx`) and rejects `>= 4 GiB` downloads on `FAT`/`FAT32` volumes (`GetVolumeInformation`) before creating a download job.
- **Upload Session Expiry Warning:** Surfaces a UI warning banner when a paused/waiting upload session approaches or exceeds Google Drive's ~7-day inactivity limit.
- **UI/UX & Telemetry Enhancements:** Local Geist Mono font bundle, chunk progress bar & unit options (`B/s`, `KiB/s`, `MiB/s`, `GiB/s`), History pagination (20 items/page) with bulk selection & Details modal, and custom `gdtm` application icon.
- **Integrity & Reliability:** Contradictory checksum detection (`R11`), streaming hashing/verification progress (`R12`), and unused T01 stub cleanup.

## Highlights (Core)

- **Resumable Large-File Transfers:** Streams uploads via `io.NewSectionReader` (no second local copy) and downloads into durable `.part` files (`File.Sync` before SQLite offset commit) with `int64` offsets supporting >4 GiB and multi-TiB files.
- **Crash & Reboot Recovery:** SQLite WAL + `synchronous=FULL` checkpoints at `%LOCALAPPDATA%\gdtm\gdtm.db` recover interrupted jobs to `Paused` on startup; uploads probe the server (`Content-Range: bytes */T`) and downloads truncate uncommitted `.part` tails.
- **Security:** Desktop OAuth 2.0 PKCE S256 via system browser, Windows DPAPI current-user encryption for tokens and session URIs, account binding (`permissionId`), and secret redaction.
- **Verification & Telemetry:** Streaming SHA-256/MD5 verification, 10s rolling speed estimator, ~4 Hz coalesced snapshots, configurable IEC/SI units, precision, and chunk size (`4–256 MiB`).
- **Desktop UI:** Wails v2 + React/TypeScript UI with `Transfers`, `Google Drive`, `History`, and `Settings` tabs.

## Reproducible Build

```powershell
./scripts/package.ps1
```
Produces `build/bin/gdtm.exe` and `build/bin/SHA256SUMS.txt`.

## Known Limitations (MVP)

- Single active transfer job at a time; no parallel range requests within a single file.
- Google-native documents (Docs/Sheets/Slides) and shortcuts are disabled for direct transfer.
- Optional NSIS installer (`./scripts/package.ps1 -Installer`) requires `makensis` on `PATH`.
