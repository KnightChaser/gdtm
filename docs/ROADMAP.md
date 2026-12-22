# gdtm Roadmap (`v1.1.0` – `v1.4.0`)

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

## `v1.2.0` — Bandwidth Control, Previews, Drive Explorer & Polish (Released)

All `v1.2.0` items (1–4, 6–7) are complete:
1. **Upload / Download Speed Throttle** (live global `BandwidthLimiter`, `Throttle` badge, `(max)` indicator).
2. **On-Demand Google Drive File Preview** (`FetchThumbnail`, `←`/`→`/`Esc` modal navigation, in-folder search with bold match highlight).
3. **Optional Number Rolling Animation** (`AnimateNumbers`, `default: off`, `@number-flow/react` across Transfers, History, and Speed).
4. **Google Drive Explorer Enhancements** (Unicode/natural sorting, `Modified` column, `+ New Folder`, right-click context menu for Rename / Move to trash / Set as Upload Destination, persistent upload destination with root fallback).
5. **`devDependencies` Security Hygiene** (`npm audit` 0 vulnerabilities, `go mod tidy`).
6. **Documentation Completion** (`README.md`, beginner-friendly `docs/USER_GUIDE.md`, `docs/ARCHITECTURE.md`, `docs/ROADMAP.md`).

---

## `v1.3.0` — Queue & Batch Transfer Management (Released)

1. **Task Queue Summary & Pipeline Visualization:**
   - Live queue summary bar showing total queued/active file count, upload/download breakdown, and remaining bytes.
   - Lightweight CSS queue pipeline strip visualizing active and upcoming jobs.
2. **Bulk Queue Controls:**
   - Multi-select checkboxes in `Transfers` with `Cancel selected`, `Remove selected`, `Cancel all`, and `Clear queue` (with confirmation modal and safe active-last cancellation order).
3. **Queue Reordering & Batch Download Conflict Policy:**
   - `Move Up` / `Move Down` controls for `Queued` jobs.
   - Configurable conflict policy for batch downloads (`Auto-rename` / `Skip` / `Replace`).

---

## `v1.4.0` — Bounded Parallel Small-File Transfers & Concurrency Hardening (Ready for Release)

1. **Preferences & Compatibility:** `maxConcurrentFiles` (1–16, default 4), `parallelFileMaxMiB` (1–64, default 4), `maxRequestRetries` (0–8, default 3), `retryBaseSeconds` (1–10, default 1), `retryCapSeconds` (1–300, default 60), with automatic additive SQLite migrations (v2 → v6) from `v1.3.0`.
2. **Retry Policy, Shared Cooldown & Request Budget:** Configurable full-jitter backoff, `Retry-After` (seconds + HTTP-date), shared monotonic `CooldownGate`, rolling 60s `RequestBudget` (`227,500` units/min) across all Drive endpoints, and separate PUT retry vs. stalled counters.
3. **Generation-Scoped Execution Registry & Path Reservations:** `active map[JobID]*execution` with generation checks, O(1) reverse-indexed `pathRegistry` (`0 allocs/op` on release), `PauseAll` admission barrier, atomic OAuth acceptance, and unified single-flight 401/expiry token refresh.
4. **Bounded Parallel Dispatch & Hash Permits:** FIFO head-only admission for small files (`<= threshold`), exclusive execution for larger/unknown files, and max 2 concurrent whole-file hash passes.
5. **Batch Enqueue, Scoped Producers & Multi-Active UI:** `EnqueueUploadBatch` (single non-root `ValidateFolder` per batch), `EnqueueDownloadBatch` (single scoped producer, exact `selected = admitted + skipped + rejected + unattempted` accounting, batch-scoped replacement approvals via `PrepareDownloadBatchReplace`), and multi-active `QueueOverview` telemetry.
6. **Crash-Safe Replacement & Lifecycle Hardening (RC-01–06, ISSUE-01–06):** Windows NTFS `ProtectedPart` handle-locked verification through exclusive rename, durable `replace_journals` crash recovery with positive `Completed` & metadata proof, transactional removal guards against unresolved journals, deduplicated `RecoveryStatus`, cancellable per-instance `opCtx` on shutdown/reset, synchronized `HealthCheck`/`AppInfo`, and mandatory `-race` build verification gate.
