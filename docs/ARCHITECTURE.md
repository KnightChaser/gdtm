# Architecture (`gdtm`)

`gdtm` is a Windows desktop application (Go + Wails v2 + React/TypeScript) for resumable large-file transfers between a local Windows filesystem and Google Drive.

## Package Structure

- `main.go`: Thin Wails v2 entrypoint embedding `frontend/dist`, enforcing the single-instance mutex, and wiring the Windows system tray.
- `internal/app`: Wails-bound application facade (`App`), `workerStore` adapter, `pathRegistry`, `replace_recovery.go` (`reconcileReplaceJournals`, `RecoveryStatus`), `JobView`/`HashView` formatting, lifetime statistics (`stats.go`), GitHub release update check (`update.go`), and monotonic `revision` assignment.
- `internal/transfer`: Generation-scoped bounded-parallel FIFO `Manager`, state machine (`state.go`), `Uploader` (`uploader.go`, `upload_session.go`), `Downloader` (`downloader.go`), `ReplaceJournal` (`replace_journal.go`), `CooldownGate` & `RequestBudget` (`throttle_gate.go`), `BandwidthLimiter` (`throttle.go`), `verification.go`, `retry.go`, and transient `activity.go` / `snapshot.go`.
- `internal/drive`: Google Drive REST API v3 client (metadata, resumable upload, byte-range download, on-demand `FetchThumbnail`, `RenameFile`, `TrashFile`, centralized `BeforeRequest` / `OnRateLimit` admission hooks, idle-I/O timeouts, cross-host redirect refusal).
- `internal/checkpoint`: Pure-Go SQLite (`modernc.org/sqlite`) persistence with WAL, `synchronous=FULL`, additive schema migrations (v1–v6: `jobs`, `preferences`, `secrets`, `cleanup_intents`, `replace_journals`), transactional removal guards, and crash recovery.
- `internal/auth`: Desktop OAuth 2.0 PKCE S256 (`127.0.0.1` loopback), unified single-flight token refresh (`coordinateRefresh` with `Service.Close()` teardown join), generation-scoped credentials (`accountGen`, `tokenGen`), and account binding (`permissionId`).
- `internal/integrity`: Single-pass streaming SHA-256/MD5 hashing (4 MiB read buffer), verification, and secret redaction.
- `internal/metrics`: Rolling-window `SpeedEstimator`, `Preferences` (including concurrency/retry settings, bandwidth limits, `SizeUnit`, `AnimateNumbers`, and persistent upload destination), and numeric formatting.
- `internal/platform`: Windows DPAPI (`CryptProtectData`), system tray (`tray_windows.go`), disk space & FAT32 checks (`disk_windows.go`), single-instance mutex, safe filenames, NTFS file identity (`StablePathIdentity`, `CaptureTargetIdentity`, `DeleteOwnedFile`), `ProtectedPart` handle-locked verification & exclusive rename, and crash-safe backup displacement/restore.
- `frontend/src`: React 18 UI (`App.tsx`, `AppModals.tsx`, `DriveBrowser.tsx`, `SettingsPanel.tsx`, `SpeedGraph.tsx`, `AnimatedMetricText.tsx`, `format.ts`, `historyFilter.ts`, `useTransferJobs.ts`, `JobActions.tsx`, `api.ts`).

## 7-Stage Event & Telemetry Path

Progress and state updates flow through seven stages so that UI state never outpaces durable SQLite checkpoints and slow UI callbacks cannot deadlock the worker:

```mermaid
sequenceDiagram
    participant Engine as Uploader / Downloader
    participant WS as workerStore
    participant DB as SQLite (WAL)
    participant Mgr as transfer.Manager
    participant Drain as drainEvents FIFO
    participant App as App.readTransferEvent
    participant UI as React useTransferJobs

    Engine->>WS: UpdateConfirmedOffset / UpdateJobState
    WS->>DB: Commit transaction (synchronous=FULL)
    DB-->>WS: Commit OK
    WS->>Mgr: onProgress / Transition
    Mgr->>Mgr: Coalesce (250ms timer) & append to events FIFO
    Mgr->>Drain: Unlock mu, drainEvents()
    Drain->>App: publishTransfer(snap)
    App->>DB: GetJob under viewMu (discard if snap.State != j.State)
    App->>UI: EventsEmit("transfer:snapshot", JobView + revision)
    UI->>UI: mergeJob (drop stale revision / forgotten IDs)
```

## Lock Ordering & Key Invariants

