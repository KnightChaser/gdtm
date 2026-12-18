# R01 reproduction checkpoint

HEAD daeb149b402aca1880c511a40438ad57a74a25a6 matches review. Existing go.mod and build/ untouched. Windows amd64, Go 1.26.0.

| Owner | Observed path |
|---|---|
| App.tsx and api.ts | Action refresh reads ListJobs via bindings. No transfer:snapshot subscription found. |
| App | EnqueueUpload persists before scheduling. PauseJob delegates. ResumeJob returns on memory success, otherwise uses SQLite. ListJobs reads SQLite. |
| Manager | Cancels active context, returns before joining, maps Pausing to Paused and ordinary runner errors to FailedRecoverable. |
| App.runJob | Validates account, discards progress callback, constructs real engines. Startup sink records speed and emits to Wails when attached. |
| Uploader and Drive | Generate ID, initiate, PUT, parse 308 Range, persist confirmed offset. Existing sessions probe after Preparing. Interrupted nonfinal PUT takes error path with cancelled context and unchecked state write. |
| Downloader | Sync before checkpoint. Cancellation branch attempts state writes on worker context. Static inspection only. |
| SQLite and state.go | Validates transitions in transaction. Startup recovery maps Transferring to Paused. |

## Evidence

- PASS before and after, go test ./... (exit 0, nine packages). internal/transfer/manager_test.go now requires actual Resume, second invocation and Completed after Paused.
- PASS reproduction harness delivered in r01_test.go. Run go test -tags r01 -run "^TestR01" -count=1 -v . (exit 1, deliberate red). Remove opt-in isolation per case when repaired. No production edits or post-repair run.
- Test wiring replaces the startup manager with the same Manager and an observing wrapper around App.runJob. Temporary migrated DB, independent SQLite reader, fixture secrets, seeded file, loopback HTTP. Restart closes and reopens App in process.
- Server j1/f1 run 1 GET 200, one POST 200, PUT 0-4194303 308 durable 4194304, PUT 4194304-8388607 interrupted after reading 1 MiB, no reply. Durable 4194304 or 5242880.
- FAIL all four pause assertions. App j1 run 1 cancelled, writer exited, Paused/0 expected Paused/4194304. ListJobs and fresh DB Transferring/4194304 expected Paused/4194304. No further payload before resume.
- FAIL both same-instance resumes. App run 2 ErrInvalidTransition, FailedRecoverable/0. DB unchanged. Server zero probes, no next PUT. Code explains rejection at Transferring to Preparing before probe. The ignored write error itself was not instrumented.
- PASS restart continuation only. DB Paused/4194304 on reopen. Server run 2 empty PUT bytes */10485777 returned 308. Discarded case resumed at 4194304 through 8388607 (308), retained at 5242880 through 9437183 (308). Final PUT from 8388608 or 9437184 through 10485776 (200). App and DB Completed/10485777. One create, bytes and independent SHA-256 matched.
- FAIL confirmed progress. DB and list Transferring/4194304 while second PUT held. No matching snapshot within 5 seconds. Completed/10485777 after release.
- FAIL single PUT activity. DB and list Transferring/0 before ACK, no positive activity within 5 seconds. Test assumes JSON inFlightBytes as provisional observation field. PUT 0-4194303 returned 200, Completed/4194304 and independent digest matched.
- NOT RUN live Drive, DPAPI, UI runtime, download integration or product checksum enforcement. Fixture digest checks only reconstructed content. No release conclusion.

Changed files are the two tests above and docs/stabilization-log.md. Next eligible R02 requires separate authorization.

## R02 lifecycle contract (before implementation)

| Command | Prior state | Durable decision | Worker | Published result |
|---|---|---|---|---|
| Pause | Queued, active | Pausing then Paused | Drop queued entry or interrupt and join | Paused with committed offset |
| Resume | Paused, FailedRecoverable, resolved account mismatch | Validate account, commit Queued once | Schedule once | Queued |
| Cancel | Nonterminal | Cancelling then Cancelled | Interrupt and join before remote cleanup | Cancelled |
| Cancel after commit | Completed | Preserve completion | No abort | Completed |
| Shutdown | Active | Pause using independent cleanup deadline | Stop dispatch and join | Paused or recovery required |
| Startup | Queued or interrupted | Paused, except Cancelling becomes Cancelled | No automatic dispatch | Durable list |
| Runner exit | Active | Preserve committed outcomes or record recoverable failure | Reject stale callbacks | Read back durable state |

The Manager owns lifecycle decisions. Engines retain protocol checkpoints. A failed transition must never acknowledge a state that did not commit. Duplicate pause and cancel are idempotent. Duplicate resume is rejected.

### Reproduction and implementation

Baseline 8b02f4d. Windows amd64 Go 1.26.0. All tests use temporary stores and loopback HTTP.

