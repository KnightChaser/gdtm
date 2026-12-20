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

	setup := func(t *testing.T, name string) (*App, string, string, []byte, func()) {
		t.Helper()
		dir := t.TempDir()
		dbPath := filepath.Join(dir, name+".db")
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
		partID, err := platform.StablePathIdentity(part)
		if err != nil {
			t.Fatalf("StablePathIdentity(part) = %v", err)
		}

		a := NewApp()
		a.ctx = ctx
		a.emit = func(context.Context, string, ...any) {}
		a.protector = testSecrets{}
		if err := a.initWithDBPath(ctx, dbPath); err != nil {
			t.Fatalf("initWithDBPath() = %v", err)
		}

		acctJSON, _ := json.Marshal(&auth.Account{ID: "acct-1", DisplayEmail: "user@example.com"})
		tokJSON, _ := json.Marshal(&auth.Token{AccessToken: "tok", RefreshToken: "ref", Expiry: time.Now().Add(time.Hour)})
		_ = a.store.SaveSecret(ctx, "oauth_account", acctJSON)
		_ = a.store.SaveSecret(ctx, "oauth_token", tokJSON)

		hold := make(chan struct{})
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			select {
			case <-hold:
			case <-r.Context().Done():
			}
			http.Error(w, "stopped", http.StatusServiceUnavailable)
		}))
		a.driveCli.BaseURL = srv.URL

		now := time.Now().UTC()
		job := &transfer.Job{
			ID: "dl-race", Direction: transfer.DirectionDownload, State: transfer.StatePaused,
			AccountID: "acct-1", LocalPath: target, PartPath: part, LocalFileIdentity: partID, RemoteFileID: "rf-1",
			OriginalName: "file.bin", TotalBytes: 100, ConfirmedOffset: int64(len(payload)), ChunkSize: 50,
			CreatedAt: now, UpdatedAt: now,
		}
		if err := a.store.CreateJob(ctx, job); err != nil {
			t.Fatal(err)
		}
		_ = a.paths.ReserveDownload(job.ID, target, part)

		cleanup := func() {
			close(hold)
			srv.Close()
			Shutdown(a, ctx)
		}
		return a, part, dbPath, payload, cleanup
	}

	// 1. Deterministic ordering: Resume wins before RemoveJobs commits.
	t.Run("ResumeWins", func(t *testing.T) {
		a, part, _, payload, cleanup := setup(t, "resume_wins")
		defer cleanup()

		entered := make(chan struct{})
		release := make(chan struct{})
		a.onBeforeRemoveCommit = func() {
			close(entered)
			<-release
		}

		remDone := make(chan error, 1)
		go func() {
			remDone <- a.RemoveJobs([]string{"dl-race"})
		}()
		<-entered

		if err := a.ResumeJob("dl-race"); err != nil {
			close(release)
			t.Fatalf("ResumeJob() = %v, want nil", err)
		}
		close(release)

		if err := <-remDone; err == nil {
			t.Fatal("RemoveJobs() = nil after ResumeJob won, want error")
		}
		wantSum := sha256.Sum256(payload)
		got, err := os.ReadFile(part)
		if err != nil {
			t.Fatalf("part file missing after Resume won: %v", err)
		}
		gotSum := sha256.Sum256(got)
		if hex.EncodeToString(gotSum[:]) != hex.EncodeToString(wantSum[:]) {
			t.Fatalf("part file digest changed after Resume won")
		}
		_ = a.PauseAllJobs()
	})

	// 2. Deterministic ordering: Removal wins before ResumeJob runs.
	t.Run("RemovalWins", func(t *testing.T) {
		a, part, _, _, cleanup := setup(t, "removal_wins")
		defer cleanup()

		if err := a.RemoveJobs([]string{"dl-race"}); err != nil {
			t.Fatalf("RemoveJobs() = %v, want nil", err)
		}
		if err := a.ResumeJob("dl-race"); err == nil {
			t.Fatal("ResumeJob() = nil after RemoveJobs won, want error")
		}
		if _, err := a.store.GetJob(ctx, "dl-race"); err == nil {
			t.Fatal("DB row still exists after RemovalWins")
		}
		if _, err := os.Stat(part); !os.IsNotExist(err) {
			t.Fatalf("part file still exists after RemovalWins: err=%v", err)
		}
		if intents, err := a.store.ListCleanupIntents(ctx); err != nil || len(intents) != 0 {
			t.Fatalf("pending intents after RemovalWins = %+v (err=%v), want 0", intents, err)
		}
	})

	// 3. Competing single RemoveJob and bulk RemoveJobs on the same job cannot double-clean.
	t.Run("SingleAndBulkRace", func(t *testing.T) {
		a, part, _, _, cleanup := setup(t, "single_bulk")
		defer cleanup()

		var wg sync.WaitGroup
		wg.Add(2)
		go func() {
			defer wg.Done()
			_ = a.RemoveJob("dl-race")
		}()
		go func() {
			defer wg.Done()
			_ = a.RemoveJobs([]string{"dl-race"})
		}()
		wg.Wait()

		if _, err := a.store.GetJob(ctx, "dl-race"); err == nil {
			t.Fatal("DB row still exists after concurrent single+bulk remove")
		}
		if _, err := os.Stat(part); !os.IsNotExist(err) {
			t.Fatalf("part file still exists after concurrent single+bulk remove: err=%v", err)
		}
		if intents, err := a.store.ListCleanupIntents(ctx); err != nil || len(intents) != 0 {
			t.Fatalf("pending intents after concurrent single+bulk remove = %+v (err=%v), want 0", intents, err)
		}
	})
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
	pendID, err := platform.StablePathIdentity(partPending)
	if err != nil {
		t.Fatalf("StablePathIdentity(partPending) = %v", err)
	}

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
		{JobID: "j-pend", PartPath: partPending, PartIdentity: pendID, PartSize: infoPend.Size(), PartModTime: infoPend.ModTime().UTC().UnixNano()},
		{JobID: "j-gone", PartPath: partAlreadyGone, PartIdentity: "win:00000001:00000000:00000001", PartSize: 12, PartModTime: 12345},
		{JobID: "j-reuse", PartPath: partReplaced, PartIdentity: "win:00000001:00000000:00000002", PartSize: 5, PartModTime: 12345},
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
	mixID, err := platform.StablePathIdentity(partMix)
	if err != nil {
		t.Fatalf("StablePathIdentity(partMix) = %v", err)
	}
	if err := a2.store.CreateJob(ctx, &transfer.Job{
		ID: "j-dl-mix", Direction: transfer.DirectionDownload, State: transfer.StatePaused,
		AccountID: "acct-1", LocalPath: filepath.Join(dlDir, "mix.bin"), PartPath: partMix, LocalFileIdentity: mixID,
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

func TestCleanupMissingIdentityRefusesDeletion(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "legacy_neg1.db")
	dlDir := filepath.Join(dir, "downloads")
	if err := os.MkdirAll(dlDir, 0o755); err != nil {
		t.Fatal(err)
	}

	// 1. Legacy -1 intent must never delete unrelated bytes across restarts.
	unrelatedPath := filepath.Join(dlDir, "unrelated.bin.j-old.part")
	unrelatedContent := []byte("unrelated-user-bytes-must-survive")

	a1 := NewApp()
	a1.ctx = ctx
	a1.emit = func(context.Context, string, ...any) {}
	a1.protector = testSecrets{}
	if err := a1.initWithDBPath(ctx, dbPath); err != nil {
		t.Fatalf("initWithDBPath(1) = %v", err)
	}
	if err := a1.store.CommitRemovalWithIntents(ctx, nil, []checkpoint.CleanupIntent{
		{JobID: "j-old", PartPath: unrelatedPath, PartSize: -1, PartModTime: 0},
	}); err != nil {
		t.Fatal(err)
	}
	Shutdown(a1, ctx)

	// Create unrelated bytes at that path after the legacy -1 intent was stored.
	if err := os.WriteFile(unrelatedPath, unrelatedContent, 0o600); err != nil {
		t.Fatal(err)
	}

	// Restart twice: unrelated bytes must survive both restarts and intent remains pending.
	for restart := 1; restart <= 2; restart++ {
		ax := NewApp()
		ax.ctx = ctx
		ax.emit = func(context.Context, string, ...any) {}
		ax.protector = testSecrets{}
		if err := ax.initWithDBPath(ctx, dbPath); err != nil {
			t.Fatalf("initWithDBPath(restart=%d) = %v", restart, err)
		}
		got, err := os.ReadFile(unrelatedPath)
		if err != nil || string(got) != string(unrelatedContent) {
			Shutdown(ax, ctx)
			t.Fatalf("restart %d: unrelated bytes altered/deleted: err=%v data=%q", restart, err, got)
		}
		intents, err := ax.store.ListCleanupIntents(ctx)
		if err != nil || len(intents) != 1 || intents[0].JobID != "j-old" {
			Shutdown(ax, ctx)
			t.Fatalf("restart %d: pending intents = %+v (err=%v), want j-old", restart, intents, err)
		}
		Shutdown(ax, ctx)
	}

	// 2. Permission error during stat before commit must abort removal without deleting DB row.
	aPerm := NewApp()
	aPerm.ctx = ctx
	aPerm.emit = func(context.Context, string, ...any) {}
	aPerm.protector = testSecrets{}
	if err := aPerm.initWithDBPath(ctx, dbPath); err != nil {
		t.Fatalf("initWithDBPath(perm) = %v", err)
	}
	defer Shutdown(aPerm, ctx)

	now := time.Now().UTC()
	permPart := filepath.Join(dlDir, "perm.bin.j-perm.part")
	if err := aPerm.store.CreateJob(ctx, &transfer.Job{
		ID: "j-perm", Direction: transfer.DirectionDownload, State: transfer.StatePaused,
		AccountID: "acct-1", LocalPath: filepath.Join(dlDir, "perm.bin"), PartPath: permPart,
		OriginalName: "perm.bin", TotalBytes: 10, ChunkSize: 10, CreatedAt: now, UpdatedAt: now,
	}); err != nil {
		t.Fatal(err)
	}
	aPerm.statPart = func(string) (os.FileInfo, error) { return nil, os.ErrPermission }
	if err := aPerm.RemoveJobs([]string{"j-perm"}); err == nil {
		t.Fatal("RemoveJobs with stat permission error = nil, want error")
	}
	if _, err := aPerm.store.GetJob(ctx, "j-perm"); err != nil {
		t.Fatalf("j-perm row must remain in DB when stat fails before commit: %v", err)
	}
}

func TestCleanupSameSizeSameTimeDifferentFile(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "same_size_time.db")
	dlDir := filepath.Join(dir, "downloads")
	if err := os.MkdirAll(dlDir, 0o755); err != nil {
		t.Fatal(err)
	}

	fixedTime := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)

	// Helper to replace path with a brand-new file of identical size and timestamp.
	replaceSameSizeSameTime := func(path string, content []byte) {
		t.Helper()
		tmp := path + ".replacement"
		if err := os.WriteFile(tmp, content, 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(tmp, fixedTime, fixedTime); err != nil {
			t.Fatal(err)
		}
		if err := os.Remove(path); err != nil {
			t.Fatal(err)
		}
		if err := os.Rename(tmp, path); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(path, fixedTime, fixedTime); err != nil {
			t.Fatal(err)
		}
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

	// 1. Replace BEFORE intent creation (same size, same timestamp, different NTFS file ID).
	partBefore := platform.PartFilePath(filepath.Join(dlDir, "before.bin"), "j-before")
	if err := os.WriteFile(partBefore, []byte("AAAAAAAA"), 0o600); err != nil {
		t.Fatal(err)
	}
	_ = os.Chtimes(partBefore, fixedTime, fixedTime)
	origBeforeID, err := platform.StablePathIdentity(partBefore)
	if err != nil {
		t.Fatalf("StablePathIdentity(before) = %v", err)
	}
	if err := a.store.CreateJob(ctx, &transfer.Job{
		ID: "j-before", Direction: transfer.DirectionDownload, State: transfer.StatePaused,
		AccountID: "acct-1", LocalPath: filepath.Join(dlDir, "before.bin"), PartPath: partBefore,
		LocalFileIdentity: origBeforeID, OriginalName: "before.bin", TotalBytes: 8, ChunkSize: 8,
		CreatedAt: now, UpdatedAt: now,
	}); err != nil {
		t.Fatal(err)
	}
	replaceSameSizeSameTime(partBefore, []byte("BBBBBBBB"))

	if err := a.RemoveJobs([]string{"j-before"}); err == nil {
		t.Fatal("RemoveJobs on replaced same-size/same-time part = nil, want error")
	}
	if got, err := os.ReadFile(partBefore); err != nil || string(got) != "BBBBBBBB" {
		t.Fatalf("replacement before intent creation was altered/deleted: err=%v data=%q", err, got)
	}

	// 2. Replace BEFORE replay (intent already committed with orig ID, file replaced before restart).
	partReplay := platform.PartFilePath(filepath.Join(dlDir, "replay.bin"), "j-replay")
	if err := os.WriteFile(partReplay, []byte("CCCCCCCC"), 0o600); err != nil {
		t.Fatal(err)
	}
	_ = os.Chtimes(partReplay, fixedTime, fixedTime)
	origReplayID, err := platform.StablePathIdentity(partReplay)
	if err != nil {
		t.Fatalf("StablePathIdentity(replay) = %v", err)
	}
	if err := a.store.CommitRemovalWithIntents(ctx, nil, []checkpoint.CleanupIntent{
		{JobID: "j-replay", PartPath: partReplay, PartIdentity: origReplayID, PartSize: 8, PartModTime: fixedTime.UnixNano()},
	}); err != nil {
		t.Fatal(err)
	}
	replaceSameSizeSameTime(partReplay, []byte("DDDDDDDD"))

	// 3. Unchanged owned part is removed exactly once.
	partOwned := platform.PartFilePath(filepath.Join(dlDir, "owned.bin"), "j-owned")
	if err := os.WriteFile(partOwned, []byte("EEEEEEEE"), 0o600); err != nil {
		t.Fatal(err)
	}
	origOwnedID, err := platform.StablePathIdentity(partOwned)
	if err != nil {
		t.Fatalf("StablePathIdentity(owned) = %v", err)
	}
	if err := a.store.CreateJob(ctx, &transfer.Job{
		ID: "j-owned", Direction: transfer.DirectionDownload, State: transfer.StatePaused,
		AccountID: "acct-1", LocalPath: filepath.Join(dlDir, "owned.bin"), PartPath: partOwned,
		LocalFileIdentity: origOwnedID, OriginalName: "owned.bin", TotalBytes: 8, ChunkSize: 8,
		CreatedAt: now, UpdatedAt: now,
	}); err != nil {
		t.Fatal(err)
	}
	if err := a.RemoveJobs([]string{"j-owned"}); err != nil {
		t.Fatalf("RemoveJobs(unchanged owned part) = %v", err)
	}
	if _, err := os.Stat(partOwned); !os.IsNotExist(err) {
		t.Fatalf("unchanged owned part should be deleted, err=%v", err)
	}

	Shutdown(a, ctx)

	// Restart to replay j-replay intent: replacement DDDDDDDD must survive.
	a2 := NewApp()
	a2.ctx = ctx
	a2.emit = func(context.Context, string, ...any) {}
	a2.protector = testSecrets{}
	if err := a2.initWithDBPath(ctx, dbPath); err != nil {
		t.Fatalf("initWithDBPath(2) = %v", err)
	}
	defer Shutdown(a2, ctx)

	if got, err := os.ReadFile(partReplay); err != nil || string(got) != "DDDDDDDD" {
		t.Fatalf("replacement before replay was altered/deleted: err=%v data=%q", err, got)
	}
}

func TestCleanupReservationConflictOnStartup(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "startup_conflict.db")
	dlDir := filepath.Join(dir, "downloads")
	if err := os.MkdirAll(dlDir, 0o755); err != nil {
		t.Fatal(err)
	}

	target := filepath.Join(dlDir, "shared.bin")
	part := platform.PartFilePath(target, "job-paused")
	partBytes := []byte("paused-job-bytes-must-survive")
	if err := os.WriteFile(part, partBytes, 0o600); err != nil {
		t.Fatal(err)
	}
	partInfo, err := os.Stat(part)
	if err != nil {
		t.Fatal(err)
	}
	partID, err := platform.StablePathIdentity(part)
	if err != nil {
		t.Fatalf("StablePathIdentity() = %v", err)
	}

	a1 := NewApp()
	a1.ctx = ctx
	a1.emit = func(context.Context, string, ...any) {}
	a1.protector = testSecrets{}
	if err := a1.initWithDBPath(ctx, dbPath); err != nil {
		t.Fatalf("initWithDBPath(1) = %v", err)
	}
	now := time.Now().UTC()
	if err := a1.store.CreateJob(ctx, &transfer.Job{
		ID: "job-paused", Direction: transfer.DirectionDownload, State: transfer.StatePaused,
		AccountID: "acct-1", LocalPath: target, PartPath: part, LocalFileIdentity: partID,
		OriginalName: "shared.bin", TotalBytes: 100, ConfirmedOffset: int64(len(partBytes)), ChunkSize: 50,
		CreatedAt: now, UpdatedAt: now,
	}); err != nil {
		t.Fatal(err)
	}
	if err := a1.store.CommitRemovalWithIntents(ctx, nil, []checkpoint.CleanupIntent{
		{JobID: "intent-other", PartPath: part, PartIdentity: partID, PartSize: partInfo.Size(), PartModTime: partInfo.ModTime().UTC().UnixNano()},
	}); err != nil {
		t.Fatal(err)
	}
	Shutdown(a1, ctx)

	// Restart twice: bytes must survive, both job and intent must remain, and conflicting writer is blocked.
	for restart := 1; restart <= 2; restart++ {
		ax := NewApp()
		ax.ctx = ctx
		ax.emit = func(context.Context, string, ...any) {}
		ax.protector = testSecrets{}
		if err := ax.initWithDBPath(ctx, dbPath); err != nil {
			t.Fatalf("initWithDBPath(restart=%d) = %v", restart, err)
		}
		got, err := os.ReadFile(part)
		if err != nil || string(got) != string(partBytes) {
			Shutdown(ax, ctx)
			t.Fatalf("restart %d: part bytes altered/deleted: err=%v data=%q", restart, err, got)
		}
		if _, err := ax.store.GetJob(ctx, "job-paused"); err != nil {
			Shutdown(ax, ctx)
			t.Fatalf("restart %d: paused job missing: %v", restart, err)
		}
		intents, err := ax.store.ListCleanupIntents(ctx)
		if err != nil || len(intents) != 1 || intents[0].JobID != "intent-other" {
			Shutdown(ax, ctx)
			t.Fatalf("restart %d: intents = %+v (err=%v), want intent-other", restart, intents, err)
		}
		if err := ax.ResumeJob("job-paused"); err == nil {
			Shutdown(ax, ctx)
			t.Fatalf("restart %d: ResumeJob(job-paused) = nil, want conflict error", restart)
		}
		Shutdown(ax, ctx)
	}
}