1. **Never wait for a worker while holding `Manager.mu`:** `Manager.interrupt` and `Shutdown` signal cancellation, release `Manager.mu`, and then wait on `r.done`.
2. **Independent snapshot delivery:** `drainEvents` runs on a dedicated goroutine outside `Manager.mu`, so a UI/bridge callback can safely call `Pause`, `Cancel`, or `Remove` without deadlocking.
3. **Commit before publish:** `workerStore.UpdateConfirmedOffset` and `Manager.Transition` persist to SQLite first; if persistence fails, `checkpointErr` blocks subsequent `Completed` transitions (`ErrRecoveryRequired`).
4. **Serialized view reads (`App.viewMu`):** `ListJobs` and `readTransferEvent` share `App.viewMu` and a monotonically increasing `revision`, preventing stale `ListJobs` responses or delayed snapshots from overwriting newer probe/cancel states.
5. **Cancel serialization (`App.cancelMu`):** `CancelJob` and `RemoveJob` serialize remote session `DELETE` cleanup under `cancelMu` so a slow abort cannot race with checkpoint deletion.
6. **Control & lifecycle lock ordering:** Cross-service control transitions follow `App.controlMu -> App.mu -> authSvc.mu` and `App.controlMu -> Manager.mu`. Never hold `controlMu` or `App.mu` across `a.transfers.Wait()`, browser OAuth, or network I/O.
7. **Instance lifetime & cancellable preflight (`opCtx`/`instanceGen`):** Each live `App` instance carries a monotonic `instanceGen` and cancellable `opCtx`/`opCancel` acquired atomically via `beginTransferContext()`. `Shutdown` and `ClearLocalData` close admission, cancel pending preflight/cooldown/budget/HTTP calls immediately, and drain outside locks; refused resets restore a fresh live `opCtx`, while teardown joins `Manager.Shutdown()` and `auth.Service.Close()` before closing SQLite.

## Durable State vs. Transient Telemetry

| Kind | Storage | Examples |
|---|---|---|
| **Durable** | SQLite (`gdtm.db`, schema v6) | `State`, `ConfirmedOffset`, `RemoteFileID`, DPAPI-encrypted `EncryptedSessionURI`, `SourceChecksum`, `VerificationLevel`/`Result`, `ErrorCategory`, `cleanup_intents`, `replace_journals` |
| **Transient** | In-memory only | `Activity.InFlightBytes`, `LocalBPS`, `UsefulBPS`, `HashProgress` (`fingerprint`, `revalidate`, `verify_upload`, `verify_download`), `pendingReplaceApprovals`, `batchReplaceApprovals` |

Transient local I/O and hashing progress never mutate `ConfirmedOffset` and are never presented as resumable checkpoints.

## Bounded Parallel Transfers & Crash-Safe Publication (`v1.4.0`)

- **Generation-Scoped Registry:** `transfer.Manager` tracks active executions in `active map[JobID]*execution` with monotonic generation IDs so stale callbacks from paused/superseded runs cannot mutate newer runs.
- **FIFO Head-Only Admission:** Small files (`TotalBytes <= parallelFileMaxMiB`) run concurrently up to `maxConcurrentFiles` (default `4`), while larger or unknown-size files drain active slots and run exclusively without being bypassed.
- **Hash & API Gates:** Whole-file hashing is bounded to 2 concurrent passes via cancellable permits; rate-limit responses coordinate through a shared `CooldownGate` and a rolling 60-second `RequestBudget` (`227,500` units/min) wired into all Drive endpoints.
- **Path Reservations & Scoped Batch Entry:** `pathRegistry` maintains O(1) reverse-indexed reservations (`0 allocs/op` on release) for download targets, `.part` files, and upload sources across queued/active/paused jobs. `EnqueueUploadBatch` validates non-root Drive destinations once per batch; `EnqueueDownloadBatch` holds one `BeginBatchProducer()` across all selections, returns exact per-item accounting (`Selected == Admitted + Skipped + Rejected + Unattempted`), and uses `PrepareDownloadBatchReplace` batch-scoped single-use approvals isolated from single-file prompts.
- **Protected Publication & Replace Crash Recovery:** On Windows NTFS, `OpenProtectedPart` holds an exclusive-write/rename-blocking handle from final SHA-256 verification through handle-based `SetFileInformationByHandle` rename. Conditional replacements persist a durable `replace_journals` row before displacing the original file, require positive durable `Completed` proof and verified original metadata before disposing the backup, block job removal/cancellation while a journal is unresolved, and expose a deduplicated `RecoveryStatus` via `GetRecoveryStatus()`.