- Before, go test -run "^TestR02" -count=1 -timeout=45s . exited 1. Startup left Queued, turned Cancelling into Paused and accepted a rejected recovery transaction. Wrong-account work became FailedRecoverable in memory and remained Queued on disk. Both wrong-account and expired-session resumes were accepted. Paused queue entries remained Queued on disk. Shutdown left a download Transferring.
- Before, go test -run "^TestR02(CancelUpload|CommitWins|RejectedPause)$" -count=1 . exited 1. Cancellation reported 0 instead of 4194304. Cancellation after the final local commit published Cancelled. A rejected Paused write was acknowledged.
- During implementation, go test -count=1 -run "^TestR02(CancelUpload|CancelBeforeCommit|CheckpointRefusal)$" . exited 1. Repeated cancellation issued two DELETEs. Rejected final offset yielded Completed/0. Cancellation during a held final PUT passed.
- Manager now serializes lifecycle transitions and registration for the existing single worker. The workerStore adapter routes engine lifecycle writes through this owner while SQLite retains checkpoint operations. It prevents completion after a rejected checkpoint. The worker exits before the independent five-second finalization context is used. The command waits without holding the manager lock. Recovery uses the existing schema and one transaction. Remote cleanup clears the session only after successful abort.
- app.go, internal/checkpoint/sqlite.go, internal/transfer/{manager,state,uploader,downloader}.go implement the change. Tests are in internal/transfer/manager_test.go, lifecycle_test.go, upload_integration_test.go and r01_test.go. The R01 pause matrix is now in the default suite.

### R02 results at e599ccd

- PASS go test -count=1 -timeout=90s ./... (exit 0, nine packages).
- PASS go test -race -count=2 -run "^Test(R01Pause|R02|Manager)" . ./internal/transfer (exit 0).
- PASS j1 run 1 after first PUT 308 and interruption of second PUT. Writer stopped. Manager, ListJobs and SQLite Paused/4194304. Run 2 in the same instance and after reopen sent one empty probe. Discarded case returned 308 at 4194304 and next PUT started at 4194304. Retained case returned 308 at 5242880 and next PUT started at 5242880. Final byte 10485776, one create, reconstructed bytes and SHA-256 matched, Completed/10485777.
- PASS queued pause, duplicate commands, stale callback, account correction, expired session refusal, download pause/cancel/shutdown, recovery transaction rejection and restart reconciliation. Upload cancel at 4194304 issued one DELETE across two calls. Cancellation before final ACK yielded Cancelled. Cancellation after local completion preserved Completed. Rejected pause reported recovery required. Rejected final checkpoint yielded FailedRecoverable/0 with recovery_required.
- FAIL (known, outside R02) go test -tags r01 -count=1 -run "^TestR01(ConfirmedProgress|SinglePUT)$" . (exit 1). Missing intermediate snapshot at 4194304 and missing pre-ACK activity. Next eligible R03 requires authorization.
- NOT RUN live OAuth/Drive, Wails runtime, product digest verification, crash during remote cleanup or exhaustive concurrency stress. Startup resolves local Cancelling records without automatically contacting Drive. Restart tests reopen the app and store inside one test process.

## R03 confirmed progress

Baseline 254f29e, implementation a7edbbe. Windows amd64, Go 1.26.0.

Reproduction command (exit 1 before, exit 0 after)

    go test -tags r01 -count=1 -run "^Test(R01ConfirmedProgress|R03|R02CheckpointRefusal)" ./internal/app ./internal/transfer

Before, the server accepted PUT 0-4194303 with 308 and held the second PUT. ListJobs and SQLite reported Transferring/4194304 but the Go sink missed that checkpoint for five seconds. Both engines produced empty callback sequences. After a rollback probe returned 3145728, the next Transferring event still showed 4194304. The virtual clock test lost the last pending value.

The production constructors already share workerStore in App.runJob. Reporting there after SQLite commit covers both engines without changing their public APIs. DownloadRange returns before file Sync, then the downloader writes the offset. The Manager captures values under its lock, orders snapshots in a FIFO and invokes the sink outside the lock. One timer per execution reads the latest offset. State changes supersede delayed progress.

| Criterion | Result and evidence |
|---|---|
| Confirmed upload | PASS. Runner callbacks 4194304, 8388608, 10485777. The intermediate Transferring/4194304 snapshot arrived while PUT 2 was held. The default suite now runs TestR01ConfirmedProgress. |
| Probe correction | PASS. Job j1 run 1 paused at 4194304. Run 2 empty PUT returned 308 at 3145728. Next PUT began at 3145728. Callbacks continued at 7340032 and 10485777. Retained and discarded prefix cases passed too. |
| Download | PASS. Two 206 responses produced callbacks 4 and 8 with committed offsets and timestamps, Verifying/8 and Completed/8. Sync ordering verified in code. |
| Rejected checkpoint | PASS. SQLite triggers rejected the final update. Download callbacks stopped at 4 and upload produced no callback for the failed single PUT. Neither published the rejected offset. |
| Coalescing and ordering | PASS. Virtual time, callbacks 10, 80, 45. Another job queued at 200 ms. First job emitted 45 at 250 ms. Pause and completion flushed immediately with no late progress after one virtual second. Sink reentered GetJob. |

- PASS go test -count=1 ./... (exit 0, nine tested packages).
- PASS go test -race -count=2 -run "^Test(R01|R02|R03|Manager)" ./internal/app ./internal/transfer (exit 0).
- Changed internal/app/{app.go,progress_test.go,r01_test.go,upload_integration_test.go}, internal/transfer/{manager.go,progress_test.go,snapshot.go} and this log.
- NOT RUN live Drive, Wails/React delivery, physical disk failure or pre-ACK activity. TestR01SinglePUT remains opt-in for R05. Next eligible R04 requires authorization.

