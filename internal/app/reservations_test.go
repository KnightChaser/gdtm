package app

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/KnightChaser/gdtm/internal/auth"
	"github.com/KnightChaser/gdtm/internal/transfer"
)

func TestPathReservationsAndRestartRecovery(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "reserve.db")
	dlDir := filepath.Join(dir, "downloads")
	if err := os.MkdirAll(dlDir, 0o755); err != nil {
		t.Fatal(err)
	}
	srcFile := filepath.Join(dir, "Photo.JPG")
	if err := os.WriteFile(srcFile, []byte("upload-src"), 0o600); err != nil {
		t.Fatal(err)
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"id":           "rf-1",
			"name":         "photo.jpg",
			"mimeType":     "image/jpeg",
			"size":         "10",
			"version":      "1",
			"capabilities": map[string]bool{"canDownload": true},
		})
	}))
	defer srv.Close()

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
	a.driveCli.BaseURL = srv.URL

	// 1. Reserve unique download twice with "rename": must allocate distinct names.
	reg := a.paths
	p1, _, err := reg.ReserveUniqueDownload("j1", dlDir, "Photo.JPG")
	if err != nil {
		t.Fatalf("ReserveUniqueDownload(j1) = %v", err)
	}
	p2, _, err := reg.ReserveUniqueDownload("j2", dlDir, "photo.jpg")
	if err != nil {
		t.Fatalf("ReserveUniqueDownload(j2) = %v", err)
	}
	if p1 == p2 || filepath.Base(p2) != "photo (1).jpg" {
		t.Fatalf("unique names = (%s, %s), want photo (1).jpg for second", p1, p2)
	}

	// 2. Replace/direct download onto an active upload source must be rejected.
	if err := reg.ReserveUpload("up-1", srcFile); err != nil {
		t.Fatalf("ReserveUpload() = %v", err)
	}
	if err := reg.ReserveDownload("dl-conflict", srcFile, srcFile+".part"); !errors.Is(err, ErrPathReserved) {
		t.Fatalf("ReserveDownload(upload source) = %v, want ErrPathReserved", err)
	}

	// 3. Disconnect must be rejected while a job is runnable.
	_ = a.store.CreateJob(ctx, &transfer.Job{
		ID: "run-1", Direction: transfer.DirectionUpload, AccountID: "acct-1",
		LocalPath: srcFile, OriginalName: "Photo.JPG", TotalBytes: 10, ChunkSize: 10,
		State: transfer.StatePaused, CreatedAt: time.Now().UTC(), UpdatedAt: time.Now().UTC(),
	})
	_ = a.ResumeJob("run-1")
	if err := a.Disconnect(); err == nil {
		t.Fatal("Disconnect() while runnable = nil, want error")
	}

	// 4. Restart rebuilds reservations from unfinished jobs and does NOT restore replaceJobs.
	a.mu.Lock()
	if a.replaceJobs == nil {
		a.replaceJobs = make(map[transfer.JobID]bool)
	}
	a.replaceJobs["dl-persisted"] = true
	a.mu.Unlock()
	Shutdown(a, ctx)

	a2 := NewApp()
	a2.ctx = ctx
	a2.protector = testSecrets{}
	if err := a2.initWithDBPath(ctx, dbPath); err != nil {
		t.Fatalf("initWithDBPath(2) = %v", err)
	}
	defer Shutdown(a2, ctx)

	if !a2.paths.IsTargetReserved(srcFile) {
		t.Fatal("expected srcFile reservation to be rebuilt on restart")
	}
	a2.mu.Lock()
	restoredReplace := a2.replaceJobs["dl-persisted"]
	a2.mu.Unlock()
	if restoredReplace {
		t.Fatal("replaceJobs consent must not be restored after restart")
	}
}
