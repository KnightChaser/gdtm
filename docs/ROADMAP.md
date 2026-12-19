# gdtm Roadmap (`v1.1.0` & `v1.2.0`)

This document outlines the planned feature scope, technical design, and implementation order following the `v1.0.0` release.

---

## `v1.1.0` — Usability, History Management & Telemetry Polish

### 1. About & GitHub Release Update Check
- **Goal:** Display application metadata and check whether a newer release is available on GitHub without automatic downloading or installation.
- **Backend (`internal/app`):**
  - Add `CheckForUpdates() (UpdateCheckResult, error)` querying `https://api.github.com/repos/KnightChaser/gdtm/releases/latest` with a 10s timeout.
  - Compare `tag_name` against `AppInfo().Version` using semver parsing.
  - Return `{ currentVersion, latestVersion, hasUpdate, releaseUrl, checkedAt }`.
- **Frontend (`SettingsPanel.tsx`):**
  - Add an **About** card showing current version (`v1.0.0`), repository link, and a `Check for updates` button.
  - Show inline status (`Up to date` or `Update available: vX.Y.Z` with an `Open Release Page` link).
- **Tests:** Unit tests with mocked HTTP responses for up-to-date, newer version, prerelease/tag normalization, and network error handling.

### 2. History Search, Conditional Filters, Sorting & Timestamp Column
- **Goal:** Make large transfer histories easy to search, filter, and sort.
- **UI Changes (`App.tsx`, `App.css`):**
  - Add a **Date** column (`updatedAtText`) to the `History` table so transaction times are visible at a glance.
  - Add a filter/search toolbar above the `History` table:
    - Keyword search (`originalName` / `localPath`)
    - Direction filter (`All`, `Upload`, `Download`)
    - Status filter (`All`, `Completed`, `Cancelled`)
    - Sort selector (`Newest`, `Oldest`, `Largest`, `Smallest`, `Name A–Z`)
  - Scope pagination (20 items/page) and `Select all` / bulk `Remove selected` to the currently filtered list.
- **Backend (`internal/app/view.go`):**
  - Expose `UpdatedAtUnix int64` (and numeric `TotalBytesValue int64` if needed) on `JobView` for exact sorting.

### 3. Cumulative Lifetime Statistics
- **Goal:** Track lifetime transfer totals independently of `History` row deletions.
- **Backend (`internal/checkpoint`, `internal/app`):**
  - Persist lifetime counters (`total_uploaded_bytes`, `total_downloaded_bytes`, `total_uploaded_files`, `total_downloaded_files`) in SQLite (or preferences/stats table).
  - Increment atomically when a job transitions to `StateCompleted`.
  - Removing individual rows from `History` does **not** subtract from lifetime stats; `Clear local data` resets them.
  - Expose `GetLifetimeStats() LifetimeStats`.
- **Frontend:** Display a compact lifetime summary strip at the top of `History` (or `Speed`).

### 4. Transfer Telemetry Polish & Google Drive Multi-Select
- **4a. 1-Second Live ETA Countdown:**
  - Expose numeric `etaSeconds` on `JobView` and tick down every 1 second in the UI between confirmed chunk updates, resyncing whenever a new snapshot arrives.
- **4b. Visible Progress Bar Shimmer:**
  - Move the subtle animated shimmer onto `.progress-fill-confirmed.is-active` so it remains clearly visible even on 200+ GiB files where a single chunk is <0.05% of the bar.
- **4c. Size Unit Selector & Consistent Digit Grouping:**
  - Add `SizeUnit` (`auto`, `b`, `kib`, `mib`, `gib`, `kb`, `mb`, `gb`) to `metrics.Preferences` and `SettingsPanel.tsx`.
  - Ensure `LocaleGrouping` (`1000` vs `1,000`) is applied consistently across all size, fraction, and speed formatters.
- **4d. Google Drive Explorer-Style Multi-Select & Batch Download:**
  - Support `Ctrl+Click` (toggle item), `Shift+Click` (range select), `Ctrl+A` (select all in current folder), and optional mouse drag-box (marquee) selection in `DriveBrowser.tsx`.
  - Add `Download selected (N)` button: prompts once for the destination folder and enqueues selected non-folder/supported files.

### Suggested `v1.1.0` Implementation Order
1. About & GitHub Update Check
2. History Timestamp Column, Search, Filters & Sort
3. Cumulative Lifetime Statistics
4. Telemetry Polish (`4a`–`4c`) + Google Drive Multi-Select (`4d`)

---

## `v1.2.0` — Bandwidth Control, Previews & Visual Polish

### 1. Upload / Download Speed Throttle
- Add `UploadLimitBPS` and `DownloadLimitBPS` (`0` = unlimited) to `metrics.Preferences` and `SettingsPanel.tsx`.
- Implement a context-aware token bucket `io.Reader` / `io.Writer` wrapper so `Pause`/`Cancel` remain responsive and `LocalBPS`/`UsefulBPS` reflect throttled rates accurately.

### 2. On-Demand Google Drive File Preview
- Include `thumbnailLink` in `files.list` metadata fields (zero extra API calls during browsing).
- Add a `Preview` button on image rows; only when clicked, fetch the single thumbnail via the authenticated backend client and display it in a modal.

### 3. Optional Number Rolling Animation (`default: off`)
- Add `AnimateNumbers bool` (`default: false`) to `metrics.Preferences`.
- When enabled, render numeric counters (ETA, speed, size, percentage) with `@number-flow/react` using a short (~200ms) transition tuned for 4 Hz telemetry updates.
