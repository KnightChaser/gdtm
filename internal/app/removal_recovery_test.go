package app

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/KnightChaser/gdtm/internal/auth"
	"github.com/KnightChaser/gdtm/internal/checkpoint"
	"github.com/KnightChaser/gdtm/internal/platform"
	"github.com/KnightChaser/gdtm/internal/transfer"
)

func TestRemoveBatchConcurrentResume(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "race_remove.db")
	dlDir := filepath.Join(dir, "downloads")
	if err := os.MkdirAll(dlDir, 0o755); err != nil {
		t.Fatal(err)
	}

	target := filepath.Join(dlDir, "file.bin")
	part := platform.PartFilePath(target, "dl-race")
	payload := []byte("partial-download-bytes")
	if err := os.WriteFile(part, payload, 0o600); err != nil {
		t.Fatal(err)
	}

	a := NewApp()
	a.ctx = ctx
	a.emit = func(context.Context, string, ...any) {}
	a.protector = testSecrets{}
	if err := a.initWithDBPath(ctx, dbPath); err != nil {
		t.Fatalf("initWithDBPath() = %v", err)
	}
	defer Shutdown(a, ctx)

	acctJSON, _ := json.Marshal(&auth.Account{ID: "acct-1", DisplayEmail: "user@example.com"})
	tokJSON, _ := json.Marshal(&auth.Token{AccessToken: "tok", RefreshToken: "ref", Expiry: time.Now().Add(time.Hour)})
	_ = a.store.SaveSecret(ctx, "oauth_account", acctJSON)
	_ = a.store.SaveSecret(ctx, "oauth_token", tokJSON)

	// Block any resumed download in drive client so we can inspect safely.
	hold := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-hold:
		case <-r.Context().Done():
		}
		http.Error(w, "stopped", http.StatusServiceUnavailable)
	}))
	defer func() {
		close(hold)
		srv.Close()
	}()
	a.driveCli.BaseURL = srv.URL

	now := time.Now().UTC()
	job := &transfer.Job{
		ID: "dl-race", Direction: transfer.DirectionDownload, State: transfer.StatePaused,
		AccountID: "acct-1", LocalPath: target, PartPath: part, RemoteFileID: "rf-1",
		OriginalName: "file.bin", TotalBytes: 100, ConfirmedOffset: int64(len(payload)), ChunkSize: 50,
		CreatedAt: now, UpdatedAt: now,
	}
	if err := a.store.CreateJob(ctx, job); err != nil {
		t.Fatal(err)
	}
	_ = a.paths.ReserveDownload(job.ID, target, part)

	var wg sync.WaitGroup
	var remErr, resErr error
	wg.Add(2)
	go func() {
		defer wg.Done()
		remErr = a.RemoveJobs([]string{"dl-race"})
	}()
	go func() {
		defer wg.Done()
		resErr = a.ResumeJob("dl-race")
	}()
	wg.Wait()

	if remErr == nil && resErr == nil {
		t.Fatal("both RemoveJobs and ResumeJob succeeded concurrently")
	}
	if resErr == nil {
		// Resume won: part file must remain completely untouched.
		got, err := os.ReadFile(part)
		if err != nil || string(got) != string(payload) {
			t.Fatalf("resume won but part file was altered: err=%v data=%q", err, got)
		}
		_ = a.PauseAllJobs()
	} else {
		// Removal won: DB row gone and part file removed.
		if _, err := a.store.GetJob(ctx, "dl-race"); err == nil {
			t.Fatal("removal won but DB row still exists")
		}
		if _, err := os.Stat(part); !os.IsNotExist(err) {
			t.Fatalf("removal won but part file still exists: err=%v", err)
		}
	}
}