## R04 Wails and React delivery

Baseline a7ef39f. Go changes 954e232, frontend changes beca578.

### Before

- go test -count=1 -run "^TestR04" ./internal/app (exit 1). The Wails transport received telemetry without a versioned JobView. The first fixture attempt omitted the loopback override and failed with a URL error using synthetic credentials. Only the corrected loopback run counts as reproduction.
- From frontend, npm.cmd test -- transferEvents.test.tsx (exit 1). Five failures included zero StrictMode subscriptions, missing 50% and Pausing updates, absent reconnect refresh and a raw rejection in the alert.

### Delivery contract

Manager snapshots trigger one SQLite job read. ListJobs and event reads share a lock and an increasing process-local revision across runs. Each event keeps the original telemetry fields and carries a formatted job. Missing rows are discarded. A read failure sends no view so React can surface a safe error. No DB schema change.

The typed runtime adapter subscribes to transfer:snapshot and returns the individual listener disposer. useTransferJobs subscribes before listing and reconciles on focus and online. It compares revisions by job ID, keeps new rows received during a list request and rejects superseded requests. JobActions centralizes command availability. Preferences have a separate draft.

### After

- PASS go test -count=1 ./... (exit 0, nine tested packages). The production app manager, SQLite and HTTP downloader emitted a JSON view for 4 of 8 bytes at 50% while the second request was held. No checkpoint time appeared before commit. Pausing preceded Paused/4 and ListJobs returned a later revision.
- PASS go test -race -count=2 -run "^TestR04" ./internal/app (exit 0).
- PASS npm.cmd test (exit 0, nine tests). StrictMode left one listener mounted and zero after cleanup. Unsolicited progress, active worker selection, lower corrected offsets, history movement, stale lists, reconnect, unsaved preferences, disabled commands, safe failures, account recovery and delayed events after removal passed.
- PASS tsc --noEmit and npm.cmd run build -- --outDir <temporary-output-directory> (exit 0). Existing frontend/dist was preserved.
- NOT RUN live desktop WebView, live Drive/OAuth or pre-ACK activity. Go tests replaced Wails emission at the transport boundary. React tests exercised the production adapter with an in-memory runtime. No end-to-end desktop claim.

Files changed in internal/app include app.go, snapshot.go and snapshot_test.go. Frontend changes in frontend/src include App.tsx, App.test.tsx, api.ts, types.ts, JobActions.tsx, useTransferJobs.ts and transferEvents.test.tsx. This log records the handoff. Next eligible R05 requires authorization.

## R05 local activity, throughput and ETA

Baseline 01e59bc. Windows amd64, Go 1.26.0. Commits e64763b (test synchronization), 2e1862c (Go) and 690f9cb (React).

### Reproduction

- go test -tags r01 -count=1 -run "^Test(R01SinglePUT|R05)" ./internal/app ./internal/metrics (exit 1 before, 0 after). No positive body activity during the held PUT or after seven download bytes. Verifying could display 100%. A stalled rate remained 400 B/s. Extreme values produced an infinite speed or zero ETA.
- go test -count=1 -run "^TestR05" ./internal/transfer (exit 1 before, 0 after). Both paced jobs completed without detectable live activity, stable useful rate, short attempt or stall.
- In frontend, npm.cmd test -- transferEvents.test.tsx (exit 1 before). The transfer card lacked a local activity label.
- During verification, virtual time exposed a stale 32 B/s reading between response and DB commit. Retiring the whole reading fixed it. An initial Windows ThreadSanitizer run failed to restore an address. A verbose race run identified unsynchronized reads of the R03 test event slice. The recorder now returns locked copies with the same assertions.

### Implementation and evidence

Payload readers and writers count actual returned bytes in a separate atomic counter per attempt. The execution owns its sampling windows. A single timer coalesces activity at 250 ms. Rate windows retain at most 48 observations over ten seconds. One second of inactivity clears rates. ETA requires two observed durable advances and a sample span of at least one second. Local reads may be buffered. Only SQLite checkpoints determine progress and resume offsets.

| Criterion | Result |
|---|---|
| Single PUT | PASS. Server held bytes 0-4194303/4194304 before 200. App j1 run 1 reported positive activity up to 4194304 while DB and list stayed at zero. Final bytes and independent SHA-256 matched. TestR01SinglePUT now runs by default. |
| Download | PASS. Held a 17-byte response after seven written bytes. Event and list showed 7 B locally, 0 confirmed, no checkpoint time, unknown ETA. Paused cleared activity. |
| Retry and rollback | PASS. Partial ACK and no-progress retry started new baselines. Probe corrections did not contribute useful speed. Existing pause/reopen matrix passed. |
| Sampling | PASS. Two virtual-time jobs, a final five-byte attempt, stalled I/O and a timer between response and commit. No leaked rates, double counting or negative/nonfinite samples. |
| Numeric limits | PASS. Zero bytes, near completion at 0/2/6 decimals and large ETA bounds. A virtual 300 GiB source exercised the final byte of each section, 76800 at 4 MiB and 4800 at 64 MiB, without allocating the file. |
| UI | PASS in jsdom. Activity, buffering notice, confirmed fraction and checkpoint remain separate. Upload history shows Not verified when the result is missing. |

