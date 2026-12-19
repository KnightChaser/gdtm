# Release Notes — `gdtm v1.2.0`

**Date:** 2026-12-20  
**Target:** Windows 11 x64 (`windows/amd64`)

`gdtm v1.2.0` introduces live global bandwidth throttling, an upgraded Google Drive Explorer with on-demand previews and right-click context actions, optional rolling number animations, and zero-vulnerability frontend dev tooling.

## Highlights

- **Live Global Bandwidth Throttle:** Independently limit upload and download speeds (`KiB/s` or `MiB/s`, `0` = unlimited) in `Settings`. Changes apply immediately to active transfers without restarting, keep `Pause`/`Cancel` responsive, leave local hashing unthrottled, and display an active `Throttle` badge plus inline `(... max)` speed indicators.
- **On-Demand Google Drive Preview & Explorer Enhancements:**
  - **On-Demand Preview:** Click the eye icon on supported files (images, videos, PDFs, Docs) to fetch a single `=s1024` thumbnail via the authenticated backend (zero background API calls while browsing), with `←` / `→` / `Esc` keyboard navigation.
  - **In-Folder Search & Sort:** Real-time filename search with bold substring highlighting, Unicode + natural numeric sorting (`Name`, `Size`, `Modified`), and a `Modified` timestamp column.
  - **Right-Click Context Menu & Folder Management:** `+ New Folder` modal and Google Drive-style right-click menu (`New folder`, `Rename`, `Move to trash`, `Set as Upload Destination`, `Download`, `Preview`, `Open in Google Drive`), compact icon buttons, full-row click navigation/selection, and persistent upload destination across restarts (with automatic `My Drive` fallback).
- **Optional Number Rolling Animation (`default: off`):** Enable `Animate numbers (rolling counter)` in `Settings` to animate numeric readouts across `Transfers`, `History`, and `Speed` via `@number-flow/react`.
- **Codebase, Security & Documentation Hygiene:** Resolved all `npm audit` findings (`0 vulnerabilities` with Vite 8 / Vitest 5), unified Go/frontend metric formatters, fixed subfolder destination path & account toast bugs, and completed `README.md` plus a beginner-friendly Google Cloud OAuth walkthrough in `docs/USER_GUIDE.md`.

## Reproducible Build

```powershell
./scripts/package.ps1
```

Produces `build/bin/gdtm.exe` and `build/bin/SHA256SUMS.txt`.