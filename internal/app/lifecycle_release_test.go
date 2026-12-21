package app

import (
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/KnightChaser/gdtm/internal/platform"
	"github.com/KnightChaser/gdtm/internal/transfer"
)

func TestBulkRemoveReleasesPaths(t *testing.T) {
	ctx := context.Background()

	// 1. Paused download + replace consent removed -> immediately reservable again, no stale replace consent.
	t.Run("PausedDownloadAndReplaceConsent", func(t *testing.T) {
		dir := t.TempDir()
		dbPath := filepath.Join(dir, "dl.db")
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
		defer Shutdown(a, ctx)

		cand, err := a.paths.ReserveNewDownload("dl-paused", dlDir, "movie.mp4", false)
		if err != nil {
			t.Fatal(err)
		}
		a.mu.Lock()
		a.replaceJobs = map[transfer.JobID]replaceConsent{"dl-paused": {}}
		a.mu.Unlock()
		now := time.Now().UTC()
		if err := a.store.CreateJob(ctx, &transfer.Job{
			ID: "dl-paused", Direction: transfer.DirectionDownload, State: transfer.StatePaused,
			AccountID: "acct-1", LocalPath: cand.TargetPath, PartPath: cand.PartPath,
			OriginalName: "movie.mp4", TotalBytes: 100, ChunkSize: 50, CreatedAt: now, UpdatedAt: now,
		}); err != nil {
			t.Fatal(err)
		}

		if err := a.RemoveJobs([]string{"dl-paused"}); err != nil {
			t.Fatalf("RemoveJobs() = %v", err)
		}
		a.mu.Lock()
		_, staleReplace := a.replaceJobs["dl-paused"]
		a.mu.Unlock()
		if staleReplace {
			t.Fatal("replaceJobs consent was not evicted on bulk remove")
		}
		if _, err := a.paths.ReserveNewDownload("dl-new", dlDir, "movie.mp4", false); err != nil {
			t.Fatalf("expected immediate re-reservation of movie.mp4, got %v", err)
		}
	})

	// 2. Paused upload source removed -> immediately reservable as download target.
	t.Run("UploadSourceReleased", func(t *testing.T) {
		dir := t.TempDir()
		dbPath := filepath.Join(dir, "up.db")
		srcPath := filepath.Join(dir, "photo.jpg")
		if err := os.WriteFile(srcPath, []byte("img"), 0o600); err != nil {
			t.Fatal(err)
		}

		a := NewApp()
		a.ctx = ctx
		a.emit = func(context.Context, string, ...any) {}
		a.protector = testSecrets{}
		if err := a.initWithDBPath(ctx, dbPath); err != nil {
			t.Fatal(err)
		}
		defer Shutdown(a, ctx)

		if err := a.paths.ReserveUpload("up-1", srcPath); err != nil {
			t.Fatal(err)
		}
		now := time.Now().UTC()
		if err := a.store.CreateJob(ctx, &transfer.Job{
			ID: "up-1", Direction: transfer.DirectionUpload, State: transfer.StatePaused,
			AccountID: "acct-1", LocalPath: srcPath, OriginalName: "photo.jpg",
			TotalBytes: 3, ChunkSize: 3, CreatedAt: now, UpdatedAt: now,
		}); err != nil {
			t.Fatal(err)
		}
		if err := a.RemoveJobs([]string{"up-1"}); err != nil {
			t.Fatalf("RemoveJobs(upload) = %v", err)
		}
		if _, err := a.paths.ReserveNewDownload("dl-photo", dir, "photo.jpg", false); err != nil {
			t.Fatalf("ReserveNewDownload after upload removal = %v", err)
		}
	})

	// 3. Disabled UI sink (a.ctx == nil): completion still records lifetime stats and releases paths + replaceJobs.
	t.Run("DisabledSinkStillUpdatesStatsAndReleases", func(t *testing.T) {
		dir := t.TempDir()
		dbPath := filepath.Join(dir, "disabled_sink.db")
		dlDir := filepath.Join(dir, "downloads")
		if err := os.MkdirAll(dlDir, 0o755); err != nil {
			t.Fatal(err)
		}

		a := NewApp()
		a.ctx = nil // UI event delivery disabled
		a.emit = nil
		a.protector = testSecrets{}
		if err := a.initWithDBPath(ctx, dbPath); err != nil {
			t.Fatal(err)
		}
		defer Shutdown(a, ctx)

		doneCh := make(chan struct{}, 1)
		a.manager.Shutdown()
		a.manager = transfer.NewPersistentManager(a.store, nil, func(ctx context.Context, j *transfer.Job, _ func(int64)) error {
			if err := a.store.UpdateJobState(ctx, j.ID, transfer.StateTransferring, "", ""); err != nil {
				return err
			}
			if err := a.store.UpdateJobState(ctx, j.ID, transfer.StateVerifying, "", ""); err != nil {
				return err
			}
			return a.store.UpdateJobState(ctx, j.ID, transfer.StateCompleted, "", "")
		}, a.publishTransfer)
		a.manager.SetOnTerminal(func(j transfer.Job) {
			a.handleJobTerminal(j)
			// Invoking a manager/app command inside callback must not deadlock.
			_, _ = a.ListJobs()
			doneCh <- struct{}{}
		})

		cand, err := a.paths.ReserveNewDownload("dl-done", dlDir, "done.bin", false)
		if err != nil {
			t.Fatal(err)
		}
		a.mu.Lock()
		a.replaceJobs = map[transfer.JobID]replaceConsent{"dl-done": {}}
		a.mu.Unlock()
		now := time.Now().UTC()
		job := &transfer.Job{
			ID: "dl-done", Direction: transfer.DirectionDownload, State: transfer.StateQueued,
			AccountID: "acct-1", LocalPath: cand.TargetPath, PartPath: cand.PartPath,
			OriginalName: "done.bin", TotalBytes: 1234, ChunkSize: 1234, CreatedAt: now, UpdatedAt: now,
		}
		if err := a.manager.EnqueueWithCommit(job, func() error {
			return a.store.CreateJob(ctx, job)
		}); err != nil {
			t.Fatal(err)
		}

		select {
		case <-doneCh:
		case <-time.After(3 * time.Second):
			t.Fatal("timed out waiting for completion callback")
		}

		if a.paths.IsTargetReserved(cand.TargetPath) {
			t.Fatal("path reservation leaked when UI sink is disabled")
		}
		a.mu.Lock()
		_, stale := a.replaceJobs["dl-done"]
		a.mu.Unlock()
		if stale {
			t.Fatal("replaceJobs leaked when UI sink is disabled")
		}
		a.mu.Lock()
		stats := a.stats
		a.mu.Unlock()
		if stats.DownloadedBytes != 1234 || stats.DownloadedFiles != 1 {
			t.Fatalf("lifetime stats not updated with disabled sink: %+v", stats)
		}
	})

	// 4. Delayed sink + missing row + new owner: delayed old-owner snapshot cannot release new owner.
	t.Run("DelayedSinkAndMissingRowCannotReleaseNewOwner", func(t *testing.T) {
		dir := t.TempDir()
		dbPath := filepath.Join(dir, "delayed_sink.db")
		dlDir := filepath.Join(dir, "downloads")
		if err := os.MkdirAll(dlDir, 0o755); err != nil {
			t.Fatal(err)
		}

		a := NewApp()
		a.ctx = ctx
		a.emit = func(context.Context, string, ...any) {}
		a.protector = testSecrets{}
		if err := a.initWithDBPath(ctx, dbPath); err != nil {
			t.Fatal(err)
		}
		defer Shutdown(a, ctx)

		cand1, err := a.paths.ReserveNewDownload("old-owner", dlDir, "shared.bin", false)
		if err != nil {
			t.Fatal(err)
		}
		now := time.Now().UTC()
		if err := a.store.CreateJob(ctx, &transfer.Job{
			ID: "old-owner", Direction: transfer.DirectionDownload, State: transfer.StatePaused,
			AccountID: "acct-1", LocalPath: cand1.TargetPath, PartPath: cand1.PartPath,
			OriginalName: "shared.bin", TotalBytes: 10, ChunkSize: 10, CreatedAt: now, UpdatedAt: now,
		}); err != nil {
			t.Fatal(err)
		}
		if err := a.RemoveJobs([]string{"old-owner"}); err != nil {
			t.Fatal(err)
		}

		// New owner immediately reserves the same target.
		cand2, err := a.paths.ReserveNewDownload("new-owner", dlDir, "shared.bin", false)
		if err != nil {
			t.Fatalf("new owner failed to reserve shared.bin: %v", err)
		}
		// Simulate a delayed terminal snapshot for old-owner (whose DB row is already gone).
		a.publishTransfer(transfer.TelemetrySnapshot{
			JobID: "old-owner", State: transfer.StateCancelled, TotalBytes: 10, Timestamp: time.Now(),
		})
		// Delayed callback for old-owner must NOT release new-owner's reservation.
		a.releaseJobOwnership("old-owner")
		if !a.paths.IsTargetReserved(cand2.TargetPath) || a.paths.OwnerOf(cand2.TargetPath) != "new-owner" {
			t.Fatalf("new-owner reservation was clobbered by old-owner release")
		}
	})

	// 5. Failed removal (DB rollback) preserves path reservation and replaceJobs.
	t.Run("FailedRemovalPreservesReservations", func(t *testing.T) {
		dir := t.TempDir()
		dbPath := filepath.Join(dir, "fail_remove.db")
		dlDir := filepath.Join(dir, "downloads")
		if err := os.MkdirAll(dlDir, 0o755); err != nil {
			t.Fatal(err)
		}

		a := NewApp()
		a.ctx = ctx
		a.emit = func(context.Context, string, ...any) {}
		a.protector = testSecrets{}
		if err := a.initWithDBPath(ctx, dbPath); err != nil {
			t.Fatal(err)
		}
		defer Shutdown(a, ctx)

		target := filepath.Join(dlDir, "keep.bin")
		part := platform.PartFilePath(target, "j-keep")
		if err := a.paths.ReserveDownload("j-keep", target, part); err != nil {
			t.Fatal(err)
		}
		a.mu.Lock()
		a.replaceJobs = map[transfer.JobID]replaceConsent{"j-keep": {TargetPath: target}}
		a.mu.Unlock()
		now := time.Now().UTC()
		if err := a.store.CreateJob(ctx, &transfer.Job{
			ID: "j-keep", Direction: transfer.DirectionDownload, State: transfer.StatePaused,
			AccountID: "acct-1", LocalPath: target, PartPath: part,
			OriginalName: "keep.bin", TotalBytes: 10, ChunkSize: 10, CreatedAt: now, UpdatedAt: now,
		}); err != nil {
			t.Fatal(err)
		}

		rawDB, err := sql.Open("sqlite", dbPath)
		if err != nil {
			t.Fatal(err)
		}
		_, err = rawDB.ExecContext(ctx, `CREATE TRIGGER fail_del_keep BEFORE DELETE ON jobs BEGIN SELECT RAISE(ABORT, 'rollback'); END;`)
		if err != nil {
			_ = rawDB.Close()
			t.Fatal(err)
		}
		remErr := a.RemoveJobs([]string{"j-keep"})
		_, _ = rawDB.ExecContext(ctx, `DROP TRIGGER fail_del_keep;`)
		_ = rawDB.Close()

		if remErr == nil {
			t.Fatal("RemoveJobs() = nil on injected rollback, want error")
		}
		if !a.paths.IsTargetReserved(target) {
			t.Fatal("target reservation was lost on failed removal")
		}
		a.mu.Lock()
		_, keptReplace := a.replaceJobs["j-keep"]
		a.mu.Unlock()
		if !keptReplace {
			t.Fatal("replaceJobs consent was lost on failed removal")
		}
	})
}
