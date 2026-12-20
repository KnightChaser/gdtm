package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/KnightChaser/gdtm/internal/auth"
	"github.com/KnightChaser/gdtm/internal/transfer"
)

func TestPauseAllResumeAllAndBulkRemove500Jobs(t *testing.T) {
	ctx := context.Background()
	a := NewApp()
	if err := a.initWithDBPath(ctx, filepath.Join(t.TempDir(), "gdtm.db")); err != nil {
		t.Fatalf("initWithDBPath() error = %v", err)
	}
	defer Shutdown(a, ctx)

	now := time.Now().UTC()
	ids := make([]string, 0, 500)
	for i := 0; i < 500; i++ {
		id := transfer.JobID(fmt.Sprintf("j-%03d", i))
		ids = append(ids, string(id))
		j := &transfer.Job{
			ID:           id,
			Direction:    transfer.DirectionUpload,
			AccountID:    "acct-1",
			OriginalName: fmt.Sprintf("file-%03d.bin", i),
			TotalBytes:   100,
			ChunkSize:    100,
			State:        transfer.StatePaused,
			CreatedAt:    now,
			UpdatedAt:    now,
		}
		if err := a.store.CreateJob(ctx, j); err != nil {
			t.Fatalf("CreateJob(%s) error = %v", id, err)
		}
	}

	if err := a.CancelJobs(ids); err != nil {
		t.Fatalf("CancelJobs(500 paused) error = %v", err)
	}
	if err := a.RemoveJobs(ids); err != nil {
		t.Fatalf("RemoveJobs(500 paused) error = %v", err)
	}
	remaining, err := a.ListJobs()
	if err != nil {
		t.Fatalf("ListJobs() error = %v", err)
	}
	if len(remaining) != 0 {
		t.Fatalf("remaining jobs = %d, want 0", len(remaining))
	}
}

func TestMoveJobReordersPausedAndRejectsActive(t *testing.T) {
	ctx := context.Background()
	a := NewApp()
	if err := a.initWithDBPath(ctx, filepath.Join(t.TempDir(), "gdtm.db")); err != nil {
		t.Fatalf("initWithDBPath() error = %v", err)
	}
	defer Shutdown(a, ctx)

	now := time.Now().UTC()
	for i, id := range []transfer.JobID{"p1", "p2"} {
		j := &transfer.Job{
			ID:           id,
			Direction:    transfer.DirectionUpload,
			AccountID:    "acct-1",
			OriginalName: fmt.Sprintf("paused-%d.bin", i+1),
			TotalBytes:   100,
			ChunkSize:    100,
			State:        transfer.StatePaused,
			CreatedAt:    now.Add(time.Duration(i) * time.Second),
			UpdatedAt:    now.Add(time.Duration(i) * time.Second),
		}
		if err := a.store.CreateJob(ctx, j); err != nil {
			t.Fatalf("CreateJob(%s) = %v", id, err)
		}
	}
	// Move p2 up above p1.
	if err := a.MoveJob("p2", -1); err != nil {
		t.Fatalf("MoveJob(p2, -1) = %v", err)
	}
	jobs, err := a.ListJobs()
	if err != nil {
		t.Fatalf("ListJobs() = %v", err)
	}
	if len(jobs) != 2 || jobs[0].ID != "p2" || jobs[1].ID != "p1" {
		t.Fatalf("order after MoveJob = [%s, %s], want [p2, p1]", jobs[0].ID, jobs[1].ID)
	}

	// Active/transferring job must be rejected.
	active := &transfer.Job{
		ID:           "act-1",
		Direction:    transfer.DirectionUpload,
		AccountID:    "acct-1",
		OriginalName: "active.bin",
		TotalBytes:   100,
		ChunkSize:    100,
		State:        transfer.StateTransferring,
		CreatedAt:    now.Add(2 * time.Second),
		UpdatedAt:    now.Add(2 * time.Second),
	}
	if err := a.store.CreateJob(ctx, active); err != nil {
		t.Fatalf("CreateJob(act-1) = %v", err)
	}
	if err := a.MoveJob("act-1", -1); !errors.Is(err, transfer.ErrInvalidTransition) {
		t.Fatalf("MoveJob(active) = %v, want ErrInvalidTransition", err)
	}
}

