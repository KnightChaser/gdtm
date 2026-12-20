package app

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/KnightChaser/gdtm/internal/auth"
	"github.com/KnightChaser/gdtm/internal/platform"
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

	// 1. Reserve unique download twice with "rename": must allocate distinct names and canonical PartFilePath.
	reg := a.paths
	cand1, err := reg.ReserveUniqueDownload("j1", dlDir, "Photo.JPG")
	if err != nil {
		t.Fatalf("ReserveUniqueDownload(j1) = %v", err)
	}
	if cand1.PartPath != platform.PartFilePath(cand1.TargetPath, "j1") {
		t.Fatalf("cand1.PartPath = %s, want %s", cand1.PartPath, platform.PartFilePath(cand1.TargetPath, "j1"))
	}
	cand2, err := reg.ReserveUniqueDownload("j2", dlDir, "photo.jpg")
	if err != nil {
		t.Fatalf("ReserveUniqueDownload(j2) = %v", err)
	}
	if cand1.TargetPath == cand2.TargetPath || filepath.Base(cand2.TargetPath) != "photo (1).jpg" {
		t.Fatalf("unique names = (%s, %s), want photo (1).jpg for second", cand1.TargetPath, cand2.TargetPath)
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

func TestAutoRenamePartReservation(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "auto_rename.db")
	dlDir := filepath.Join(dir, "downloads")
	if err := os.MkdirAll(dlDir, 0o755); err != nil {
		t.Fatal(err)
	}

	// Unrelated photo.jpg.part on disk must remain untouched.
	unrelatedPart := filepath.Join(dlDir, "photo.jpg.part")
	unrelatedBytes := []byte("unrelated-part-data")
	if err := os.WriteFile(unrelatedPart, unrelatedBytes, 0o600); err != nil {
		t.Fatal(err)
	}

	var holdMu sync.Mutex
	held := make(chan struct{})
	release := make(chan struct{})
	var heldCount int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.RawQuery, "alt=media") {
			holdMu.Lock()
			heldCount++
			if heldCount <= 2 {
				select {
				case held <- struct{}{}:
				default:
				}
			}
			holdMu.Unlock()
			<-release
			w.Header().Set("Content-Type", "application/octet-stream")
			_, _ = w.Write([]byte("0123456789"))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"id":           "rf-photo",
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
	defer func() {
		select {
		case <-release:
		default:
			close(release)
		}
		Shutdown(a, ctx)
	}()

	acctJSON, _ := json.Marshal(&auth.Account{ID: "acct-1", DisplayEmail: "user@example.com"})
	tokJSON, _ := json.Marshal(&auth.Token{AccessToken: "tok", RefreshToken: "ref", Expiry: time.Now().Add(time.Hour)})
	_ = a.store.SaveSecret(ctx, "oauth_account", acctJSON)
	_ = a.store.SaveSecret(ctx, "oauth_token", tokJSON)
	a.driveCli.BaseURL = srv.URL
	a.manager.SetConcurrency(2, 64<<20)

	// 1. Queue two same-name downloads concurrently with conflictPolicy="rename", customName="".
	type enqRes struct {
		view JobView
		err  error
	}
	ch := make(chan enqRes, 2)
	for i := 0; i < 2; i++ {
		go func() {
			v, err := a.EnqueueDownloadWithPolicy("rf-photo", dlDir, "rename", "")
			ch <- enqRes{view: v, err: err}
		}()
	}
	r1 := <-ch
	r2 := <-ch
	if r1.err != nil || r2.err != nil {
		t.Fatalf("concurrent EnqueueDownloadWithPolicy errors = (%v, %v)", r1.err, r2.err)
	}

	// Wait for at least one download to open its .part file.
	select {
	case <-held:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for download worker to enter media fetch")
	}

	// Inspect registry, DB, and actual opened paths for both IDs.
	for _, idStr := range []string{r1.view.ID, r2.view.ID} {
		id := transfer.JobID(idStr)
		job, err := a.store.GetJob(ctx, id)
		if err != nil {
			t.Fatalf("GetJob(%s) = %v", id, err)
		}
		wantPart := platform.PartFilePath(job.LocalPath, string(id))
		if job.PartPath != wantPart {
			t.Fatalf("job %s PartPath = %s, want %s", id, job.PartPath, wantPart)
		}
		a.paths.mu.Lock()
		regTargetOwner := a.paths.downloadTargets[normalizePathKey(job.LocalPath)]
		regPartOwner := a.paths.partPaths[normalizePathKey(job.PartPath)]
		_, legacyReserved := a.paths.partPaths[normalizePathKey(unrelatedPart)]
		a.paths.mu.Unlock()
		if regTargetOwner != id || regPartOwner != id {
			t.Fatalf("registry owners for %s = (target:%s, part:%s), want %s", id, regTargetOwner, regPartOwner, id)
		}
		if legacyReserved {
			t.Fatal("unrelated photo.jpg.part must not be reserved")
		}
		if err := a.paths.ReserveUpload("competing-up", job.PartPath); !errors.Is(err, ErrPathReserved) {
			t.Fatalf("ReserveUpload on %s = %v, want ErrPathReserved", job.PartPath, err)
		}
		if err := a.paths.ReserveDownload("competing-dl", job.PartPath, job.PartPath+".other"); !errors.Is(err, ErrPathReserved) {
			t.Fatalf("ReserveDownload targeting %s = %v, want ErrPathReserved", job.PartPath, err)
		}
	}

	// Verify unrelated photo.jpg.part remained untouched.
	gotUnrelated, err := os.ReadFile(unrelatedPart)
	if err != nil || string(gotUnrelated) != string(unrelatedBytes) {
		t.Fatalf("unrelated photo.jpg.part modified: err=%v data=%q", err, gotUnrelated)
	}

	// Release media fetches and pause/cancel remaining work.
	close(release)
	_ = a.PauseAllJobs()
	_ = a.CancelJobs([]string{r1.view.ID, r2.view.ID})

	// 2. Inject space-check failure and verify provisional reservations are released.
	origSpace := a.checkDestSpace
	a.checkDestSpace = func(string, int64) error { return errors.New("disk full injected") }
	if _, err := a.EnqueueDownloadWithPolicy("rf-photo", dlDir, "rename", "space-fail.jpg"); err == nil {
		t.Fatal("expected space-check failure")
	}
	a.checkDestSpace = origSpace
	if a.paths.IsTargetReserved(filepath.Join(dlDir, "space-fail.jpg")) {
		t.Fatal("space-check failure leaked target reservation")
	}

	// 3. Inject CreateJob failure via SQLite trigger and verify reservations + replaceJobs are released.
	rawDB, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatalf("sql.Open() = %v", err)
	}
	if _, err := rawDB.ExecContext(ctx, `CREATE TRIGGER fail_job_insert BEFORE INSERT ON jobs BEGIN SELECT RAISE(ABORT, 'injected create failure'); END;`); err != nil {
		_ = rawDB.Close()
		t.Fatalf("create trigger = %v", err)
	}
	if _, err := a.EnqueueDownloadWithPolicy("rf-photo", dlDir, "replace", ""); err == nil {
		_ = rawDB.Close()
		t.Fatal("expected CreateJob failure")
	}
	if _, err := rawDB.ExecContext(ctx, `DROP TRIGGER fail_job_insert;`); err != nil {
		_ = rawDB.Close()
		t.Fatalf("drop trigger = %v", err)
	}
	_ = rawDB.Close()
	if a.paths.IsTargetReserved(filepath.Join(dlDir, "photo.jpg")) {
		t.Fatal("CreateJob failure leaked target reservation")
	}
	a.mu.Lock()
	replaceCount := len(a.replaceJobs)
	a.mu.Unlock()
	if replaceCount != 0 {
		t.Fatalf("CreateJob failure leaked replaceJobs: %d", replaceCount)
	}

	// 4. Exercise explicit rename, skip, replace, same-key rejection, unexpected part, and RebuildFromJobs.
	existingTarget := filepath.Join(dlDir, "photo.jpg")
	if err := os.WriteFile(existingTarget, []byte("existing"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := a.EnqueueDownloadWithPolicy("rf-photo", dlDir, "skip", ""); !errors.Is(err, platform.ErrTargetExists) {
		t.Fatalf("skip on existing target = %v, want ErrTargetExists", err)
	}
	if _, err := a.EnqueueDownloadWithPolicy("rf-photo", dlDir, "rename", "photo.jpg"); !errors.Is(err, platform.ErrTargetExists) {
		t.Fatalf("explicit rename on existing target = %v, want ErrTargetExists", err)
	}
	if err := a.paths.ReserveDownload("same-key", existingTarget, existingTarget); !errors.Is(err, ErrPathReserved) {
		t.Fatalf("same-key ReserveDownload = %v, want ErrPathReserved", err)
	}

	// RebuildFromJobs: persisted PartPath preserved; empty PartPath uses platform.PartFilePath.
	reg2 := newPathRegistry()
	legacyPart := filepath.Join(dlDir, "legacy.bin.part")
	reg2.RebuildFromJobs([]*transfer.Job{
		{ID: "leg-1", Direction: transfer.DirectionDownload, State: transfer.StatePaused, LocalPath: filepath.Join(dlDir, "legacy.bin"), PartPath: legacyPart},
		{ID: "mod-1", Direction: transfer.DirectionDownload, State: transfer.StatePaused, LocalPath: filepath.Join(dlDir, "modern.bin"), PartPath: ""},
	})
	if !reg2.IsTargetReserved(legacyPart) {
		t.Fatal("RebuildFromJobs must preserve persisted legacy PartPath")
	}
	if !reg2.IsTargetReserved(platform.PartFilePath(filepath.Join(dlDir, "modern.bin"), "mod-1")) {
		t.Fatal("RebuildFromJobs must fall back to platform.PartFilePath when PartPath is empty")
	}
}
