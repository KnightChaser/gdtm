# Release Notes — `gdtm v1.4.0`

**Date:** 2026-12-23  
**Target:** Windows 11 x64 (`windows/amd64`)

`gdtm v1.4.0` introduces bounded parallel transfers for small files while preserving strict FIFO exclusive execution for large files, along with comprehensive concurrency, crash-recovery, and Windows NTFS publication hardening verified under Go's race detector (`-race`).

## Highlights

- **Bounded Parallel Small-File Transfers:** Files at or below `parallelFileMaxMiB` (`1–64 MiB`, default `4 MiB`) run concurrently up to `maxConcurrentFiles` (`1–16`, default `4`), achieving **~2.7×–3.1×** throughput speedup on small-file batches over 50 ms RTT links while large files drain active slots and run exclusively without being bypassed.
- **Centralized Drive Admission, Cooldown & Retry Controls:** Configurable full-jitter backoff (`maxRequestRetries`, `retryBaseSeconds`, `retryCapSeconds`), shared monotonic `CooldownGate` honoring `Retry-After`, and a rolling 60-second `RequestBudget` (`227,500` units/min) wired across all Drive endpoints.
- **Batch Upload & Download Enqueue Hardening:** `EnqueueUploadBatch` validates non-root Drive destinations once per batch; `EnqueueDownloadBatch` tracks every selected file under one scoped producer with exact `selected = admitted + skipped + rejected + unattempted` accounting and isolated batch-scoped replacement approvals (`PrepareDownloadBatchReplace`) that survive 1,400+ conflicting files without eviction.
- **Windows NTFS Protected Publication & Crash-Safe Replacement:** `OpenProtectedPart` holds an exclusive-write/rename-blocking handle from final SHA-256 verification through handle-based exclusive rename, and `DeleteVerifiedBackup` verifies identity, size (0-byte valid), and last-write timestamp on a single protected Windows handle across normal completion, startup reconciliation, and deferred cleanup. Durable SQLite `replace_journals` (schema v6) recover every intermediate replacement crash state idempotently, require positive durable `Completed` proof before disposing backups, block unsafe job removal/cancellation while journals are unresolved, and expose a deduplicated `RecoveryStatus`.
- **Lifecycle, Auth & Shutdown Hardening:** Atomic OAuth acceptance with independent `(instanceGen, accountGen, tokenGen)` binding, unified single-flight 401/expiry token refresh joined on teardown, serialized `ClearLocalData` with admission freeze and `unavailable` recovery state, per-instance cancellable `opCtx` to cancel blocked preflight cooldowns promptly on shutdown/reset, and synchronized `HealthCheck` / `AppInfo` readiness reads.

## Upgrade & Downgrade Notes (`v1.3.0` → `v1.4.0`)

- **Upgrading from `v1.3.0`:** Automatic and backward-compatible. Existing preferences inherit `v1.4.0` concurrency/retry defaults (`4` slots, `4 MiB` threshold), and SQLite migrates additively from schema v2 to v6 (`cleanup_intents`, `replace_journals`) while preserving paused upload/download offsets, checksums, account isolation, history, and lifetime statistics.
- **Downgrading to `v1.3.0`:** Complete or resolve all active transfers, pending cleanup intents, and replacement recovery journals before downgrading, as `v1.3.0` does not recognize or reconcile `cleanup_intents` or `replace_journals`.

## Reproducible Build

```powershell
./scripts/package.ps1
```

Produces `build/bin/gdtm.exe` and `build/bin/SHA256SUMS.txt`.

---

# Release Notes — `gdtm v1.3.0`

**Date:** 2026-12-20  
**Target:** Windows 11 x64 (`windows/amd64`)

`gdtm v1.3.0` adds a dedicated `Queue` tab with live FIFO pipeline visualization, global and bulk queue management with paused-only safety gates, safe queue reordering, configurable batch download conflict policies, queue completion notifications, and comprehensive Google Drive Explorer reliability fixes.

## Highlights

- **Dedicated `Queue` Tab & FIFO Pipeline Visualization:** Live summary cards (`Queue Items`, `Runnable Remaining`, `Queue Progress`), a FIFO `Dequeue ← Front/Head ... Back/Tail ← Enqueue` pipeline strip, and `Runnable` / `On Hold` / `All` order filters.
- **Global & Bulk Queue Controls:** `Pause all` / `Resume all` actions and single-transaction bulk `Cancel` / `Remove` / `Clear queue` with confirmation modals and a paused-only safety gate.
- **Unified `PaginationBar` with Direct Page Jump:** Shared pagination (`First`, `Prev`, `Page [input] / N [Go]`, `Next`, `Last`) across `Transfers` (20/page), `Queue` (20/page), `History` (20/page), and `Google Drive` (50/page).
- **Safe Queue Reordering:** Reorder `Queued` and `Paused` transfers (`↑` / `↓`) backed by SQLite `queue_order` while strictly protecting active/in-flight transfers.
- **Configurable Batch Download Conflict Policy:** Choose `Auto-rename (default)`, `Skip existing files`, or `Replace existing files` in `Settings` for multi-file Drive downloads.
- **Queue Completion Notifications:** Flash the Windows taskbar (`FlashWindowEx`), update the tray tooltip, show an in-app completion toast, and optionally play the Windows system notification chime (`MessageBeep`), configurable in `Settings`.
- **Google Drive Explorer Reliability:** Full multi-page folder loading (`pageSize=1000` + `nextPageToken`), folder and ancestor-chain Trash validation to prevent ghost uploads, stale-response and rapid-click duplicate-breadcrumb guards, partial-failure refresh in multi-trash, Drive `capabilities` enforcement (`canAddChildren`, `canRename`, `canTrash`), and a bounded 40-item LRU thumbnail cache cleared on account switch.

## Reproducible Build

```powershell
./scripts/package.ps1
```

Produces `build/bin/gdtm.exe` and `build/bin/SHA256SUMS.txt`.
