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