Final commands (all exit 0)

    go test -count=100 -run "^TestR05(PacedUpload|TimerBetweenResponseAndCommit)$" ./internal/transfer
    go test -race -count=50 -run "^Test(R03|R05)" ./internal/transfer
    go test -count=1 ./...
    go test -race -count=2 -run "^Test(R0[1-5]|Manager|Spec300|EdgeCases)" ./internal/app ./internal/metrics ./internal/transfer
    npm.cmd test
    npm.cmd run build -- --outDir <temporary-output-directory>

Nine Go packages and ten frontend tests passed. Changes cover internal/transfer (instrumentation, manager, snapshots and tests), internal/metrics (estimator, formatting and tests), internal/app (views, snapshots and integration tests), frontend/src (App, styles, types and tests) and this log.

NOT RUN real Drive or desktop WebView, full 300 GiB transfer or production checksum enforcement. The local read rate does not establish remote acceptance. R07 verification work remains separate. Next eligible R06 requires authorization.

## R06 - Timeouts, retries and session reconciliation

Baseline ff0a0d0. Local Windows tests used loopback HTTP, real app workers and temporary SQLite. The focused fault matrix uses 12 bytes in 4-byte chunks for exact boundaries. The existing 10 MiB + 17 B integration matrix remains in the full suite.

Before each repair, the following targeted commands exposed failures.

    go test -count=1 -run "^TestR06" ./internal/drive
    go test -count=1 -run "^TestR06" ./internal/app
    go test -run TestR06 ./internal/transfer
    go test -run "TestR06Sessions/init|TestR06DownloadStall" ./internal/drive ./internal/app
    npm.cmd test -- transferEvents.test.tsx

| Criterion | Evidence |
|---|---|
| Continuous and idle I/O | PASS. The total deadline stopped a 32-byte response at 30 bytes after 30.000 s and a scaled response at 5/9. All bytes now arrive over 31 s. Scaled PUT and GET exceed their idle budgets while active. Stalled response bodies cancel. An internal download timeout previously appeared as user cancellation. Metadata retains a 30 s total limit. |
| Bounds and secrecy | PASS. Signed, overflowing and beyond-request acknowledgements previously passed. Invalid ranges, URI parsing, status bodies and stalled PUTs now return safe errors. Missing Range can move the checkpoint back after a probe. Three stalled acknowledgements stop the loop. |
| Recovery | PASS. Interrupted PUTs previously failed without a probe. Before, partial and full acceptance, lost final reply, rollback, 429 with a one-second floor, 503 and rate-limited 403 now recover with one generated ID and one session. Persistent disconnects exhaust retries, then database reopen and resume skip the confirmed prefix. The outage fixture now stays down until reopen to exercise exhaustion. Partial download retries truncate, sync and seek before writing again. |
| Auth and cancellation | PASS. Previously 401 at initiation or PUT did not refresh. One refresh per run now covers both. Repeated rejection, permission and quota route to distinct action categories. Cancel interrupts a 30 s backoff without another PUT. SQLite records the wait count. |
| Expiry | PASS. Previously the expired PUT skipped lookup and no restart control existed. Four bytes remain confirmed until approval. Ordinary resume is rejected. Two lookups guard expiry and approved restart. Only that case creates two sessions for one ID. Existing committed-expiry coverage reconciles without a new create. Declining the UI prompt makes no call. |

Implementation commits 9f7f2e6 (internal/auth and internal/drive), a52cda4 (internal/app, internal/checkpoint, internal/e2e and internal/transfer), 6635cc0 (frontend/src). Separate upload-run and retry helpers keep POST, PUT and read replay rules distinct. Read and create retries use up to three retries with jitter. Server hints over 60 seconds stop automatic retry. Idle monitoring tracks transport body reads, which can include buffering.

Final commands

    go test -count=1 ./...
    go test -race -count=1 ./internal/drive ./internal/transfer ./internal/app ./internal/e2e
    npm.cmd test
    npm.cmd run build -- --outDir <temporary-output-directory>

PASS for nine Go packages, four race-tested packages, eleven UI tests and the TypeScript/Vite build. NOT RUN live Drive, real OAuth, desktop WebView or a dedicated TLS stall. These tests establish local protocol behavior. ID and size checks do not establish content integrity. Next eligible R07 requires separate authorization.

## R07 - Upload integrity and truthful completion

Baseline 79527d2. Windows, loopback Drive HTTP, real manager, worker, migrations and temporary SQLite. Critical crash windows were simulated with SQLite triggers and application reopen. No live accounts.

Failing regression commands before the corresponding fixes

    go test -count=1 -run TestR07 ./internal/app ./internal/transfer
    go test -run TestR07PartAliasesDestination ./internal/transfer
    go test -count=1 -run "TestR07DownloadPublication|TestR07Integrity/partialMismatch|TestR05PacedUpload" ./internal/app ./internal/transfer
    npm.cmd test -- transferEvents.test.tsx

