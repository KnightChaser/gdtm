# Release Notes — `gdtm v0.1.0`

**Date:** 2026-12-17  
**Target:** Windows 11 x64 (`windows/amd64`)

## Highlights (T01–T10)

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
