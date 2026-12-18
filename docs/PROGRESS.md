# gdtm — Project Progress

**Project:** `gdtm` (Google Drive Transfer Manager)  
**Target:** Windows 11 x64 (`Go + Wails v2 + React/TypeScript/Vite`)  
**Authoritative Spec:** [SPECIFICATION.md](../SPECIFICATION.md)

## Task Status

| ID | Task | Status | Notes |
|---|---|---|---|
| T01 | Bootstrap architecture and build | Done | Go/Wails v2.9.2, React/TS/Vite, `internal/` stubs, CI, `README.md` |
| T02 | Persistence, state model and secret store | Done | `internal/platform` (DPAPI, mutex), `internal/transfer` (Job, state machine), `internal/checkpoint` (SQLite) |
| T03 | OAuth and Drive metadata/directory adapter | Done | `internal/auth` (PKCE, refresh, account binding), `internal/drive` (v3 metadata, pagination, folder/IDs) |
| T04 | Resumable upload engine | Done | `internal/drive/upload.go` (308/Range/probe), `internal/transfer/uploader.go` (bounded reads, reconciliation) |
| T05 | Resumable download engine | Done | `internal/platform/safepath.go`, `internal/drive/download.go` (206/416), `internal/transfer/downloader.go` |
| T06 | Retry, integrity and crash reconciliation | Done | `internal/integrity` (SHA-256/MD5/redact), `internal/transfer/retry.go`, checksum & rename reconciliation |
| T07 | Transfer queue, control and metrics | Done | `internal/metrics` (300 GiB fixture, estimator, preferences), `internal/transfer/manager.go` (FIFO, 4 Hz) |
| T08 | Desktop UI and preferences | Done | `app.go` Wails bindings, React/TS UI (`Transfers`, `Google Drive`, `History`, `Settings`) |
| T09 | Failure injection and acceptance testing | Done | `internal/e2e` chaos suite, `go test -race`, 512 MiB streaming benchmark (`0.17 MiB` delta, `221.63 MiB/s`) |
| T10 | Windows packaging and documentation | Done | `scripts/package.ps1`, `wails.json` metadata, `docs/` guides & `v0.1.0` release notes |

---

## T01 — Bootstrap architecture and build (2026-12-17)

### Summary & Decisions
- **Toolchain**: `go1.21.5 windows/amd64`, `node v22.16.0`, `npm 10.9.2`, `wails v2.17.1`.
- **Wails version**: Pinned `github.com/wailsapp/wails/v2 v2.9.2` in `go.mod` for compatibility with Go 1.21.5.
- **Module boundaries**: Created interface/stub packages under `internal/` (`auth`, `drive`, `transfer`, `checkpoint`, `metrics`, `integrity`, `platform`) with no T02+ implementation.
- **Verification**:
  - `npm run build` (`frontend/`): PASS
  - `npm test` (`frontend/`): PASS (`1 passed`)
  - `go mod tidy`, `go vet ./...`, `go test ./...`: PASS
  - `wails build`: PASS (`build/bin/gdtm.exe`)
  - Interactive GUI launch of `build/bin/gdtm.exe`: NOT RUN in headless session (manual launch recommended).

### Commits
- `5d22faf` `chore: initialize Go module, Wails v2 config, and gitignore`
- `391cb16` `feat(core): add Wails desktop shell and internal package stubs`
- `ac88919` `feat(frontend): bootstrap React TypeScript Vite shell and tests`
- `0abfd5d` `chore(ci): add build/test scripts and GitHub Actions CI skeleton`
- `74e5b60` `docs: add README with prerequisites and build instructions`

---

## T02 — Persistence, state model and secret store (2026-12-17)

### Summary & Decisions
- **SQLite (`internal/checkpoint`)**: Pure-Go `modernc.org/sqlite v1.29.10` with `WAL`, `synchronous=FULL`, `foreign_keys=ON`, `busy_timeout=5000`, `PRAGMA quick_check` on open (non-destructive on corrupt DB), versioned `schema_migrations`, explicit transactions (`WithTx`), `int64` offsets/sizes, and `RecoverInterruptedJobs` resetting active states to `Paused`.
- **State Machine & Job (`internal/transfer`)**: Implemented `Job` struct (with `EncryptedSessionURI` excluded from JSON and `String()`) and `ValidateTransition` enforcing §5.1.
- **Windows Security & Instance Guard (`internal/platform`)**: Implemented `DPAPIProtector` (`CryptProtectData` / `CryptUnprotectData` with `CRYPTPROTECT_UI_FORBIDDEN`), `AcquireInstanceGuard` (`CreateMutex` + `ERROR_ALREADY_EXISTS`), and `AppDataDir()` (`%LOCALAPPDATA%\gdtm`).
- **Verification**:
  - `go vet ./...`: PASS
  - `go test ./...`: PASS (including native Windows DPAPI round-trip, single-instance guard, 300 GiB / 5 TiB round-trip, invalid transition rejection, transaction rollback, crash recovery, no-plaintext-secrets scan, and corrupt/unavailable DB handling)
  - `npm test` (`frontend/`): PASS (`1 passed`)

