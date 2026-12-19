package checkpoint

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/KnightChaser/gdtm/internal/platform"
	"github.com/KnightChaser/gdtm/internal/transfer"
)

func openTestStore(t *testing.T) (*SQLiteStore, string) {
	t.Helper()
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "gdtm.db")
	store, err := Open(ctx, dbPath)
	if err != nil {
		t.Fatalf("Open() error = %v", err)
	}
	if err := store.Migrate(ctx); err != nil {
		_ = store.Close()
		t.Fatalf("Migrate() error = %v", err)
	}
	t.Cleanup(func() {
		_ = store.Close()
	})
	return store, dbPath
}

func TestLargeOffsetsRoundTrip(t *testing.T) {
	ctx := context.Background()
	store, _ := openTestStore(t)

	const threeHundredGiB int64 = 322_122_547_200
	const fiveTiB int64 = 5 * 1024 * 1024 * 1024 * 1024
	const chunk64MiB int64 = 64 * 1024 * 1024

	now := time.Now().UTC().Truncate(time.Millisecond)
	job := &transfer.Job{
		ID:              "job-5tib",
		Direction:       transfer.DirectionUpload,
		AccountID:       "acct-1",
		LocalPath:       `D:\Backups\huge.img`,
		OriginalName:    "huge.img",
		TotalBytes:      fiveTiB,
		ChunkSize:       chunk64MiB,
		ConfirmedOffset: threeHundredGiB,
		State:           transfer.StatePaused,
		CreatedAt:       now,
		UpdatedAt:       now,
	}

	if err := store.CreateJob(ctx, job); err != nil {
		t.Fatalf("CreateJob() error = %v", err)
	}

	got, err := store.GetJob(ctx, job.ID)
	if err != nil {
		t.Fatalf("GetJob() error = %v", err)
	}
	if got.TotalBytes != fiveTiB {
		t.Fatalf("TotalBytes = %d, want %d", got.TotalBytes, fiveTiB)
	}
	if got.ConfirmedOffset != threeHundredGiB {
		t.Fatalf("ConfirmedOffset = %d, want %d", got.ConfirmedOffset, threeHundredGiB)
	}
}

func TestInvalidTransitionRejectedAndUnchanged(t *testing.T) {
	ctx := context.Background()
	store, _ := openTestStore(t)

	now := time.Now().UTC()
	job := &transfer.Job{
		ID:           "job-state",
		Direction:    transfer.DirectionDownload,
		AccountID:    "acct-1",
		LocalPath:    `D:\Downloads\file.bin`,
		OriginalName: "file.bin",
		TotalBytes:   1024,
		ChunkSize:    256,
		State:        transfer.StateQueued,
		CreatedAt:    now,
		UpdatedAt:    now,
	}
	if err := store.CreateJob(ctx, job); err != nil {
		t.Fatalf("CreateJob() error = %v", err)
	}

	err := store.UpdateJobState(ctx, job.ID, transfer.StateCompleted, "", "")
	if !errors.Is(err, transfer.ErrInvalidTransition) {
		t.Fatalf("UpdateJobState() error = %v, want ErrInvalidTransition", err)
	}

	got, err := store.GetJob(ctx, job.ID)
	if err != nil {
		t.Fatalf("GetJob() error = %v", err)
	}
	if got.State != transfer.StateQueued {
		t.Fatalf("State = %s, want %s", got.State, transfer.StateQueued)
	}
}

func TestTransactionRollback(t *testing.T) {
	ctx := context.Background()
	store, _ := openTestStore(t)

	sentinelErr := errors.New("forced rollback")
	err := store.WithTx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `INSERT INTO preferences (key, value, updated_at) VALUES ('theme', 'dark', 1);`); err != nil {
			return err
		}
		return sentinelErr
	})
	if !errors.Is(err, sentinelErr) {
		t.Fatalf("WithTx() error = %v, want sentinelErr", err)
	}

	if _, err := store.GetPreference(ctx, "theme"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("expected preference to be rolled back, got err = %v", err)
	}
}