func TestCleanupIntentUpdateFailure(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "intent_update_fail.db")
	dlDir := filepath.Join(dir, "downloads")
	if err := os.MkdirAll(dlDir, 0o755); err != nil {
		t.Fatal(err)
	}

	a := NewApp()
	a.ctx = ctx
	a.emit = func(context.Context, string, ...any) {}
	a.protector = testSecrets{}
	if err := a.initWithDBPath(ctx, dbPath); err != nil {
		t.Fatalf("initWithDBPath() = %v", err)
	}

	encURI, err := a.protector.Protect([]byte("https://example.invalid/upload/secret-session-uri"))
	if err != nil {
		t.Fatal(err)
	}

	// 1. Unavailable driveCli must preserve EncryptedSessionURI and return error.
	if err := a.store.CommitRemovalWithIntents(ctx, nil, []checkpoint.CleanupIntent{
		{JobID: "j-nil-cli", EncryptedSessionURI: encURI, PartSize: -1},
	}); err != nil {
		t.Fatal(err)
	}
	origCli := a.driveCli
	a.driveCli = nil
	intents, _ := a.store.ListCleanupIntents(ctx)
	if err := a.processCleanupIntents(ctx, intents); err == nil {
		t.Fatal("processCleanupIntents(nil driveCli) = nil, want error")
	}
	afterNil, _ := a.store.ListCleanupIntents(ctx)
	if len(afterNil) != 1 || len(afterNil[0].EncryptedSessionURI) == 0 {
		t.Fatalf("EncryptedSessionURI must be preserved when driveCli is nil: %+v", afterNil)
	}

	// ClearLocalData must be blocked while unresolved cleanup intents exist.
	if err := a.ClearLocalData(); err == nil {
		t.Fatal("ClearLocalData() with pending cleanup intents = nil, want error")
	}

	// 2. Failed UpdateCleanupIntent must be propagated along with remote abort error.
	failSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "boom", http.StatusInternalServerError)
	}))
	defer failSrv.Close()
	a.driveCli = origCli
	a.driveCli.BaseURL = failSrv.URL

	rawDB, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := rawDB.ExecContext(ctx, `CREATE TRIGGER fail_intent_update BEFORE UPDATE ON cleanup_intents BEGIN SELECT RAISE(ABORT, 'injected update fail'); END;`); err != nil {
		_ = rawDB.Close()
		t.Fatal(err)
	}
	updErr := a.processCleanupIntents(ctx, afterNil)
	_, _ = rawDB.ExecContext(ctx, `DROP TRIGGER fail_intent_update;`)
	if updErr == nil {
		_ = rawDB.Close()
		t.Fatal("expected joined remote abort + update persistence error")
	}
	_ = a.store.DeleteCleanupIntent(ctx, "j-nil-cli")

	// 3. Failed DeleteCleanupIntent after successful file deletion must retain ownership & replay safely on restart.
	partPath := platform.PartFilePath(filepath.Join(dlDir, "ack.bin"), "j-ack")
	if err := os.WriteFile(partPath, []byte("ack-data"), 0o600); err != nil {
		_ = rawDB.Close()
		t.Fatal(err)
	}
	partInfo, _ := os.Stat(partPath)
	partID, err := platform.StablePathIdentity(partPath)
	if err != nil {
		_ = rawDB.Close()
		t.Fatal(err)
	}
	if err := a.paths.ReserveDownload("j-ack", "", partPath); err != nil {
		_ = rawDB.Close()
		t.Fatal(err)
	}
	if err := a.store.CommitRemovalWithIntents(ctx, nil, []checkpoint.CleanupIntent{
		{JobID: "j-ack", PartPath: partPath, PartIdentity: partID, PartSize: partInfo.Size(), PartModTime: partInfo.ModTime().UTC().UnixNano()},
	}); err != nil {
		_ = rawDB.Close()
		t.Fatal(err)
	}
	if _, err := rawDB.ExecContext(ctx, `CREATE TRIGGER fail_intent_delete BEFORE DELETE ON cleanup_intents BEGIN SELECT RAISE(ABORT, 'injected delete fail'); END;`); err != nil {
		_ = rawDB.Close()
		t.Fatal(err)
	}
	ackIntents, _ := a.store.ListCleanupIntents(ctx)
	delErr := a.processCleanupIntents(ctx, ackIntents)
	_, _ = rawDB.ExecContext(ctx, `DROP TRIGGER fail_intent_delete;`)
	_ = rawDB.Close()
	if delErr == nil {
		t.Fatal("expected error when DeleteCleanupIntent fails")
	}
	if _, err := os.Stat(partPath); !os.IsNotExist(err) {
		t.Fatalf("part file should already be deleted: err=%v", err)
	}
	if !a.paths.IsTargetReserved(partPath) {
		t.Fatal("path ownership must remain held until DeleteCleanupIntent succeeds")
	}
	Shutdown(a, ctx)

	// Restart: replaying j-ack after file deletion must succeed idempotently and clear the intent.
	a2 := NewApp()
	a2.ctx = ctx
	a2.emit = func(context.Context, string, ...any) {}
	a2.protector = testSecrets{}
	if err := a2.initWithDBPath(ctx, dbPath); err != nil {
		t.Fatalf("initWithDBPath(2) = %v", err)
	}
	defer Shutdown(a2, ctx)
	rem, err := a2.store.ListCleanupIntents(ctx)
	if err != nil || len(rem) != 0 {
		t.Fatalf("remaining intents after restart replay = %+v (err=%v), want 0", rem, err)
	}
}