func TestRemoveBatchCommitFailure(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "commit_fail.db")
	dlDir := filepath.Join(dir, "downloads")
	if err := os.MkdirAll(dlDir, 0o755); err != nil {
		t.Fatal(err)
	}

	target := filepath.Join(dlDir, "keep.bin")
	part := platform.PartFilePath(target, "dl-keep")
	payload := []byte("important-partial-data-must-survive-rollback")
	wantSum := sha256.Sum256(payload)
	if err := os.WriteFile(part, payload, 0o600); err != nil {
		t.Fatal(err)
	}

	a := NewApp()
	a.ctx = ctx
	a.emit = func(context.Context, string, ...any) {}
	a.protector = testSecrets{}
	if err := a.initWithDBPath(ctx, dbPath); err != nil {
		t.Fatalf("initWithDBPath() = %v", err)
	}
	defer Shutdown(a, ctx)

	now := time.Now().UTC()
	job := &transfer.Job{
		ID: "dl-keep", Direction: transfer.DirectionDownload, State: transfer.StatePaused,
		AccountID: "acct-1", LocalPath: target, PartPath: part, RemoteFileID: "rf-keep",
		OriginalName: "keep.bin", TotalBytes: 100, ConfirmedOffset: int64(len(payload)), ChunkSize: 50,
		CreatedAt: now, UpdatedAt: now,
	}
	if err := a.store.CreateJob(ctx, job); err != nil {
		t.Fatal(err)
	}
	_ = a.paths.ReserveDownload(job.ID, target, part)

	// Inject rollback on DELETE FROM jobs.
	rawDB, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := rawDB.ExecContext(ctx, `CREATE TRIGGER fail_job_delete BEFORE DELETE ON jobs BEGIN SELECT RAISE(ABORT, 'injected delete rollback'); END;`); err != nil {
		_ = rawDB.Close()
		t.Fatal(err)
	}
	err = a.RemoveJobs([]string{"dl-keep"})
	_, _ = rawDB.ExecContext(ctx, `DROP TRIGGER fail_job_delete;`)
	_ = rawDB.Close()

	if err == nil {
		t.Fatal("RemoveJobs() = nil on injected DB rollback, want error")
	}

	// Verify part bytes, digest, length, and DB checkpoint are 100% intact.
	gotBytes, err := os.ReadFile(part)
	if err != nil {
		t.Fatalf("part file missing after rollback: %v", err)
	}
	gotSum := sha256.Sum256(gotBytes)
	if len(gotBytes) != len(payload) || hex.EncodeToString(gotSum[:]) != hex.EncodeToString(wantSum[:]) {
		t.Fatalf("part file altered after rollback: len=%d", len(gotBytes))
	}
	saved, err := a.store.GetJob(ctx, "dl-keep")
	if err != nil || saved.ConfirmedOffset != int64(len(payload)) || saved.State != transfer.StatePaused {
		t.Fatalf("DB checkpoint damaged after rollback: job=%+v err=%v", saved, err)
	}
	intents, err := a.store.ListCleanupIntents(ctx)
	if err != nil || len(intents) != 0 {
		t.Fatalf("cleanup_intents must be rolled back too, got %d (err=%v)", len(intents), err)
	}
}