func TestRecoverInterruptedJobs(t *testing.T) {
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "recover.db")

	store, err := Open(ctx, dbPath)
	if err != nil {
		t.Fatalf("Open() error = %v", err)
	}
	if err := store.Migrate(ctx); err != nil {
		t.Fatalf("Migrate() error = %v", err)
	}

	now := time.Now().UTC()
	j1 := &transfer.Job{
		ID:                  "job-active",
		Direction:           transfer.DirectionUpload,
		AccountID:           "acct-1",
		LocalPath:           `D:\Backups\a.img`,
		OriginalName:        "a.img",
		TotalBytes:          1000,
		ChunkSize:           256,
		ConfirmedOffset:     512,
		EncryptedSessionURI: []byte("opaque-ciphertext"),
		State:               transfer.StateTransferring,
		CreatedAt:           now,
		UpdatedAt:           now,
	}
	j2 := &transfer.Job{
		ID:           "job-done",
		Direction:    transfer.DirectionDownload,
		AccountID:    "acct-1",
		LocalPath:    `D:\Backups\b.img`,
		OriginalName: "b.img",
		TotalBytes:   1000,
		ChunkSize:    256,
		State:        transfer.StateCompleted,
		CreatedAt:    now,
		UpdatedAt:    now,
	}
	if err := store.CreateJob(ctx, j1); err != nil {
		t.Fatalf("CreateJob(j1) error = %v", err)
	}
	if err := store.CreateJob(ctx, j2); err != nil {
		t.Fatalf("CreateJob(j2) error = %v", err)
	}
	_ = store.Close()

	// Reopen after simulated crash.
	reopened, err := Open(ctx, dbPath)
	if err != nil {
		t.Fatalf("reopen Open() error = %v", err)
	}
	defer reopened.Close()

	recovered, err := reopened.RecoverInterruptedJobs(ctx)
	if err != nil {
		t.Fatalf("RecoverInterruptedJobs() error = %v", err)
	}
	if recovered != 1 {
		t.Fatalf("recovered = %d, want 1", recovered)
	}

	got1, err := reopened.GetJob(ctx, j1.ID)
	if err != nil {
		t.Fatalf("GetJob(j1) error = %v", err)
	}
	if got1.State != transfer.StatePaused || got1.ConfirmedOffset != 512 {
		t.Fatalf("j1 = (%s, %d), want (Paused, 512)", got1.State, got1.ConfirmedOffset)
	}

	got2, err := reopened.GetJob(ctx, j2.ID)
	if err != nil {
		t.Fatalf("GetJob(j2) error = %v", err)
	}
	if got2.State != transfer.StateCompleted {
		t.Fatalf("j2.State = %s, want Completed", got2.State)
	}
}

func TestNoPlaintextSecretsInDBFile(t *testing.T) {
	ctx := context.Background()
	store, dbPath := openTestStore(t)

	protector := platform.NewDPAPIProtector()
	plaintextSecret := "super-secret-oauth-refresh-token-12345"
	ciphertext, err := protector.Protect([]byte(plaintextSecret))
	if err != nil {
		t.Fatalf("Protect() error = %v", err)
	}

	if err := store.SaveSecret(ctx, "oauth_token", ciphertext); err != nil {
		t.Fatalf("SaveSecret() error = %v", err)
	}
	_ = store.Close()

	rawDB, err := os.ReadFile(dbPath)
	if err != nil {
		t.Fatalf("ReadFile(dbPath) error = %v", err)
	}
	if bytes.Contains(rawDB, []byte(plaintextSecret)) {
		t.Fatal("raw SQLite DB file must not contain plaintext secret")
	}
}

