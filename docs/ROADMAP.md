# gdtm Roadmap (`v1.1.0` & `v1.2.0`)

This document outlines the planned feature scope, technical design, and implementation order following the `v1.0.0` release.

---

## `v1.1.0` — Usability, History Management & Telemetry Polish (Released)

All `v1.1.0` workstreams (plus pre-download filename conflict resolution) are complete and released at `v1.1.0`.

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

## `v1.2.0` — Bandwidth Control, Previews, Drive Explorer & Polish

### 1. Upload / Download Speed Throttle
- Add `UploadLimitBPS` and `DownloadLimitBPS` (`0` = unlimited) to `metrics.Preferences` and `SettingsPanel.tsx`.
- Implement a context-aware dynamic token-bucket `io.Reader` / `io.Writer` wrapper applied **only to network I/O** (never hashing), so `Pause`/`Cancel` remain immediately responsive.
- Support live limit updates from `Settings` without restarting active transfers, and ensure `LocalBPS`, `UsefulBPS`, `ETA`, and the global `Speed` graph reflect throttled rates accurately (with an optional active-limit badge).

### 2. On-Demand Google Drive File Preview
- Include `thumbnailLink` in `files.list` metadata fields (zero extra API calls during browsing).
- Add an authenticated `GetDriveThumbnail(fileID)` Wails binding with size cap and MIME allowlist validation.
- Add a `Preview` button on previewable rows in `Google Drive`; clicking opens a modal with the image, file metadata, `Download` / `Open in Drive` actions, and in-session caching.

### 3. Optional Number Rolling Animation (`default: off`)
- Add `AnimateNumbers bool` (`default: false`) to `metrics.Preferences` and `SettingsPanel.tsx`.
- Render numeric counters (ETA, speed, size, progress percent) with `@number-flow/react` using a ~180–200ms transition tuned for 4 Hz updates and `prefers-reduced-motion` support, with zero overhead when disabled.

### 4. Google Drive Explorer Enhancements
- Add in-folder search/filter input and sort selector (Name with Unicode/natural order, Size, Modified time) in `DriveBrowser.tsx`.
- Add a `New Folder` creation button (`CreateDriveFolder` backend API + UI modal).

### 5. Batch Download Conflict Policy & Queue Reordering
- Add configurable conflict policy for batch downloads (`Auto-rename` / `Skip` / `Replace`).
- Add queue reordering controls (`Move Up` / `Move Down`) for `Queued` jobs in `Transfers`.

### 6. `devDependencies` Security Hygiene
- Upgrade `vite` / `vitest` dev dependencies to resolve the 5 `npm audit` findings and sync `frontend/package-lock.json`, keeping all frontend tests and production builds green.

### 7. Documentation Completion (`README.md`, `docs/USER_GUIDE.md`, `docs/ARCHITECTURE.md`)
- Bring `README.md` to release-grade completeness (features, overview, quickstart, build/test instructions, documentation links).
- Sync `docs/USER_GUIDE.md` and `docs/ARCHITECTURE.md` with all `v1.1.0` and `v1.2.0` features.

### Suggested `v1.2.0` Implementation Order
1. Upload / Download Speed Throttle
2. On-Demand Google Drive File Preview
3. Optional Number Rolling Animation (`default: off`)
4. Google Drive Explorer Enhancements
5. Batch Download Conflict Policy & Queue Reordering
6. `devDependencies` Security Hygiene
7. Documentation Completion (`README.md`, `docs/USER_GUIDE.md`, `docs/ARCHITECTURE.md`)