func TestCleanupRecovery(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "cleanup_recovery.db")
	dlDir := filepath.Join(dir, "downloads")
	if err := os.MkdirAll(dlDir, 0o755); err != nil {
		t.Fatal(err)
	}

	// 1. Crash after commit / before deletion AND crash after deletion / before acknowledgment.
	partPending := filepath.Join(dlDir, "pending.bin.j-pend.part")
	if err := os.WriteFile(partPending, []byte("to-be-cleaned"), 0o600); err != nil {
		t.Fatal(err)
	}
	infoPend, _ := os.Stat(partPending)

	partAlreadyGone := filepath.Join(dlDir, "gone.bin.j-gone.part")

	// 2. Path reused by another file (identity mismatch): must NOT be deleted.
	partReplaced := filepath.Join(dlDir, "reused.bin.j-reuse.part")
	if err := os.WriteFile(partReplaced, []byte("brand-new-file-content-different-size"), 0o600); err != nil {
		t.Fatal(err)
	}

	a1 := NewApp()
	a1.ctx = ctx
	a1.emit = func(context.Context, string, ...any) {}
	a1.protector = testSecrets{}
	if err := a1.initWithDBPath(ctx, dbPath); err != nil {
		t.Fatalf("initWithDBPath(1) = %v", err)
	}

	// Seed intents simulating crash after commit.
	if err := a1.store.CommitRemovalWithIntents(ctx, nil, []checkpoint.CleanupIntent{
		{JobID: "j-pend", PartPath: partPending, PartSize: infoPend.Size(), PartModTime: infoPend.ModTime().UTC().UnixNano()},
		{JobID: "j-gone", PartPath: partAlreadyGone, PartSize: 12, PartModTime: 12345},
		{JobID: "j-reuse", PartPath: partReplaced, PartSize: 5, PartModTime: 12345},
	}); err != nil {
		t.Fatal(err)
	}
	Shutdown(a1, ctx)

	// Restart: j-pend and j-gone must be cleaned and cleared; j-reuse must remain untouched with pending intent.
	a2 := NewApp()
	a2.ctx = ctx
	a2.emit = func(context.Context, string, ...any) {}
	a2.protector = testSecrets{}
	if err := a2.initWithDBPath(ctx, dbPath); err != nil {
		t.Fatalf("initWithDBPath(2) = %v", err)
	}
	defer Shutdown(a2, ctx)

	if _, err := os.Stat(partPending); !os.IsNotExist(err) {
		t.Fatalf("j-pend part should be deleted on recovery, err=%v", err)
	}
	if _, err := os.Stat(partReplaced); err != nil {
		t.Fatalf("replaced file must NOT be deleted on identity mismatch: %v", err)
	}
	remIntents, err := a2.store.ListCleanupIntents(ctx)
	if err != nil || len(remIntents) != 1 || remIntents[0].JobID != "j-reuse" {
		t.Fatalf("remaining intents = %+v (err=%v), want only j-reuse", remIntents, err)
	}
	// Clear j-reuse intent for next sub-checks.
	_ = a2.store.DeleteCleanupIntent(ctx, "j-reuse")
	a2.paths.Release("j-reuse")

	// 3. Bulk CancelJobs must NEVER overwrite Completed, and must report remote abort failure.
	abortSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "abort boom", http.StatusInternalServerError)
	}))
	defer abortSrv.Close()
	a2.driveCli.BaseURL = abortSrv.URL

	now := time.Now().UTC()
	srcKeep := filepath.Join(dir, "upload-source.txt")
	if err := os.WriteFile(srcKeep, []byte("original-source"), 0o600); err != nil {
		t.Fatal(err)
	}
	doneOut := filepath.Join(dlDir, "completed.bin")
	if err := os.WriteFile(doneOut, []byte("completed-output"), 0o600); err != nil {
		t.Fatal(err)
	}
	encURI, _ := a2.protector.Protect([]byte(abortSrv.URL + "/upload/sess-1"))
	for _, j := range []*transfer.Job{
		{ID: "j-done", Direction: transfer.DirectionDownload, State: transfer.StateCompleted, AccountID: "acct-1", LocalPath: doneOut, OriginalName: "completed.bin", TotalBytes: 16, ConfirmedOffset: 16, ChunkSize: 16, CreatedAt: now, UpdatedAt: now},
		{ID: "j-up-paused", Direction: transfer.DirectionUpload, State: transfer.StatePaused, AccountID: "acct-1", LocalPath: srcKeep, EncryptedSessionURI: encURI, OriginalName: "upload-source.txt", TotalBytes: 15, ChunkSize: 15, CreatedAt: now, UpdatedAt: now},
	} {
		if err := a2.store.CreateJob(ctx, j); err != nil {
			t.Fatal(err)
		}
	}

	// Duplicate IDs + Completed + upload with failing remote abort.
	cancelErr := a2.CancelJobs([]string{"j-done", "j-done", "j-up-paused", "j-up-paused"})
	if cancelErr == nil {
		t.Fatal("CancelJobs with failing remote abort = nil, want error")
	}
	doneJob, _ := a2.store.GetJob(ctx, "j-done")
	if doneJob.State != transfer.StateCompleted {
		t.Fatalf("Completed job was overwritten to %s", doneJob.State)
	}
	upJob, _ := a2.store.GetJob(ctx, "j-up-paused")
	if upJob.State != transfer.StateCancelled {
		t.Fatalf("paused upload state = %s, want Cancelled", upJob.State)
	}

	// 4. Mixed upload/download removal preserves upload source and completed output.
	partMix := platform.PartFilePath(filepath.Join(dlDir, "mix.bin"), "j-dl-mix")
	if err := os.WriteFile(partMix, []byte("mix-part"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := a2.store.CreateJob(ctx, &transfer.Job{
		ID: "j-dl-mix", Direction: transfer.DirectionDownload, State: transfer.StatePaused,
		AccountID: "acct-1", LocalPath: filepath.Join(dlDir, "mix.bin"), PartPath: partMix,
		OriginalName: "mix.bin", TotalBytes: 8, ChunkSize: 8, CreatedAt: now, UpdatedAt: now,
	}); err != nil {
		t.Fatal(err)
	}
	// Clear failing session URI so mixed removal succeeds cleanly.
	_ = a2.store.SaveEncryptedSessionURI(ctx, "j-up-paused", nil, now)
	if err := a2.RemoveJobs([]string{"j-done", "j-up-paused", "j-dl-mix"}); err != nil {
		t.Fatalf("RemoveJobs(mixed) = %v", err)
	}
	if _, err := os.Stat(srcKeep); err != nil {
		t.Fatalf("original upload source must be preserved: %v", err)
	}
	if _, err := os.Stat(doneOut); err != nil {
		t.Fatalf("completed download output must be preserved: %v", err)
	}
	if _, err := os.Stat(partMix); !os.IsNotExist(err) {
		t.Fatalf("incomplete download part should be removed: err=%v", err)
	}
}