func TestQueueCompleteNotificationHook(t *testing.T) {
	ctx := context.Background()
	a := NewApp()
	a.ctx = ctx
	a.emit = func(context.Context, string, ...any) {}
	if err := a.initWithDBPath(ctx, filepath.Join(t.TempDir(), "gdtm.db")); err != nil {
		t.Fatalf("initWithDBPath() error = %v", err)
	}
	defer Shutdown(a, ctx)

	var calls int
	a.onQueueComplete = func(_ string, _ bool) {
		calls++
	}

	now := time.Now().UTC()
	j1 := &transfer.Job{
		ID: "c1", Direction: transfer.DirectionUpload, AccountID: "acct-1",
		OriginalName: "one.bin", TotalBytes: 100, ChunkSize: 100,
		State: transfer.StateCompleted, CreatedAt: now, UpdatedAt: now,
	}
	if err := a.store.CreateJob(ctx, j1); err != nil {
		t.Fatalf("CreateJob(c1) = %v", err)
	}
	a.publishTransfer(transfer.TelemetrySnapshot{JobID: j1.ID, State: transfer.StateCompleted})
	if calls != 1 {
		t.Fatalf("onQueueComplete calls = %d, want 1", calls)
	}

	prefs := a.GetPreferences()
	prefs.NotifyOnQueueComplete = false
	if err := a.SavePreferences(prefs); err != nil {
		t.Fatalf("SavePreferences() = %v", err)
	}
	j2 := &transfer.Job{
		ID: "c2", Direction: transfer.DirectionUpload, AccountID: "acct-1",
		OriginalName: "two.bin", TotalBytes: 100, ChunkSize: 100,
		State: transfer.StateCompleted, CreatedAt: now, UpdatedAt: now,
	}
	if err := a.store.CreateJob(ctx, j2); err != nil {
		t.Fatalf("CreateJob(c2) = %v", err)
	}
	a.publishTransfer(transfer.TelemetrySnapshot{JobID: j2.ID, State: transfer.StateCompleted})
	if calls != 1 {
		t.Fatalf("onQueueComplete calls after disabling = %d, want 1", calls)
	}
}

func TestEnqueueUploadBatch1400FilesValidatesFolderOnce(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "batch1400.db")
	srcDir := filepath.Join(dir, "photos")
	subDir := filepath.Join(srcDir, "nested-dir")
	if err := os.MkdirAll(subDir, 0o755); err != nil {
		t.Fatal(err)
	}
	paths := make([]string, 0, 1401)
	for i := 0; i < 1400; i++ {
		p := filepath.Join(srcDir, fmt.Sprintf("img-%04d.jpg", i))
		if err := os.WriteFile(p, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
		paths = append(paths, p)
	}
	paths = append(paths, subDir)

	var folderCalls atomic.Int32
	var unexpectedCalls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/files/folder" {
			folderCalls.Add(1)
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprint(w, `{"id":"folder","name":"Target","mimeType":"application/vnd.google-apps.folder","trashed":false}`)
			return
		}
		unexpectedCalls.Add(1)
		http.NotFound(w, r)
	}))
	defer srv.Close()

	a := NewApp()
	a.ctx = ctx
	a.emit = func(context.Context, string, ...any) {}
	a.protector = testSecrets{}
	if err := a.initWithDBPath(ctx, dbPath); err != nil {
		t.Fatalf("initWithDBPath() = %v", err)
	}
	// Replace the default manager with an inert runner so this enqueue-only test
	// never dispatches network uploads against the fake Drive server.
	a.manager.Shutdown()
	a.manager = transfer.NewPersistentManager(a.store, a.authSvc.ValidateAccount, func(ctx context.Context, _ *transfer.Job, _ func(int64)) error {
		<-ctx.Done()
		return ctx.Err()
	}, a.publishTransfer)
	a.manager.SetConcurrency(1, 4<<20)

	acctJSON, err := json.Marshal(&auth.Account{ID: "acct-1", DisplayEmail: "user@example.com"})
	if err != nil {
		t.Fatal(err)
	}
	tokJSON, err := json.Marshal(&auth.Token{AccessToken: "tok", RefreshToken: "ref", Expiry: time.Now().Add(time.Hour)})
	if err != nil {
		t.Fatal(err)
	}
	if err := a.store.SaveSecret(ctx, "oauth_account", acctJSON); err != nil {
		t.Fatalf("SaveSecret(account) = %v", err)
	}
	if err := a.store.SaveSecret(ctx, "oauth_token", tokJSON); err != nil {
		t.Fatalf("SaveSecret(token) = %v", err)
	}
	a.driveCli.BaseURL = srv.URL

	res, err := a.EnqueueUploadBatch(paths, "folder")
	if err != nil {
		t.Fatalf("EnqueueUploadBatch() = %v", err)
	}
	if folderCalls.Load() != 1 {
		t.Fatalf("ValidateFolder HTTP calls = %d, want 1", folderCalls.Load())
	}
	if unexpectedCalls.Load() != 0 {
		t.Fatalf("unexpected Drive HTTP calls = %d, want 0", unexpectedCalls.Load())
	}
	if len(res.Jobs) != 1400 || len(res.Errors) != 1 {
		t.Fatalf("len(Jobs)=%d len(Errors)=%d, want 1400 and 1", len(res.Jobs), len(res.Errors))
	}
	if res.Jobs[0].OriginalName != "img-0000.jpg" || res.Jobs[1399].OriginalName != "img-1399.jpg" {
		t.Fatalf("order not preserved: first=%s last=%s", res.Jobs[0].OriginalName, res.Jobs[1399].OriginalName)
	}

	// Join workers, timers, and event publishers, then explicitly verify DB closes cleanly before TempDir cleanup.
	a.manager.Shutdown()
	a.transfers.Wait()
	if err := a.store.Close(); err != nil {
		t.Fatalf("store.Close() = %v", err)
	}
	a.mu.Lock()
	a.closing = true
	a.manager = nil
	a.store = nil
	a.mu.Unlock()
}
