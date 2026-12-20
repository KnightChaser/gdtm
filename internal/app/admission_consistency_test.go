package app

import (
	"context"
	"database/sql"
	"encoding/json"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/KnightChaser/gdtm/internal/auth"
	"github.com/KnightChaser/gdtm/internal/transfer"
)

func TestAdmissionFailureDurableConsistency(t *testing.T) {
	ctx := context.Background()

	// 1. One-shot Preparing write failure: durably persists FailedRecoverable in SQLite and manager,
	//    never invokes runner, and succeeds after retry once DB recovers.
	t.Run("OneShotPreparingFailure", func(t *testing.T) {
		dir := t.TempDir()
		dbPath := filepath.Join(dir, "oneshot.db")
		srcPath := filepath.Join(dir, "file.bin")
		if err := os.WriteFile(srcPath, []byte("hello"), 0o600); err != nil {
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

		var runs atomic.Int32
		doneCh := make(chan struct{}, 1)
		a.manager.Shutdown()
		a.manager = transfer.NewPersistentManager(a.store, a.authSvc.ValidateAccount, func(ctx context.Context, j *transfer.Job, _ func(int64)) error {
			runs.Add(1)
			err := a.store.UpdateJobState(ctx, j.ID, transfer.StateCompleted, "", "")
			doneCh <- struct{}{}
			return err
		}, a.publishTransfer)

		acctJSON, _ := json.Marshal(&auth.Account{ID: "acct-1", DisplayEmail: "user@example.com"})
		tokJSON, _ := json.Marshal(&auth.Token{AccessToken: "tok", RefreshToken: "ref", Expiry: time.Now().Add(time.Hour)})
		_ = a.store.SaveSecret(ctx, "oauth_account", acctJSON)
		_ = a.store.SaveSecret(ctx, "oauth_token", tokJSON)

		rawDB, err := sql.Open("sqlite", dbPath)
		if err != nil {
			t.Fatal(err)
		}
		defer rawDB.Close()
		if _, err := rawDB.ExecContext(ctx, `CREATE TRIGGER fail_preparing BEFORE UPDATE OF state ON jobs WHEN NEW.state = 'Preparing' BEGIN SELECT RAISE(ABORT, 'injected preparing failure'); END;`); err != nil {
			t.Fatal(err)
		}

		v, err := a.EnqueueUpload(srcPath, "root")
		if err != nil {
			t.Fatalf("EnqueueUpload() = %v", err)
		}

		deadline := time.Now().Add(3 * time.Second)
		for time.Now().Before(deadline) {
			j, _ := a.store.GetJob(ctx, transfer.JobID(v.ID))
			if j != nil && j.State == transfer.StateFailedRecoverable {
				break
			}
			time.Sleep(10 * time.Millisecond)
		}
		j, err := a.store.GetJob(ctx, transfer.JobID(v.ID))
		if err != nil || j.State != transfer.StateFailedRecoverable {
			t.Fatalf("DB job state = %+v (err=%v), want FailedRecoverable", j, err)
		}
		if runs.Load() != 0 {
			t.Fatalf("runner calls = %d, want 0 on failed admission", runs.Load())
		}
		if a.manager.HasRunnable() {
			t.Fatal("HasRunnable() = true after durable FailedRecoverable, want false")
		}
		views, err := a.ListJobs()
		if err != nil || len(views) != 1 || views[0].State != string(transfer.StateFailedRecoverable) {
			t.Fatalf("ListJobs() = %+v (err=%v), want 1 FailedRecoverable", views, err)
		}

		// Drop fault and retry: job must now run and complete.
		if _, err := rawDB.ExecContext(ctx, `DROP TRIGGER fail_preparing;`); err != nil {
			t.Fatal(err)
		}
		if err := a.ResumeJob(v.ID); err != nil {
			t.Fatalf("ResumeJob() after recovery = %v", err)
		}
		select {
		case <-doneCh:
		case <-time.After(3 * time.Second):
			t.Fatal("timed out waiting for resumed job to complete")
		}
		if runs.Load() != 1 {
			t.Fatalf("runner calls after retry = %d, want 1", runs.Load())
		}
	})

	// 2. Persistent storage failure: preserves Queued state & queue order, halts automatic redispatch
	//    without spinning, surfaces AdmissionError(), and recovers once DB writes succeed again.
	t.Run("PersistentStorageFailure", func(t *testing.T) {
		dir := t.TempDir()
		dbPath := filepath.Join(dir, "persistent.db")
		srcPath := filepath.Join(dir, "file2.bin")
		if err := os.WriteFile(srcPath, []byte("world"), 0o600); err != nil {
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

		var runs atomic.Int32
		doneCh := make(chan struct{}, 1)
		a.manager.Shutdown()
		a.manager = transfer.NewPersistentManager(a.store, a.authSvc.ValidateAccount, func(ctx context.Context, j *transfer.Job, _ func(int64)) error {
			runs.Add(1)
			err := a.store.UpdateJobState(ctx, j.ID, transfer.StateCompleted, "", "")
			doneCh <- struct{}{}
			return err
		}, a.publishTransfer)

		acctJSON, _ := json.Marshal(&auth.Account{ID: "acct-1", DisplayEmail: "user@example.com"})
		tokJSON, _ := json.Marshal(&auth.Token{AccessToken: "tok", RefreshToken: "ref", Expiry: time.Now().Add(time.Hour)})
		_ = a.store.SaveSecret(ctx, "oauth_account", acctJSON)
		_ = a.store.SaveSecret(ctx, "oauth_token", tokJSON)

		rawDB, err := sql.Open("sqlite", dbPath)
		if err != nil {
			t.Fatal(err)
		}
		defer rawDB.Close()
		if _, err := rawDB.ExecContext(ctx, `CREATE TRIGGER fail_all_updates BEFORE UPDATE ON jobs BEGIN SELECT RAISE(ABORT, 'disk readonly'); END;`); err != nil {
			t.Fatal(err)
		}

		v, err := a.EnqueueUpload(srcPath, "root")
		if err != nil {
			t.Fatalf("EnqueueUpload() = %v", err)
		}

		deadline := time.Now().Add(3 * time.Second)
		for time.Now().Before(deadline) {
			if a.manager.AdmissionError() != nil {
				break
			}
			time.Sleep(10 * time.Millisecond)
		}
		if a.manager.AdmissionError() == nil {
			t.Fatal("expected AdmissionError() != nil on persistent storage failure")
		}
		j, err := a.store.GetJob(ctx, transfer.JobID(v.ID))
		if err != nil || j.State != transfer.StateQueued {
			t.Fatalf("DB job state = %+v (err=%v), want Queued preserved", j, err)
		}
		if runs.Load() != 0 {
			t.Fatalf("runner calls = %d, want 0", runs.Load())
		}
		if !a.manager.HasRunnable() {
			t.Fatal("HasRunnable() = false, want true (queue preserved)")
		}

		// Drop fault and re-signal dispatch via SetConcurrency: preserved queue must drain and complete.
		if _, err := rawDB.ExecContext(ctx, `DROP TRIGGER fail_all_updates;`); err != nil {
			t.Fatal(err)
		}
		a.manager.SetConcurrency(1, 4<<20)
		select {
		case <-doneCh:
		case <-time.After(3 * time.Second):
			t.Fatal("timed out waiting for preserved queue to complete after DB recovery")
		}
		if a.manager.AdmissionError() != nil {
			t.Fatalf("AdmissionError() after recovery = %v, want nil", a.manager.AdmissionError())
		}
		if runs.Load() != 1 {
			t.Fatalf("runner calls after recovery = %d, want 1", runs.Load())
		}
	})
}