---

## T03 — OAuth and Drive metadata/directory adapter (2026-12-17)

### Summary & Decisions
- **OAuth (`internal/auth`)**: Implemented Desktop OAuth 2.0 Authorization Code + PKCE S256 (`127.0.0.1:0` loopback), `state` validation, denial handling, DPAPI-encrypted config/token/account storage, coordinated token refresh preserving `refresh_token`, `ValidateAccount` (`ErrAccountMismatch`), and `Disconnect` (preserving job checkpoints).
- **Drive v3 (`internal/drive`)**: Implemented `Client` with cross-host redirect protection (`ErrCrossHostRedirect`), `GetAboutUser`, `EscapeQueryValue`, paginated `ListChildren` (classifying folders, Google-native docs, shortcuts, and `int64` sizes), `GetFileMetadata`, `CreateFolder`, and `GenerateID`.
- **Verification**:
  - `go vet ./...`: PASS
  - `go test ./...`: PASS (mocked PKCE/callback/refresh/denial/state mismatch/wrong-account/redaction, paginated `ListChildren`, `GenerateID`, `CreateFolder`, `GetAboutUser`, cross-host redirect refusal; `TestRealDriveSmoke` skipped unless `GDTM_REAL_DRIVE_SMOKE=1`).
  - `npm test` (`frontend/`): PASS (`1 passed`)

---

## T04 — Resumable upload engine (2026-12-17)

### Summary & Decisions
- **Drive Upload Protocol (`internal/drive/upload.go`)**: Implemented `InitiateResumableUpload`, `CreateZeroByteFile`, `UploadChunk`, `ProbeUploadSession`, and `ParseRangeHeader`; updated `CheckRedirect` to return `http.ErrUseLastResponse` on `308 Resume Incomplete`.
- **Checkpoint (`internal/checkpoint/sqlite.go`)**: Added `SaveRemoteFileID` to persist pre-generated Drive file IDs before create.
- **Upload Engine (`internal/transfer/uploader.go`)**: Implemented `Uploader.RunUpload` with bounded `io.NewSectionReader` reads, DPAPI-encrypted session URI persistence before payload PUTs, server-authoritative resume probe, lost-final-response reconciliation via `GetFileMetadata`, zero-byte create path, and `ActionRequired` (`session_expired`) on 404/410.
- **Verification**:
  - `go vet ./...`: PASS
  - `go test ./...`: PASS (308/Range parsing, 300 GiB headers, byte-identical upload with partial ack & short last chunk, zero-byte upload, resume without resending confirmed prefix, lost final response reconciliation, forced session expiration)
  - `npm test` (`frontend/`): PASS (`1 passed`)

---

## T05 — Resumable download engine (2026-12-17)

### Summary & Decisions
- **Safe Path & Finalization (`internal/platform/safepath.go`)**: Implemented `ValidateWindowsFileName` (rejecting reserved names, illegal chars, control chars, trailing dots/spaces, traversal), `SafeTargetPath`, `PartFilePath`, and `FinalizePartFile` (no-overwrite by default).
- **Drive Download Protocol (`internal/drive/download.go`)**: Implemented `ParseContentRange` and `DownloadRange` with `Accept-Encoding: identity`, strict `206` `Content-Range` validation, `200`-at-nonzero rejection (`ErrUnexpectedFullResponse`), and `416` handling (`ErrRangeNotSatisfiable`).
- **Download Engine (`internal/transfer/downloader.go`)**: Implemented `Downloader.RunDownload` with `.part` durability (`File.Sync` before `UpdateConfirmedOffset`), crash-tail truncation on resume, remote version/size change rejection, zero-byte download, and atomic `.part` rename.
- **Verification**:
  - `go vet ./...`: PASS
  - `go test ./...`: PASS (Windows filename/no-overwrite tests, 206/200/416 validation, byte-identical download, crash-tail truncation, remote version change rejection, zero-byte download)
  - `npm test` (`frontend/`): PASS (`1 passed`)

---

## T06 — Retry, integrity and crash reconciliation (2026-12-17)

### Summary & Decisions
- **Integrity & Redaction (`internal/integrity`)**: Implemented `StreamingVerifier` (`SHA256`, `HashFile` single-pass SHA-256 + MD5, `VerifyContent` preferring SHA-256 > MD5 > size-only) and `Redact` (stripping bearer tokens, OAuth secrets, and resumable upload session URIs).
- **Retry Policy (`internal/transfer/retry.go`)**: Implemented `ClassifyError` (`ClassTransient`, `ClassAuthReconnect`, `ClassPermanent`, `ClassDiskOrPermission`) and `RetryPolicy.Do` with injectable `Sleep`/`RandFloat64`, `Retry-After` support, full jitter, and immediate `ctx.Done()` cancellation.
- **Downloader Refinement (`internal/transfer/downloader.go`)**: Added streaming checksum verification before `FinalizePartFile` (mismatch -> `ActionRequired`, never `Completed`) and idempotent crash-after-rename reconciliation.
- **Verification**:
  - `go vet ./...`: PASS
  - `go test ./...`: PASS (SHA-256/MD5/size-only/mismatch, secret redaction, injectable backoff, permanent/permission no-retry, backoff cancellation, checksum mismatch never Completed, idempotent rename reconciliation)
  - `npm test` (`frontend/`): PASS (`1 passed`)

