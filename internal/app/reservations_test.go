package app

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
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
		a.replaceJobs = make(map[transfer.JobID]replaceConsent)
	}
	a.replaceJobs["dl-persisted"] = replaceConsent{TargetPath: filepath.Join(dlDir, "persisted.bin")}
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
	_, restoredReplace := a2.replaceJobs["dl-persisted"]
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

	held := make(chan struct{}, 2)
	release := make(chan struct{})
	var releaseOnce sync.Once
	closeRelease := func() { releaseOnce.Do(func() { close(release) }) }
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.RawQuery, "alt=media") {
			held <- struct{}{}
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
		closeRelease()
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

	// Wait for BOTH download workers to open their .part files and enter media fetch.
	for i := 0; i < 2; i++ {
		select {
		case <-held:
		case <-time.After(5 * time.Second):
			t.Fatalf("timed out waiting for download worker %d/2 to enter media fetch", i+1)
		}
	}

	// Inspect registry, DB, and actual opened paths for both IDs.
	seenParts := make(map[string]transfer.JobID, 2)
	unrelatedRes, err := resolvePathIdentity(unrelatedPart)
	if err != nil {
		t.Fatalf("resolvePathIdentity(unrelatedPart) = %v", err)
	}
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
		if _, err := os.Stat(job.PartPath); err != nil {
			t.Fatalf("expected opened part file %s to exist on disk: %v", job.PartPath, err)
		}
		tRes, err := resolvePathIdentity(job.LocalPath)
		if err != nil {
			t.Fatalf("resolvePathIdentity(LocalPath) = %v", err)
		}
		pRes, err := resolvePathIdentity(job.PartPath)
		if err != nil {
			t.Fatalf("resolvePathIdentity(PartPath) = %v", err)
		}
		if prev, dup := seenParts[pRes.key]; dup {
			t.Fatalf("duplicate part path %s shared by %s and %s", pRes.key, prev, id)
		}
		seenParts[pRes.key] = id

		a.paths.mu.Lock()
		regTargetOwner := a.paths.downloadTargets[tRes.key]
		regPartOwner := a.paths.partPaths[pRes.key]
		_, legacyReserved := a.paths.partPaths[unrelatedRes.key]
		a.paths.mu.Unlock()
		if regTargetOwner != id || regPartOwner != id {
			t.Fatalf("registry owners for %s = (target:%q, part:%q), want %q (rawTarget=%q resolvedTarget=%q rawPart=%q resolvedPart=%q)",
				id, regTargetOwner, regPartOwner, id,
				normalizePathKey(job.LocalPath), tRes.key, normalizePathKey(job.PartPath), pRes.key)
		}
		if legacyReserved {
			t.Fatal("unrelated photo.jpg.part must not be reserved")
		}
		altPartSpelling := filepath.Join(dlDir, ".", filepath.Base(job.PartPath))
		if runtime.GOOS == "windows" {
			altPartSpelling = strings.ToUpper(altPartSpelling)
		}
		if err := a.paths.ReserveUpload("competing-up", altPartSpelling); !errors.Is(err, ErrPathReserved) {
			t.Fatalf("ReserveUpload on %s = %v, want ErrPathReserved", altPartSpelling, err)
		}
		if err := a.paths.ReserveDownload("competing-dl", altPartSpelling, job.PartPath+".other"); !errors.Is(err, ErrPathReserved) {
			t.Fatalf("ReserveDownload targeting %s = %v, want ErrPathReserved", altPartSpelling, err)
		}
	}

	// Verify unrelated photo.jpg.part remained untouched.
	gotUnrelated, err := os.ReadFile(unrelatedPart)
	if err != nil || string(gotUnrelated) != string(unrelatedBytes) {
		t.Fatalf("unrelated photo.jpg.part modified: err=%v data=%q", err, gotUnrelated)
	}

	// Release media fetches and pause/cancel remaining work.
	closeRelease()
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
	existingForTrigger := filepath.Join(dlDir, "photo.jpg")
	if err := os.WriteFile(existingForTrigger, []byte("trigger-prior"), 0o600); err != nil {
		t.Fatal(err)
	}
	conflictForTrigger, err := a.CheckDownloadConflict(dlDir, "photo.jpg")
	if err != nil || !conflictForTrigger.Exists || conflictForTrigger.ApprovalToken == "" {
		t.Fatalf("CheckDownloadConflict(trigger) = %+v, err=%v", conflictForTrigger, err)
	}
	if _, err := a.EnqueueDownloadWithPolicy("rf-photo", dlDir, "replace", conflictForTrigger.ApprovalToken); err == nil {
		_ = rawDB.Close()
		t.Fatal("expected CreateJob failure")
	}
	_ = os.Remove(existingForTrigger)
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