func TestCorruptAndUnavailableDB(t *testing.T) {
	ctx := context.Background()
	corruptPath := filepath.Join(t.TempDir(), "corrupt.db")
	garbage := []byte("not-a-valid-sqlite-database-file-0123456789")
	if err := os.WriteFile(corruptPath, garbage, 0o600); err != nil {
		t.Fatalf("WriteFile() error = %v", err)
	}

	if _, err := Open(ctx, corruptPath); !errors.Is(err, ErrCorruptDB) {
		t.Fatalf("Open(corrupt) error = %v, want ErrCorruptDB", err)
	}

	after, err := os.ReadFile(corruptPath)
	if err != nil {
		t.Fatalf("ReadFile(corrupt) error = %v", err)
	}
	if !bytes.Equal(after, garbage) {
		t.Fatal("corrupt DB file must not be modified or destroyed on failed Open")
	}

	missingDirDB := filepath.Join(t.TempDir(), "does-not-exist", "gdtm.db")
	if _, err := Open(ctx, missingDirDB); err == nil {
		t.Fatal("expected Open() in missing directory to fail")
	}
}

func TestCancelJobRecordAndDeleteJob(t *testing.T) {
	ctx := context.Background()
	store, _ := openTestStore(t)

	now := time.Now().UTC()
	job := &transfer.Job{
		ID:           "job-del",
		Direction:    transfer.DirectionUpload,
		AccountID:    "acct-1",
		LocalPath:    `D:\Backups\del.img`,
		OriginalName: "del.img",
		TotalBytes:   1024,
		ChunkSize:    256,
		State:        transfer.StatePaused,
		CreatedAt:    now,
		UpdatedAt:    now,
	}
	if err := store.CreateJob(ctx, job); err != nil {
		t.Fatal(err)
	}
	if err := store.CancelJobRecord(ctx, job.ID); err != nil {
		t.Fatalf("CancelJobRecord() error = %v", err)
	}
	got, err := store.GetJob(ctx, job.ID)
	if err != nil || got.State != transfer.StateCancelled {
		t.Fatalf("got = (%+v, %v), want Cancelled", got, err)
	}

	if err := store.DeleteJob(ctx, job.ID); err != nil {
		t.Fatalf("DeleteJob() error = %v", err)
	}
	if _, err := store.GetJob(ctx, job.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("GetJob() after DeleteJob = %v, want ErrNotFound", err)
	}
}

func TestSwapJobOrderPreservesCreatedAtAndChangesListOrder(t *testing.T) {
	ctx := context.Background()
	store, _ := openTestStore(t)

	t1 := time.Date(2026, 1, 1, 10, 0, 0, 0, time.UTC)
	t2 := t1.Add(time.Second)
	j1 := &transfer.Job{
		ID: "j1", Direction: transfer.DirectionUpload, AccountID: "a",
		OriginalName: "first.bin", TotalBytes: 100, ChunkSize: 100,
		State: transfer.StatePaused, CreatedAt: t1, UpdatedAt: t1,
	}
	j2 := &transfer.Job{
		ID: "j2", Direction: transfer.DirectionUpload, AccountID: "a",
		OriginalName: "second.bin", TotalBytes: 100, ChunkSize: 100,
		State: transfer.StatePaused, CreatedAt: t2, UpdatedAt: t2,
	}
	if err := store.CreateJob(ctx, j1); err != nil {
		t.Fatalf("CreateJob(j1) = %v", err)
	}
	if err := store.CreateJob(ctx, j2); err != nil {
		t.Fatalf("CreateJob(j2) = %v", err)
	}
	if err := store.SwapJobOrder(ctx, j1.ID, j2.ID); err != nil {
		t.Fatalf("SwapJobOrder() = %v", err)
	}
	jobs, err := store.ListJobs(ctx)
	if err != nil {
		t.Fatalf("ListJobs() = %v", err)
	}
	if len(jobs) != 2 || jobs[0].ID != "j2" || jobs[1].ID != "j1" {
		t.Fatalf("ListJobs() order = [%s, %s], want [j2, j1]", jobs[0].ID, jobs[1].ID)
	}
	if !jobs[1].CreatedAt.Equal(t1) || !jobs[0].CreatedAt.Equal(t2) {
		t.Fatalf("CreatedAt mutated after SwapJobOrder")
	}
}