| Criterion | Before and after |
|---|---|
| Original source | PASS. A same-size replacement after interruption and a mutation during PUT previously completed. A SHA-256 checkpoint is saved before remote work. Resume checks it before any request. Changes and previously started legacy jobs without a fingerprint require action. Source files remain present. |
| Completion paths | PASS. Ordinary and zero-byte responses, 409, completed probes, expired sessions and lost responses share verification. ID and size rejection already existed but lacked durable evidence. Wrong parent and bad SHA-256 previously completed. Conflicting partial receipts cannot be overwritten by metadata lookup. Matching SHA-256 and MD5 fallback are covered. |
| Missing checksums | PASS. Metadata is fetched explicitly when incomplete. Missing checksums previously allowed completion. Both directions now await separate approval, recheck the file, and retain acknowledged_unverified. The UI covers refusal and acceptance. Ordinary resume cannot acknowledge. |
| Persistence | PASS. A rejected verification write cannot publish a match. A rejected Completed transition after a remote commit or local rename leaves a recoverable job. Reopening the DB and resuming produced one upload create and one data PUT, or one download range in total. |
| Download publication | PASS. Changed versions including empty files and unrelated same-size targets previously passed. A hard-linked partial file overwrote user bytes before reporting an error. The new check preserves those bytes. Windows MoveFile refuses a competing destination at publication. |
| Resource use | PASS. The 512 MiB virtual upload passed its existing 16 MiB retained heap delta assertion. This assertion does not measure peak memory. |

Source identity and cost

The worker binds the original content at the first preflight scan. Enqueue records size and modification time. The open handle and current path are compared around each scan. A fresh successful upload normally reads the entire file twice in addition to the PUT reads. Preparation establishes the durable SHA-256 and verification detects changes during transfer. Resumption repeats the scans. SHA-256 and MD5 use one 64 KiB buffer per scan. MD5 is used for Drive compatibility when SHA-256 is unavailable. Existing jobs without any remote work may establish their first fingerprint. A replacement preserving size and modification time before the first scan cannot be distinguished from the selected file by these checks.

The existing job columns store the fingerprint, remote digest, verification level and result, and download finalization intent. No migration was required. Prior progress and transport fixtures now supply digest evidence for successful transfers. Missing-digest scenarios keep their original assertions and additionally check for an approval state.

Final commands

    go test -count=1 ./...
    go test -race -count=1 ./internal/app ./internal/transfer ./internal/e2e ./internal/platform ./internal/checkpoint ./internal/integrity ./internal/drive
    npm.cmd test
    npm.cmd run build -- --outDir <temporary-output-directory>
    git diff --check 79527d2 HEAD

PASS for nine Go packages, seven race-tested packages, twelve UI tests, TypeScript/Vite build and diff checks. The sandbox denied the hard-link fixture in the first race run. The same command passed with a normal Windows temporary directory.

Changes by commit

- 6b10007 - internal/checkpoint, internal/drive and internal/integrity evidence storage and metadata.
- ca3baae - internal/transfer upload verification, internal/app worker and manager wiring, upload and internal/e2e fixtures.
- 8ebe98d - internal/transfer download checks, internal/platform publication and regression tests.
- 055741b - frontend/src job actions, adapter, status and tests.
- 954da0c - internal/app/integrity_test.go integration and restart matrix.

NOT RUN live Drive, desktop WebView, forced machine power loss or non-Windows publication. An accepted transfer without a remote digest remains unverified. Next eligible R08 requires separate authorization.

## R08 - Concurrency and shutdown

Baseline a42efca. Windows tests use Go synctest, controlled callbacks, temporary SQLite, real application workers and a loopback upload server. Existing code already removed a queue entry and registered its active execution under one mutex. The worker checked stopped on each dequeue. Neither duplicate dispatch nor a post-cancellation unlocked job read was reproduced. The interrupt waiter reads the execution result after done closes. These synchronization points remain in place.

Reproduction commands, run before the corresponding repairs

    go test -count=1 -run TestR08 ./internal/transfer
    go test -count=1 -run TestR08 ./internal/app
    go test -run TestR08DelayedNotifications ./internal/app
    go test -run TestR08ShutdownStopsTransportBeforeWrite ./internal/transfer
    go test -count=1 -run TestR08RemoveDuringAbort ./internal/app
    npm.cmd test -- transferEvents.test.tsx

| Criterion | Evidence |
|---|---|
| Worker and publisher lifetime | PASS. A blocked command publisher outlived Shutdown. A synchronous callback pausing its worker exceeded its deadline. A single asynchronous FIFO now runs outside the dispatch mutex. Shutdown closes admission, cancels the active context before a slow pause write, then joins worker, timers, publishers and admitted bridge calls before SQLite closes. Concurrent shutdown callers share one close. |
| Pause, resume and cancel | PASS. Four pause/resume cycles with competing resumes reject duplicate admission. Delayed progress from a retired execution cannot advance its successor. Four cancellation callers and three shutdown callers converge without double close. |
| Removal and event order | PASS. Removal previously overtook a committed runner and the job returned. Pending Queued and Cancelled events also survived removal. Removal now joins the writer, commits deletion under the manager lock and drops pending events. A callback already in progress may finish. A delayed DB read originally reported four completions for one job. Superseded state notifications are now dropped. |
| Remote cleanup | PASS. A held session DELETE allowed removal to delete the checkpoint before cleanup, producing record not found. Cancel and remove now serialize session cleanup through the final write. |
| Shutdown and restart | PASS. A stopped manager previously left a rejected upload queued in SQLite. Enqueue and initial persistence now share one admission decision. One held PUT and two queued uploads produced one session and one PUT. Concurrent shutdown cancelled the request. Reopening SQLite returned three paused jobs at offset zero. |
| UI removal | PASS. A refresh after removal previously restored a stale active card. Both list and event paths now exclude removed IDs. |

