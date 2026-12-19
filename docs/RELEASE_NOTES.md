# Release Notes — `gdtm v1.1.0`

**Date:** 2026-12-19  
**Target:** Windows 11 x64 (`windows/amd64`)

`gdtm v1.1.0` builds on the `v1.0.0` foundation with release update checking, richer History search/filtering/sorting, cumulative lifetime statistics, pre-download filename conflict handling, and UI/UX telemetry improvements.

## Highlights

- **About & GitHub Release Update Check:** Added an `About` card in `Settings` displaying the current version (`v1.1.0`), a manual `Check for updates` action against GitHub `releases/latest` (semver comparison, no auto-install), and safe external link opening to GitHub Releases.
- **History Date Column, Search, Filters & Unicode Sort:** Added a `Date` (`MM-DD HH:MM`) column to `History`, keyword search (matching filename, local path, checksums, and sanitized error), Direction/Status filters, and full Unicode + natural numeric sorting (`Intl.Collator`).
- **Cumulative Lifetime Statistics:** Persisted lifetime totals (uploaded bytes, downloaded bytes, completed file count) in `History`; automatically seeded from existing completed jobs, preserved across `RemoveJob`, and reset on `Clear local data`.
- **Pre-Download Filename Conflict Resolution:** Detects existing target files before starting single-file downloads and prompts with `Rename & Download`, `Replace Existing`, or `Cancel` (batch downloads auto-rename).
- **Telemetry, Display & Explorer-Style Drive Multi-Select:**
  - 1-second live ETA countdown between confirmed chunk updates.
  - Visible progress shimmer on the confirmed bar for large files.
  - Configurable `Size unit` (`auto` / `B` / `KiB` / `MiB` / `GiB` / `KB` / `MB` / `GB`) with consistent `LocaleGrouping` (`1,000` vs `1000`).
  - Explorer-style multi-select (`Ctrl+Click`, `Shift+Click`, `Ctrl+A`, drag marquee) with `Download selected (N)` in the `Google Drive` tab.

## Reproducible Build

```powershell
./scripts/package.ps1
```

Produces `build/bin/gdtm.exe` and `build/bin/SHA256SUMS.txt`.