func TestRemovalGetJobDatabaseFailure(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "lookup_fail.db")

	a := NewApp()
	a.ctx = ctx
	a.emit = func(context.Context, string, ...any) {}
	a.protector = testSecrets{}
	if err := a.initWithDBPath(ctx, dbPath); err != nil {
		t.Fatalf("initWithDBPath() = %v", err)
	}
	defer Shutdown(a, ctx)

	now := time.Now().UTC()
	for _, id := range []transfer.JobID{"A", "B", "C"} {
		if err := a.store.CreateJob(ctx, &transfer.Job{
			ID: id, Direction: transfer.DirectionUpload, State: transfer.StatePaused,
			AccountID: "acct-1", LocalPath: filepath.Join(dir, string(id)+".bin"),
			OriginalName: string(id) + ".bin", TotalBytes: 10, ChunkSize: 10,
			CreatedAt: now, UpdatedAt: now,
		}); err != nil {
			t.Fatal(err)
		}
	}

	// 1. Fail lookup for B in [A, B, C]: entire RemoveJobs must abort with zero eviction in DB or Manager.
	a.getJobLookup = func(c context.Context, id transfer.JobID) (*transfer.Job, error) {
		if id == "B" {
			return nil, os.ErrInvalid
		}
		return a.store.GetJob(c, id)
	}
	if err := a.RemoveJobs([]string{"A", "B", "C"}); err == nil {
		t.Fatal("RemoveJobs([A,B,C]) with DB failure on B = nil, want error")
	}
	a.getJobLookup = nil

	for _, id := range []transfer.JobID{"A", "B", "C"} {
		if _, err := a.store.GetJob(ctx, id); err != nil {
			t.Fatalf("job %s missing from DB after aborted batch: %v", id, err)
		}
		if _, ok := a.manager.GetJob(id); !ok {
			t.Fatalf("job %s missing from Manager cache after aborted batch", id)
		}
	}

	// 2. Stale/missing IDs + duplicate IDs + Completed in CancelJobs, plus post-cancel lookup failure.
	if err := a.store.CreateJob(ctx, &transfer.Job{
		ID: "DONE", Direction: transfer.DirectionDownload, State: transfer.StateCompleted,
		AccountID: "acct-1", LocalPath: filepath.Join(dir, "done.bin"),
		OriginalName: "done.bin", TotalBytes: 10, ConfirmedOffset: 10, ChunkSize: 10,
		CreatedAt: now, UpdatedAt: now,
	}); err != nil {
		t.Fatal(err)
	}
	a.getJobLookup = func(c context.Context, id transfer.JobID) (*transfer.Job, error) {
		if id == "A" {
			return nil, os.ErrPermission
		}
		return a.store.GetJob(c, id)
	}
	if err := a.CancelJobs([]string{"STALE", "DONE", "A", "A"}); err == nil {
		t.Fatal("CancelJobs with post-cancel lookup failure on A = nil, want error")
	}
	a.getJobLookup = nil
	if done, err := a.store.GetJob(ctx, "DONE"); err != nil || done.State != transfer.StateCompleted {
		t.Fatalf("DONE job state = %+v (err=%v), want Completed preserved", done, err)
	}
	if jobA, err := a.store.GetJob(ctx, "A"); err != nil || jobA.State != transfer.StateCancelled {
		t.Fatalf("A job state = %+v (err=%v), want Cancelled", jobA, err)
	}
}