Final commands

    go test -race -count=50 -timeout 240s -run "^Test(R08|R04SnapshotPayload)" ./internal/app ./internal/transfer
    go test -count=1 ./...
    go test -race -count=1 ./...
    npm.cmd test
    npm.cmd run build -- --outDir <temporary-output-directory>
    git diff --check a42efca HEAD

PASS for 50 race-instrumented repetitions of the targeted tests, all nine Go test packages with and without race instrumentation, thirteen frontend tests, TypeScript/Vite build and diff checks.

- 4fafe74 - frontend/src/useTransferJobs.ts and transferEvents.test.tsx.
- 93d75ea - internal/transfer manager, FIFO delivery and shutdown tests.
- 3e29dbe - internal/app transfer commands, snapshot filtering and SQLite/HTTP integration tests.

NOT RUN live Drive, desktop WebView or forced process termination. Orderly shutdown assumes the event sink eventually returns. The tests establish behavior for the exercised schedules. Next eligible R09 requires separate authorization.

## R09 - Integrated release checks

**HOLD** pending Windows desktop smoke and resolution of the generated declaration error. No publishing. Windows amd64, Go 1.26.0, Node 22.16.0, Wails 2.17.1. Ordinary regressions run by default. Only platform build constraints remain. Both real Drive flags stayed off. The live opt-in placeholders do not establish real Drive behavior.

### Reproduction and recovery

- FAIL (1) before repair, `go test -count=1 -run TestR09DownloadMatrix ./internal/app`. Signed and duplicate Content-Range headers and both declared and chunked five-byte bodies for four requested bytes reached Completed/8. Injected ENOSPC returned drive_error.
- FAIL (1) before repair, `go test -v -run TestR09 ./internal/transfer ./internal/drive`. Excess 200 data was accepted and Windows disk errors were treated as transient. Large offsets already passed.
- PASS (0) after repair, `go test -count=1 -v -run "^TestR09" ./internal/app ./internal/transfer ./internal/drive`. Excess 200 data rejected. Wrapped Windows errors 39 and 112 classified as disk errors. Eleven app cases use SQLite, HTTP and a real partial file.
- Server d1 received GET bytes=4-7. For ignored Range, wrong start, signed or duplicate range, excess declared/chunked bodies and 416, one request only. App d1 retained abcd, FailedRecoverable/4, no final file. Short body triggered one retry at 4. ENOSPC after two real bytes written left disk_full/4 until explicit resume, then verified completion at 8. Crash tail removed before GET. Changed version left ActionRequired remote_changed/8 without publication.
- Virtual HTTP offsets with 17-byte bodies in each direction, total 322122547200. PUT 4294967313-4294967329 returned 308 with next offset 4294967330. PUT 322122547183-322122547199 returned 200 at total. Corresponding ranged GETs passed. No full 300 GiB transfer.

### Integrated upload evidence

PASS (0) for both commands below.

```
go test -count=1 -v -run "^Test(R01|R02|R03|R06Sessions/lost|R07|R09)" ./internal/app
go test -v -count=1 -run "^TestR06Sessions$/^lost$|^TestR07Integrity$/^commit$" ./internal/app
```

- App j1/run1 paused with no active writer. List and independent DB read agreed on Paused/4194304. Same-process and reopened cases reached run2 Completed/10485777 with one byte-identical object and matching digest. Separate single-request case showed positive activity at Transferring/0 before Completed/4194304.
- Server j1/run1 PUT 0-4194303 returned 308. PUT 4194304-8388607 interrupted without reply. Run2 empty PUT bytes */10485777 returned 308. Probe 4194304 led to PUT starts 4194304 and 8388608. Probe 5242880 led to 5242880 and 9437184. Rollback probe 3145728 led to 3145728 and 7340032. Final response 200.
- SQLite trigger rejected 4194304 after HTTP 200. App remained FailedRecoverable/0. Transaction rollback left no sentinel row. Denied completion commit did not replay data on reopen. Lost final ACK at 12/12 recovered to Completed/12 with one ID, one creation, three sends and one probe.
- PASS (0) `go test -count=1 -v -run "^TestE2ELargeVirtualInputMemoryAndThroughput$" ./internal/e2e`. Eight 64 MiB chunks to a 32 KiB streaming sink in 7.053 s (72.60 MiB/s). HeapAlloc sampled every 10 ms grew at most 0.97 MiB observed against a 64 MiB bound. Post-GC growth 0.21 MiB. Sampling can miss spikes and excludes native RSS.

### Toolchain and remaining risks

