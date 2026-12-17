# T09 — Failure Injection and Acceptance Test Report

**Date:** 2026-12-17  
**Environment:** Windows 11 x64 (`windows/amd64`), `go test -race` enabled (`gcc` present), Node `v22.16.0`

## Summary

All automated E2E, chaos, unit, and frontend tests passed with the Go race detector (`-race`) enabled. One Wails v2 binding signature bug (`App.ListDriveFolder` returning 3 values instead of `(DriveListResult, error)`) was caught and fixed before building.

## Bugs Found & Fixed

- **`App.ListDriveFolder` binding signature** (`app.go`, `frontend/src/api.ts`): Changed return signature from `([]drive.RemoteEntry, string, error)` to `(DriveListResult, error)` to satisfy Wails v2 single-value + error binding requirements.

## Automated Test Matrix (`internal/e2e`)

| Scenario | Test Function | Status (`-race`) | Notes |
|---|---|---|---|
| Upload/download round-trip, Unicode (`백업_2026_日本語.img`), duplicate names, no plaintext session URI in DB | `TestE2ERoundTripUnicodeAndDuplicateNames` | PASS (0.43s) | Real SQLite + Windows DPAPI + `httptest` |
| Network cut (TCP hijack), DB close/reopen restart recovery, probe resume without resending confirmed prefix | `TestE2ENetworkCutAndRestartRecovery` | PASS (0.26s) | Offset `0` sent exactly once |
| HTTP 429 / 503 with `Retry-After` retry; non-retryable 401 (revoked token), `os.ErrPermission`, `syscall.ENOSPC` | `TestE2ETransientHTTP429And503AndNonRetryableErrors` | PASS (0.00s) | Injectable clock/backoff; permanent errors stop on attempt 1 |
| Malformed 308 `Range`, malformed 206 `Content-Range`, 200 at nonzero offset, short download body, source mutation, failed DB tx rollback | `TestE2EMalformedResponsesAndSourceMutationAndFailedDBTx` | PASS (0.18s) | Durable offset uncorrupted; `ActionRequired` on mutation |
| Session expiry (404) committed vs uncommitted, dropped final 200 reconciliation, missing remote checksums (`size_only`) | `TestE2ESessionExpiryInterruptedFinalCommitAndMissingChecksums` | PASS (0.23s) | Exactly 1 `GenerateID` call; no duplicates |
| Large virtual input (512 MiB, 64 MiB chunks, bounded sink, zero disk allocated) | `TestE2ELargeVirtualInputMemoryAndThroughput` | PASS (13.39s) | See metrics below |
| Graceful shutdown during active transfer | `TestE2EGracefulShutdown` | PASS (0.00s) | Exits promptly within 2s timeout |
| Opt-in real Google Drive E2E | `TestRealDriveOptInEndToEnd` | SKIP / NOT RUN | Requires `GDTM_REAL_DRIVE_E2E=1` + user OAuth approval |

## Memory & Throughput Measurements (512 MiB Virtual Source, 64 MiB Chunks)

| Mode | Elapsed | Throughput | Heap Before | Heap After | Incremental Delta | Target |
|---|---|---|---|---|---|---|
| Uninstrumented (`go test`) | `2.31s` | `221.63 MiB/s` | `0.58 MiB` | `0.75 MiB` | **`0.17 MiB`** | `< 16 MiB` |
| Race detector (`go test -race`) | `13.29s` | `38.53 MiB/s` | `0.82 MiB` | `0.70 MiB` | **`0.00 MiB`** | `< 16 MiB` |

*Note: Measured with deterministic `virtualPatternSource` (zero disk file allocated) streaming through `io.NewSectionReader` and `drive.Client` into a bounded SHA-256/MD5 mock `httptest` sink, excluding UI/WebView2 runtime baseline.*

## How to Run Opt-In Real Google Drive Tests

After importing your own Desktop OAuth client JSON and approving Drive quota, disk, and network usage:

```powershell
$env:GDTM_REAL_DRIVE_SMOKE = "1"
$env:GDTM_REAL_DRIVE_E2E = "1"
go test -v ./internal/drive/... ./internal/e2e/...
```