func TestRegistryAliasConflict(t *testing.T) {
	dir := t.TempDir()
	realDir := filepath.Join(dir, "real")
	if err := os.MkdirAll(realDir, 0o755); err != nil {
		t.Fatal(err)
	}
	fileA := filepath.Join(realDir, "Photo.JPG")
	if err := os.WriteFile(fileA, []byte("hello"), 0o600); err != nil {
		t.Fatal(err)
	}

	reg := newPathRegistry()

	// 1. Case variants on Windows.
	if err := reg.ReserveUpload("up-case", fileA); err != nil {
		t.Fatalf("ReserveUpload(fileA) = %v", err)
	}
	if runtime.GOOS == "windows" {
		lowerPath := filepath.Join(realDir, "photo.jpg")
		if err := reg.ReserveDownload("dl-case", lowerPath, lowerPath+".part"); !errors.Is(err, ErrPathReserved) {
			t.Fatalf("ReserveDownload(case variant) = %v, want ErrPathReserved", err)
		}
	}

	// 2. Hard links: isolated named subtest; fails by default on os.Link setup errors.
	t.Run("HardLink", func(t *testing.T) {
		hlDir := t.TempDir()
		hlA := filepath.Join(hlDir, "source.jpg")
		hlB := filepath.Join(hlDir, "hardlink.jpg")
		if err := os.WriteFile(hlA, []byte("hello"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Link(hlA, hlB); err != nil {
			if os.Getenv("GDTM_ALLOW_SANDBOX_HARDLINK_SKIP") == "1" && errors.Is(err, os.ErrPermission) {
				t.Skipf("restricted dev sandbox denied os.Link: %v", err)
			}
			t.Fatalf("os.Link(%s, %s) = %v", hlA, hlB, err)
		}
		hlReg := newPathRegistry()
		if err := hlReg.ReserveUpload("up-src", hlA); err != nil {
			t.Fatalf("ReserveUpload(hlA) = %v", err)
		}
		if err := hlReg.ReserveUpload("up-hardlink", hlB); err != nil {
			t.Fatalf("multiple read-only uploads via hard link must be allowed, got %v", err)
		}
		if err := hlReg.ReserveDownload("dl-hardlink", hlB, hlB+".part"); !errors.Is(err, ErrPathReserved) {
			t.Fatalf("ReserveDownload(hardlink) = %v, want ErrPathReserved", err)
		}
		if err := hlReg.RecheckDownload("dl-recheck", hlB, hlB+".part"); !errors.Is(err, ErrPathReserved) {
			t.Fatalf("RecheckDownload(hardlink) = %v, want ErrPathReserved", err)
		}
		hlReg.Release("up-hardlink")
		hlReg.Release("up-src")
	})
	reg.Release("up-case")

	// 3. Directory junction on Windows: both existing file and absent future target.
	if runtime.GOOS == "windows" {
		t.Run("DirectoryJunction", func(t *testing.T) {
			juncDir := filepath.Join(dir, "junc")
			if out, err := exec.Command("cmd", "/c", "mklink", "/J", juncDir, realDir).CombinedOutput(); err != nil {
				t.Fatalf("mklink /J failed: %v, out=%s", err, string(out))
			}
			futureReal := filepath.Join(realDir, "future.bin")
			futureJunc := filepath.Join(juncDir, "future.bin")
			if err := reg.ReserveDownload("dl-real", futureReal, futureReal+".part"); err != nil {
				t.Fatalf("ReserveDownload(futureReal) = %v", err)
			}
			if err := reg.ReserveDownload("dl-junc", futureJunc, futureJunc+".part"); !errors.Is(err, ErrPathReserved) {
				t.Fatalf("ReserveDownload(futureJunc) = %v, want ErrPathReserved", err)
			}
			if err := reg.RecheckUpload("up-junc", filepath.Join(juncDir, "future.bin")); !errors.Is(err, ErrPathReserved) {
				t.Fatalf("RecheckUpload(futureJunc) = %v, want ErrPathReserved", err)
			}
			reg.Release("dl-real")
		})
	}
}

func TestRegistryRecoveryConflict(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "recovery_conflict.db")
	dlDir := filepath.Join(dir, "downloads")
	if err := os.MkdirAll(dlDir, 0o755); err != nil {
		t.Fatal(err)
	}

	target := filepath.Join(dlDir, "dup.bin")
	part1 := platform.PartFilePath(target, "dup-1")
	part2 := platform.PartFilePath(target, "dup-2")
	if err := os.WriteFile(part1, []byte("part-one"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(part2, []byte("part-two"), 0o600); err != nil {
		t.Fatal(err)
	}

	a1 := NewApp()
	a1.ctx = ctx
	a1.protector = testSecrets{}
	if err := a1.initWithDBPath(ctx, dbPath); err != nil {
		t.Fatalf("initWithDBPath(1) = %v", err)
	}
	t0 := time.Now().UTC().Add(-2 * time.Minute)
	t1 := time.Now().UTC().Add(-1 * time.Minute)
	for _, j := range []*transfer.Job{
		{ID: "dup-1", Direction: transfer.DirectionDownload, State: transfer.StatePaused, AccountID: "acct-1", LocalPath: target, PartPath: part1, OriginalName: "dup.bin", TotalBytes: 8, ChunkSize: 4, CreatedAt: t0, UpdatedAt: t0},
		{ID: "dup-2", Direction: transfer.DirectionDownload, State: transfer.StatePaused, AccountID: "acct-1", LocalPath: target, PartPath: part2, OriginalName: "dup.bin", TotalBytes: 8, ChunkSize: 4, CreatedAt: t1, UpdatedAt: t1},
	} {
		if err := a1.store.CreateJob(ctx, j); err != nil {
			t.Fatalf("CreateJob(%s) = %v", j.ID, err)
		}
	}
	Shutdown(a1, ctx)

	// Restart: RebuildFromJobs must preserve all rows and bytes, and block dup-2.
	a2 := NewApp()
	a2.ctx = ctx
	a2.protector = testSecrets{}
	if err := a2.initWithDBPath(ctx, dbPath); err != nil {
		t.Fatalf("initWithDBPath(2) = %v", err)
	}
	defer Shutdown(a2, ctx)

	if err := a2.ResumeJob("dup-2"); !errors.Is(err, ErrPathReserved) {
		t.Fatalf("ResumeJob(dup-2) = %v, want ErrPathReserved", err)
	}
	if b1, err := os.ReadFile(part1); err != nil || string(b1) != "part-one" {
		t.Fatalf("part1 corrupted: err=%v data=%q", err, b1)
	}
	if b2, err := os.ReadFile(part2); err != nil || string(b2) != "part-two" {
		t.Fatalf("part2 corrupted: err=%v data=%q", err, b2)
	}
	if _, err := a2.store.GetJob(ctx, "dup-2"); err != nil {
		t.Fatalf("dup-2 row must be preserved: %v", err)
	}

	// Unresolvable parent path must not panic in RebuildFromJobs.
	unres := newPathRegistry()
	unres.RebuildFromJobs([]*transfer.Job{
		{ID: "u1", Direction: transfer.DirectionDownload, State: transfer.StatePaused, LocalPath: filepath.Join(dir, "no", "such", "parent", "file.bin")},
	})

	// Corrupted jobs table must surface ListJobs error in initWithDBPath instead of empty registry.
	badDB := filepath.Join(dir, "corrupt_list.db")
	aBad := NewApp()
	aBad.ctx = ctx
	aBad.protector = testSecrets{}
	if err := aBad.initWithDBPath(ctx, badDB); err != nil {
		t.Fatalf("initWithDBPath(badDB setup) = %v", err)
	}
	Shutdown(aBad, ctx)

	raw, err := sql.Open("sqlite", badDB)
	if err != nil {
		t.Fatal(err)
	}
	_, err = raw.ExecContext(ctx, `DROP TABLE jobs;`)
	_ = raw.Close()
	if err != nil {
		t.Fatal(err)
	}
	aBad2 := NewApp()
	aBad2.ctx = ctx
	aBad2.protector = testSecrets{}
	if err := aBad2.initWithDBPath(ctx, badDB); !errors.Is(err, transfer.ErrRecoveryRequired) {
		t.Fatalf("initWithDBPath(missing jobs table) = %v, want ErrRecoveryRequired", err)
	}
}

func TestReservedNameSuggestion(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "suggest.db")
	dlDir := filepath.Join(dir, "downloads")
	if err := os.MkdirAll(dlDir, 0o755); err != nil {
		t.Fatal(err)
	}

	a := NewApp()
	a.ctx = ctx
	a.protector = testSecrets{}
	if err := a.initWithDBPath(ctx, dbPath); err != nil {
		t.Fatalf("initWithDBPath() = %v", err)
	}
	defer Shutdown(a, ctx)

	if err := a.paths.ReserveDownload("j1", filepath.Join(dlDir, "photo.jpg"), platform.PartFilePath(filepath.Join(dlDir, "photo.jpg"), "j1")); err != nil {
		t.Fatal(err)
	}
	c1, err := a.CheckDownloadConflict(dlDir, "photo.jpg")
	if err != nil || !c1.Exists || c1.SuggestedName != "photo (1).jpg" {
		t.Fatalf("CheckDownloadConflict(1) = %+v, err=%v", c1, err)
	}

	if err := a.paths.ReserveDownload("j2", filepath.Join(dlDir, "photo (1).jpg"), platform.PartFilePath(filepath.Join(dlDir, "photo (1).jpg"), "j2")); err != nil {
		t.Fatal(err)
	}
	c2, err := a.CheckDownloadConflict(dlDir, "photo.jpg")
	if err != nil || !c2.Exists || c2.SuggestedName != "photo (2).jpg" {
		t.Fatalf("CheckDownloadConflict(2) = %+v, err=%v", c2, err)
	}
	if a.paths.IsTargetReserved(filepath.Join(dlDir, "photo (2).jpg")) {
		t.Fatal("suggestion must be advisory only and not reserve photo (2).jpg")
	}
}

func TestRegistryIdentityAfterPartCreation(t *testing.T) {
	dir := t.TempDir()
	reg := newPathRegistry()

	// 1. Reserve download before part exists on disk.
	cand, err := reg.ReserveNewDownload("dl-1", dir, "video.bin", false)
	if err != nil {
		t.Fatalf("ReserveNewDownload() = %v", err)
	}

	// 2. Create and open the part file, then bind its f.Stat() identity to dl-1.
	f, err := os.OpenFile(cand.PartPath, os.O_CREATE|os.O_EXCL|os.O_RDWR, 0o600)
	if err != nil {
		t.Fatalf("OpenFile(part) = %v", err)
	}
	if _, err := f.Write([]byte("part-data")); err != nil {
		_ = f.Close()
		t.Fatal(err)
	}
	info, err := f.Stat()
	_ = f.Close()
	if err != nil {
		t.Fatal(err)
	}
	if err := reg.BindPartIdentity("dl-1", cand.PartPath, info); err != nil {
		t.Fatalf("BindPartIdentity() = %v", err)
	}

	// 3. Create a hard-link alias to the newly created part and verify competing upload/writer are rejected.
	alias := filepath.Join(dir, "alias-to-part.bin")
	if err := os.Link(cand.PartPath, alias); err != nil {
		if os.Getenv("GDTM_ALLOW_SANDBOX_HARDLINK_SKIP") == "1" && errors.Is(err, os.ErrPermission) {
			t.Skipf("restricted dev sandbox denied os.Link: %v", err)
		}
		t.Fatalf("os.Link() = %v", err)
	}
	if err := reg.ReserveUpload("up-competing", alias); !errors.Is(err, ErrPathReserved) {
		t.Fatalf("ReserveUpload(part alias) = %v, want ErrPathReserved", err)
	}
	if err := reg.ReserveDownload("dl-competing", alias, alias+".part"); !errors.Is(err, ErrPathReserved) {
		t.Fatalf("ReserveDownload(part alias) = %v, want ErrPathReserved", err)
	}

	// 4. Rejected binding when part aliases an active upload source must fail without modifying source bytes.
	srcPath := filepath.Join(dir, "protected-upload.bin")
	srcBytes := []byte("immutable-upload-bytes")
	if err := os.WriteFile(srcPath, srcBytes, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := reg.ReserveUpload("up-owner", srcPath); err != nil {
		t.Fatal(err)
	}
	srcInfo, err := os.Stat(srcPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := reg.BindPartIdentity("dl-bad", filepath.Join(dir, "other.part"), srcInfo); !errors.Is(err, ErrPathReserved) {
		t.Fatalf("BindPartIdentity(upload source) = %v, want ErrPathReserved", err)
	}
	gotSrc, err := os.ReadFile(srcPath)
	if err != nil || string(gotSrc) != string(srcBytes) {
		t.Fatalf("upload source altered on rejected binding: err=%v data=%q", err, gotSrc)
	}
}