- PASS (0 each) `go test -count=1 ./...` and `go test -race -count=1 ./...` across nine packages.
- PASS (0 each) in isolated archive of c98d754, `npm.cmd --prefix frontend ci --offline --no-audit --no-fund`, `npm.cmd --prefix frontend test` (13 tests), `.\frontend\node_modules\.bin\tsc.cmd -p frontend --noEmit`, `go vet ./...`, `go build ./...`, `.\scripts\build.ps1`. All 19 distinct app calls in api.ts have generated JS targets. Candidate SHA-256 96AFAF22B2BE4436E9A7EB7AE7775A27F5C1DD06FE289075C4001AAA0C176560.
- FAIL (1) supplemental `.\frontend\node_modules\.bin\tsc.cmd --noEmit --target ES2020 --module ESNext --moduleResolution Bundler --skipLibCheck false frontend/src/wailsjs/go/main/App.d.ts`. TS2305 on context imported for InitWithDBPath via embedded App. Project settings skip declaration checks. Wails also warned about time.Time. Runtime impact unverified.
- NOT RUN desktop OAuth, protected credential reuse after process restart, live Drive checksums, physical disk exhaustion, full-size transfer or remote CI (workflow specifies Go 1.21 vs module 1.26). See [separately authorized smoke procedure](R09-WINDOWS-SMOKE.md). Fixture success alone cannot establish backup reliability.

Changes under internal/ by commit

- a491459 drive/{download.go,offset_test.go}
- b3931f0 app/{app.go,release_test.go}, transfer/{disk_other.go,disk_windows.go,disk_windows_test.go,retry.go,request_retry.go}
- c98d754 e2e/chaos_test.go

Documentation in docs/stabilization-log.md and docs/R09-WINDOWS-SMOKE.md.

## R09 follow-up - Desktop bridge and CI configuration

The bridge regression initially failed with both an exported database initializer and time.Time in returned metadata. The initializer is now package-private. DriveEntry is an explicit desktop DTO with RFC3339Nano text, preserving the original metadata JSON while keeping time.Time in the Drive implementation. Tests belong to internal/app.

PASS (0) go test ./internal/app -count=1 and focused TestBridgeTypes / TestDriveEntryJSON. JSON parity covers zero time and nanosecond precision with a non-UTC offset.
PASS (0) wails build, with no time.Time warning.
PASS (0) frontend/node_modules/.bin/tsc.cmd --noEmit --target ES2020 --module ESNext --moduleResolution Bundler --skipLibCheck false frontend/src/wailsjs/go/main/App.d.ts.
PASS (0) npm.cmd --prefix frontend test, 13 tests.
CI now reads go-version-file from go.mod instead of pinning 1.21. Remote GitHub Actions execution is NOT RUN. Generated bindings remain ignored build outputs and were regenerated locally. Live OAuth and Drive smoke remain NOT RUN. Release readiness still depends on that separately authorized validation.

## R10 - Explicit recovery from external conditions

Reviewed HEAD e9d6caf6a7435620c65e94faaf2878467a566ebb. Scope R10 only. Existing user authorization for semantic local commits remains applicable. R11 and R12 are not executed.

Root cause verified in requestRetry.fail -> ActionRequired -> App.ResumeJob -> Manager.enqueueExisting. Admission permitted account_mismatch but rejected auth_required, permission and quota. JobActions also disabled resume for these categories. The repair allows only these external conditions with an account validator present. Existing account validation runs before enqueue and again in App.runJob. Upload preparation reloads the existing job, validates its source, decrypts its existing session and probes the server. No recovery flag, implicit restart or automatic sign-in resume was added.

Changed files
- internal/transfer/manager.go, limited admission policy.
- frontend/src/JobActions.tsx, Retry label using the existing Resume command, with accountResolved restricted to account_mismatch.
- internal/app/recovery_test.go, real app, manager and SQLite with HTTP fixtures and synthetic account/token storage.
- frontend/src/transferEvents.test.tsx, six UI regressions.
- docs/stabilization-log.md, evidence.

Before repair
- FAIL (1) go test ./internal/app -run TestR10 -count=1, all six cases rejected valid same-account explicit resume.
- FAIL (1) npm.cmd --prefix frontend test -- --reporter=dot, six new cases failed on absent Retry or incorrectly enabled unrelated recovery. An earlier run failed on missing test spies, which were corrected before evaluating production behavior.

After repair
- PASS (0) go test ./internal/app -run TestR10 -count=1 -v, six HTTP recovery cases.
- PASS (0) go test ./internal/app -run TestR10 -count=3, recovery and protected-category cases.
- PASS (0) go test -race ./internal/app ./internal/transfer -count=1, including existing session, integrity and lifecycle tests.
- PASS (0) npm.cmd --prefix frontend test -- --reporter=dot, 19 tests.
- PASS (0) npm.cmd --prefix frontend run build, TypeScript and Vite.
- An intermediate protected-category fixture attempted an illegal ActionRequired-to-ActionRequired transition. The store correctly rejected it. Each protected category now starts from a separate stored job. No state validation was weakened.