---

## T07 — Transfer queue, control and metrics (2026-12-17)

### Summary & Decisions
- **Metrics & Preferences (`internal/metrics`)**: Implemented `Preferences` (`Validate()`), `SpeedEstimator` (10s rolling window, injectable clock, regression reset, no `NaN`/`Inf`), and numeric formatting contract (`TotalChunks`, `CompletedChunks`, `CurrentChunk`, `FormatPercent` capped below 100% when incomplete, `FormatFraction`, `FormatSpeed`, `FormatETA`).
- **Queue Manager (`internal/transfer/manager.go`)**: Implemented `Manager` with FIFO ordering, single active worker exclusivity, `Pause`/`Resume`/`Cancel`/`Shutdown`, and ~4 Hz (`250ms`) throttled `TelemetrySnapshot` publishing.
- **Verification**:
  - `go vet ./...`: PASS
  - `go test ./...`: PASS (§3.3 300 GiB / 64 MiB / 68.4% / 28.4 MiB/s fixture, zero-byte, near-100% cap, 5 TiB overflow safety, estimator regression protection, queue exclusivity/FIFO order, pause/resume, snapshot throttling)
  - `npm test` (`frontend/`): PASS (`1 passed`)

---

## T08 — Desktop UI and preferences (2026-12-17)

### Summary & Decisions
- **Wails Backend (`app.go`, `main.go`)**: Wired `SQLiteStore`, `DPAPIProtector`, `auth.Service`, `drive.Client`, `transfer.Manager`, `SpeedEstimator`, and persisted `metrics.Preferences` (`ui_preferences`). Exposed auth, Drive browsing/folder creation, native file/directory pickers, job enqueue/control, and preferences bindings.
- **Desktop UI (`frontend/src/`)**: Implemented §3 layout with top bar, `Transfers`, `Google Drive`, `History`, and `Settings` tabs, active transfer card, queue table, Drive breadcrumb browser (disabling Google-native/shortcut items), details drawer, and separate `loadError` / dismissible `actionError` banners.
- **Verification**:
  - `npm run build` (`frontend/`): PASS
  - `npm test` (`frontend/`): PASS (`2 passed`)
  - `go vet ./...`: PASS
  - `go test ./...`: PASS (including `TestPreferencesSurviveRestart`)

---

## T09 — Failure injection and acceptance testing (2026-12-17)

### Summary & Decisions
- **Bug Fix**: Wrapped `App.ListDriveFolder` return values in `DriveListResult` (`(DriveListResult, error)`) for Wails v2 binding compatibility (`app.go`, `frontend/src/api.ts`).
- **E2E & Chaos Suite (`internal/e2e`)**: Built stateful mock Drive HTTP server with fault injection and bounded streaming sink, testing real SQLite + Windows DPAPI + `drive.Client` + `Uploader`/`Downloader`/`Manager` across Unicode/duplicate names, network cut & restart recovery, HTTP 429/503 retries, 401/permission/ENOSPC non-retryables, malformed 308/206/200/short responses, source mutation, failed DB tx rollback, session expiry, dropped final 200 reconciliation, missing checksums (`size_only`), graceful shutdown, and a 512 MiB virtual-source memory/throughput test.
- **Metrics**: Uninstrumented 512 MiB virtual upload (64 MiB chunks): `221.63 MiB/s`, incremental heap delta `0.17 MiB` (`< 16 MiB` target). Under `-race`: `38.53 MiB/s`, delta `0.00 MiB`.
- **Report**: Full details recorded in [docs/T09_TEST_REPORT.md](T09_TEST_REPORT.md).

---

## T10 — Windows packaging and documentation (2026-12-17)

### Summary & Decisions
- **Packaging (`wails.json`, `scripts/package.ps1`)**: Added Windows product metadata (`0.1.0`, no assumed open-source license) and reproducible `scripts/package.ps1` (`wails build -clean -platform windows/amd64 -ldflags "-s -w"` + `SHA256SUMS.txt`, optional `-Installer` for NSIS).
- **Documentation (`docs/`, `README.md`)**: Added `OAUTH_SETUP.md`, `USER_GUIDE.md`, `SECURITY.md`, `THIRD_PARTY_LICENSES.md`, and `RELEASE_NOTES.md`.

---

## Post-T10 Stabilization (R01–R12)

After T10, twelve stabilization rounds (`R01`–`R12`) hardened lifecycle durability, 4 Hz confirmed progress, Wails/React revisioned event delivery, per-attempt local activity, idle-I/O timeouts & retry classification, streaming SHA-256/MD5 verification, concurrent shutdown, disk-full handling, explicit external-error recovery, contradictory checksum detection, and file-hashing phase progress.

- Detailed evidence: [docs/stabilization-log.md](stabilization-log.md)
- System architecture & invariants: [docs/ARCHITECTURE.md](ARCHITECTURE.md)