Acceptance
1. PASS explicit retry for all three categories.
2. PASS wrong-account retry rejected, same account accepted.
3. PASS existing job ID, remote ID, encrypted session and confirmed offset preserved while unresolved. Preparation and server probes exercised.
4. PASS normal HTTP operations recheck the external condition.
5. PASS unresolved conditions return ActionRequired with the original category, bounded requests and no automatic job recovery loop.
6. PASS expiry after waiting blocks ordinary resume and requires RestartExpiredUpload.
7. PASS source_changed, checksum_mismatch, checksum_missing, secret_error, remote_changed and session_expired remain protected from ordinary resume.
8. PASS Retry dispatches Resume without reusing accountResolved.
9. PASS synthetic reauthentication leaves the stored job blocked until explicit resume. UI rendering alone issues no resume request.

Sanitized application trace for each category
Initial run ActionRequired/4. Wrong-account resume rejected. Same-account credential replacement preserves ActionRequired/4. Explicit unresolved retry returns the same category and checkpoint. Resolved retry completes at 12 with the original remote ID. In expiry variants, ActionRequired/session_expired/4 intervenes and explicit restart approval precedes completion.

Server observations
Authentication scenario uses repeated 401 and one forced refresh per execution. Nonexpired recovery has one ID allocation, one creation, four probes and seven sends. Permission and quota variants have one ID, one creation, two probes and five sends. Expiry variants have two creations only after approval, with nine sends for authentication and seven for permission/quota. All final payloads equal the 12-byte source. Fixture Content-Range checks reject unexpected starts. No session URI or credentials appear in the evidence.

NOT RUN real OAuth, live Drive recovery, desktop smoke, full Windows build or remote CI in R10. Account/token replacement is a mocked authentication boundary, not browser reauthentication. The user's earlier manual photo and approximately 300 MiB archive checks are useful baseline evidence but do not cover these recovery cases. No live credentials or Drive data used. Existing go.mod changes and untracked build directory are excluded from the commit.

Next eligible task R11 requires explicit authorization. STOP.

## R11 - Contradictory checksum evidence

Reviewed HEAD a9fee251bc35d318f5135cf311ab2a744d1a67c8. Scope R11 only. No commit or push performed.

Root cause verified in `internal/transfer/verification.go` (`uploadRun.metadata`):
- `e.MD5Checksum != "" && full.SHA256Checksum == "" && !strings.EqualFold(e.MD5Checksum, full.MD5Checksum)` skipped MD5 comparison whenever `full` included `SHA256Checksum`.
- `e.SHA256Checksum != "" && !strings.EqualFold(...)` (and the MD5 branch) treated a checksum omitted from `full` as a conflict, and returning `full` alone dropped receipt-only checksums.

Repair:
- Added `checksumConflicts(a, b string) bool` (`a != "" && b != "" && !strings.EqualFold(a, b)`) and applied it independently to both `SHA256Checksum` and `MD5Checksum`.
- Merged non-empty receipt checksums omitted from `full` onto a shallow copy before returning.

Changed files:
- `internal/transfer/verification.go`
- `internal/app/integrity_test.go` (`TestR11ChecksumConflicts`)
- `docs/stabilization-log.md`

Before repair:
- FAIL (1) `go test -count=1 -v -run "^TestR11" ./internal/app` (`md5_conflict_with_matching_sha256` and `receipt_sha256_fetched_md5_only` failed).

After repair:
- PASS (0) `go test -count=1 -v -run "^TestR11" ./internal/app` (6/6 subtests)
- PASS (0) `go test -count=1 ./...`
- PASS (0) `go test -race -count=1 ./internal/app ./internal/transfer ./internal/integrity`
- PASS (0) `go vet ./...`
- PASS (0) `git diff --check`

NOT RUN live Drive, desktop WebView, or frontend tests (no frontend changes in R11). Next eligible task R12 requires explicit authorization. STOP.

## R12 - File hashing and verification progress

Reviewed HEAD 6d25360a33b9b53d1bfaf5fc74f35020e61c0091. Scope R12 only.

Root cause:
- `fingerprint` (`internal/transfer/verification.go`) and `Downloader.RunDownload` (`internal/transfer/downloader.go`) read the full file synchronously without reporting transient scan progress, leaving `Preparing` and `Verifying` apparently idle.

Repair:
- `internal/transfer/activity.go`, `manager.go`, `snapshot.go`, `verification.go`, `downloader.go`: Added `HashPhase` (`fingerprint`, `revalidate`, `verify_upload`, `verify_download`), `HashProgress`, `hashWindow` (reset per scan, 1s stall reset, `StableRate()`), and `trackHashReader` reusing the existing 250ms coalesced `Manager` snapshot timer without extra file scans or DB persistence.
- `internal/app/snapshot.go`, `app.go`: Extended `activityFor` to `Preparing`/`Verifying` and formatted `HashView` using `Preferences`.
- `frontend/src/types.ts`, `App.tsx`, `App.css`: Added `HashProgressPanel` displaying phase label, progress bar, fraction, speed, and ETA separately from confirmed transfer progress.

Final commands (all exit 0):
- `go test -count=1 -v -run "^TestR12" ./internal/transfer ./internal/app`
- `go test -race -count=1 ./internal/transfer ./internal/app ./internal/integrity`
- `go vet ./...`
- `cd frontend && npm test && npm run build` (20 tests)
- `wails build -platform windows/amd64`

NOT RUN live Drive, desktop WebView runtime, or physical 300 GiB transfer.
