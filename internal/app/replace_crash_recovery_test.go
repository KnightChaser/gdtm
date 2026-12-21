package app

import (
	"context"
	"crypto/md5"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/KnightChaser/gdtm/internal/platform"
	"github.com/KnightChaser/gdtm/internal/transfer"
	_ "modernc.org/sqlite"
)

// TestReplaceCrashRecoveryHelper is a disposable subprocess entry point used by
// TestReplaceCrashRecovery to simulate abrupt OS process termination at exact
// replacement journal stages.
func TestReplaceCrashRecoveryHelper(t *testing.T) {
	stage := os.Getenv("GDTM_RC01_CRASH_STAGE")
	if stage == "" {
		return
	}
	dbPath := os.Getenv("GDTM_RC01_DB")
	dlDir := os.Getenv("GDTM_RC01_DIR")
	srvURL := os.Getenv("GDTM_RC01_SRV")

	ctx := context.Background()
	a := NewApp()
	a.ctx = ctx
	a.emit = func(context.Context, string, ...any) {}
	a.protector = testSecrets{}
	if err := a.initWithDBPath(ctx, dbPath); err != nil {
		fmt.Fprintf(os.Stderr, "helper initWithDBPath: %v\n", err)
		os.Exit(2)
	}
	a.driveCli.BaseURL = srvURL
	a.driveCli.UploadBaseURL = srvURL
	publishSyntheticAccount(t, a, "principal-A", "tok-A")

	a.mu.Lock()
	a.onDownloadFinalizeStep = func(_ transfer.JobID, step string) {
		if step == stage {
			os.Exit(99)
		}
	}
	a.mu.Unlock()

	c, err := a.CheckDownloadConflict(dlDir, "report.txt")
	if err != nil || !c.Exists || c.ApprovalToken == "" {
		fmt.Fprintf(os.Stderr, "helper CheckDownloadConflict: %+v err=%v\n", c, err)
		os.Exit(3)
	}
	if _, err := a.EnqueueDownloadWithPolicy("rf-rc01", dlDir, "replace", c.ApprovalToken); err != nil {
		fmt.Fprintf(os.Stderr, "helper EnqueueDownloadWithPolicy: %v\n", err)
		os.Exit(4)
	}
	time.Sleep(10 * time.Second)
	fmt.Fprintf(os.Stderr, "helper did not reach crash stage %q\n", stage)
	os.Exit(5)
}

func runCrashChild(t *testing.T, stage, dbPath, dlDir, srvURL string) {
	t.Helper()
	cmd := exec.Command(os.Args[0], "-test.run=^TestReplaceCrashRecoveryHelper$")
	cmd.Env = append(os.Environ(),
		"GDTM_RC01_CRASH_STAGE="+stage,
		"GDTM_RC01_DB="+dbPath,
		"GDTM_RC01_DIR="+dlDir,
		"GDTM_RC01_SRV="+srvURL,
	)
	out, err := cmd.CombinedOutput()
	var exitErr *exec.ExitError
	if !errors.As(err, &exitErr) || exitErr.ExitCode() != 99 {
		t.Fatalf("child stage=%s exited with err=%v (want code 99); output:\n%s", stage, err, string(out))
	}
}

func newRC01DriveServer(payload []byte) *httptest.Server {
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("alt") == "media" {
			w.Header().Set("Content-Range", fmt.Sprintf("bytes 0-%d/%d", len(payload)-1, len(payload)))
			w.WriteHeader(http.StatusPartialContent)
			_, _ = w.Write(payload)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"id":             "rf-rc01",
			"name":           "report.txt",
			"mimeType":       "text/plain",
			"size":           fmt.Sprintf("%d", len(payload)),
			"version":        "1",
			"headRevisionId": "rev-1",
			"sha256Checksum": fmt.Sprintf("%x", sha256.Sum256(payload)),
			"md5Checksum":    fmt.Sprintf("%x", md5.Sum(payload)),
			"capabilities":   map[string]any{"canDownload": true},
		})
	}))
}

func reopenRC01App(t *testing.T, dbPath string) *App {
	t.Helper()
	ctx := context.Background()
	a := NewApp()
	a.ctx = ctx
	a.emit = func(context.Context, string, ...any) {}
	a.protector = testSecrets{}
	if err := a.initWithDBPath(ctx, dbPath); err != nil {
		t.Fatalf("reopen initWithDBPath() = %v", err)
	}
	return a
}

func TestReplaceCrashRecovery(t *testing.T) {
	ctx := context.Background()
	origA := []byte("ORIGINAL-FILE-A")
	partB := []byte("VERIFIED-PART-B")
	thirdC := []byte("THIRD-PARTY-FILE-C")

	srv := newRC01DriveServer(partB)
	defer srv.Close()

	setupFixture := func(t *testing.T) (dir, dbPath, dlDir, target, unrelatedBak, origID string) {
		t.Helper()
		dir = t.TempDir()
		dbPath = filepath.Join(dir, "rc01.db")
		dlDir = filepath.Join(dir, "dl")
		if err := os.MkdirAll(dlDir, 0o755); err != nil {
			t.Fatal(err)
		}
		target = filepath.Join(dlDir, "report.txt")
		if err := os.WriteFile(target, origA, 0o600); err != nil {
			t.Fatal(err)
		}
		unrelatedBak = filepath.Join(dlDir, "unrelated.gdtm-replace-keep.bak")
		if err := os.WriteFile(unrelatedBak, []byte("DO-NOT-DELETE"), 0o600); err != nil {
			t.Fatal(err)
		}
		var err error
		origID, err = platform.StablePathIdentity(target)
		if err != nil {
			t.Fatalf("StablePathIdentity(target) = %v", err)
		}
		return dir, dbPath, dlDir, target, unrelatedBak, origID
	}

	assertUnrelatedBakIntact := func(t *testing.T, p string) {
		t.Helper()
		b, err := os.ReadFile(p)
		if err != nil || string(b) != "DO-NOT-DELETE" {
			t.Fatalf("unrelated .bak was modified or deleted: %q err=%v", string(b), err)
		}
	}

	t.Run("CrashAfterJournal_PreservesBothAndRequiresFreshDecision", func(t *testing.T) {
		_, dbPath, dlDir, target, unrelatedBak, origID := setupFixture(t)
		runCrashChild(t, "after_journal", dbPath, dlDir, srv.URL)

		// Recover twice to prove idempotence.
		for pass := 1; pass <= 2; pass++ {
			a := reopenRC01App(t, dbPath)
			jobs, _ := a.store.ListJobs(ctx)
			if len(jobs) != 1 || jobs[0].State != transfer.StateActionRequired {
				Shutdown(a, ctx)
				t.Fatalf("pass %d: jobs = %+v, want 1 ActionRequired", pass, jobs)
			}
			rjs, _ := a.store.ListReplaceJournals(ctx)
			if len(rjs) != 0 {
				Shutdown(a, ctx)
				t.Fatalf("pass %d: unresolved replace journals = %d, want 0", pass, len(rjs))
			}
			gotA, _ := os.ReadFile(target)
			gotID, _ := platform.StablePathIdentity(target)
			gotB, _ := os.ReadFile(jobs[0].PartPath)
			if string(gotA) != string(origA) || gotID != origID || string(gotB) != string(partB) {
				Shutdown(a, ctx)
				t.Fatalf("pass %d: files mismatch A=%q B=%q", pass, string(gotA), string(gotB))
			}
			if a.GetLifetimeStats().TotalFiles != 0 {
				Shutdown(a, ctx)
				t.Fatalf("pass %d: TotalFiles = %d, want 0", pass, a.GetLifetimeStats().TotalFiles)
			}
			a.mu.Lock()
			_, renewed := a.replaceJobs[jobs[0].ID]
			a.mu.Unlock()
			if renewed {
				Shutdown(a, ctx)
				t.Fatalf("pass %d: replacement consent must never be renewed on restart", pass)
			}
			Shutdown(a, ctx)
		}
		assertUnrelatedBakIntact(t, unrelatedBak)
	})

	t.Run("CrashAfterDisplaceA_RestoresAExclusivelyAndRetainsB", func(t *testing.T) {
		_, dbPath, dlDir, target, unrelatedBak, origID := setupFixture(t)
		runCrashChild(t, "after_displace_a", dbPath, dlDir, srv.URL)

		// Target must be absent right after child crashed between displace A and publish B.
		if _, err := os.Lstat(target); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("expected target absent after displace_a crash, stat err=%v", err)
		}

		for pass := 1; pass <= 2; pass++ {
			a := reopenRC01App(t, dbPath)
			jobs, _ := a.store.ListJobs(ctx)
			if len(jobs) != 1 || jobs[0].State != transfer.StateActionRequired {
				Shutdown(a, ctx)
				t.Fatalf("pass %d: jobs = %+v, want 1 ActionRequired", pass, jobs)
			}
			rjs, _ := a.store.ListReplaceJournals(ctx)
			if len(rjs) != 0 {
				Shutdown(a, ctx)
				t.Fatalf("pass %d: replace journals = %d, want 0", pass, len(rjs))
			}
			gotA, err := os.ReadFile(target)
			gotID, _ := platform.StablePathIdentity(target)
			gotB, bErr := os.ReadFile(jobs[0].PartPath)
			if err != nil || string(gotA) != string(origA) || gotID != origID {
				Shutdown(a, ctx)
				t.Fatalf("pass %d: A not restored with original identity: data=%q err=%v id=%s want=%s", pass, string(gotA), err, gotID, origID)
			}
			if bErr != nil || string(gotB) != string(partB) {
				Shutdown(a, ctx)
				t.Fatalf("pass %d: B not retained at part: data=%q err=%v", pass, string(gotB), bErr)
			}
			if !a.paths.IsTargetReserved(target) {
				Shutdown(a, ctx)
				t.Fatalf("pass %d: unresolved target not reserved", pass)
			}
			Shutdown(a, ctx)
		}
		assertUnrelatedBakIntact(t, unrelatedBak)
	})

	t.Run("CrashAfterDisplaceA_ThirdPartyCAppearsBeforeRestore", func(t *testing.T) {
		_, dbPath, dlDir, target, unrelatedBak, origID := setupFixture(t)
		runCrashChild(t, "after_displace_a", dbPath, dlDir, srv.URL)

		// Third-party file C appears at target BEFORE recovery runs!
		if err := os.WriteFile(target, thirdC, 0o600); err != nil {
			t.Fatal(err)
		}

		for pass := 1; pass <= 2; pass++ {
			a := reopenRC01App(t, dbPath)
			rjs, _ := a.store.ListReplaceJournals(ctx)
			if len(rjs) != 1 || rjs[0].Phase != transfer.ReplacePhaseRecoveryRequired {
				Shutdown(a, ctx)
				t.Fatalf("pass %d: replace journals = %+v, want 1 recovery_required", pass, rjs)
			}
			// C at target untouched, A at backup untouched, B at part untouched!
			gotC, _ := os.ReadFile(target)
			gotA, _ := os.ReadFile(rjs[0].BackupPath)
			gotAID, _ := platform.StablePathIdentity(rjs[0].BackupPath)
			gotB, _ := os.ReadFile(rjs[0].PartPath)
			if string(gotC) != string(thirdC) || string(gotA) != string(origA) || gotAID != origID || string(gotB) != string(partB) {
				Shutdown(a, ctx)
				t.Fatalf("pass %d: candidates not preserved: C=%q A=%q B=%q", pass, string(gotC), string(gotA), string(gotB))
			}
			if !a.paths.IsTargetReserved(target) || !a.paths.IsTargetReserved(rjs[0].BackupPath) {
				Shutdown(a, ctx)
				t.Fatalf("pass %d: unresolved paths not reserved", pass)
			}
			if err := a.ClearLocalData(); err == nil {
				Shutdown(a, ctx)
				t.Fatalf("pass %d: ClearLocalData succeeded despite unresolved replace journal", pass)
			}
			Shutdown(a, ctx)
		}
		assertUnrelatedBakIntact(t, unrelatedBak)
	})

	for _, stage := range []string{"after_publish_b", "after_commit_before_cleanup"} {
		t.Run("Crash_"+stage+"_ReconcilesCompletionOnceAndCleansOwnedA", func(t *testing.T) {
			_, dbPath, dlDir, target, unrelatedBak, _ := setupFixture(t)
			runCrashChild(t, stage, dbPath, dlDir, srv.URL)

			for pass := 1; pass <= 2; pass++ {
				a := reopenRC01App(t, dbPath)
				jobs, _ := a.store.ListJobs(ctx)
				if len(jobs) != 1 || jobs[0].State != transfer.StateCompleted {
					Shutdown(a, ctx)
					t.Fatalf("pass %d: jobs = %+v, want 1 Completed", pass, jobs)
				}
				rjs, _ := a.store.ListReplaceJournals(ctx)
				if len(rjs) != 0 {
					Shutdown(a, ctx)
					t.Fatalf("pass %d: replace journals = %d, want 0", pass, len(rjs))
				}
				intents, _ := a.store.ListCleanupIntents(ctx)
				if len(intents) != 0 {
					Shutdown(a, ctx)
					t.Fatalf("pass %d: cleanup intents = %d, want 0", pass, len(intents))
				}
				gotB, err := os.ReadFile(target)
				if err != nil || string(gotB) != string(partB) {
					Shutdown(a, ctx)
					t.Fatalf("pass %d: target bytes = %q err=%v, want %q", pass, string(gotB), err, string(partB))
				}
				if stats := a.GetLifetimeStats(); stats.TotalFiles != 1 {
					Shutdown(a, ctx)
					t.Fatalf("pass %d: TotalFiles = %d, want 1 (never double-counted)", pass, stats.TotalFiles)
				}
				Shutdown(a, ctx)
			}
			assertUnrelatedBakIntact(t, unrelatedBak)
		})
	}

	t.Run("JournalDBWriteFailureAbortsBeforeAnyFilesystemMutation", func(t *testing.T) {
		_, dbPath, dlDir, target, _, origID := setupFixture(t)
		a := reopenRC01App(t, dbPath)
		defer Shutdown(a, ctx)
		a.driveCli.BaseURL = srv.URL
		a.driveCli.UploadBaseURL = srv.URL
		publishSyntheticAccount(t, a, "principal-A", "tok-A")

		c, err := a.CheckDownloadConflict(dlDir, "report.txt")
		if err != nil || !c.Exists || c.ApprovalToken == "" {
			t.Fatalf("CheckDownloadConflict() = %+v err=%v", c, err)
		}

		// Inject a SQLite trigger that fails INSERT into replace_journals.
		rawDB, err := sql.Open("sqlite", dbPath)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := rawDB.ExecContext(ctx, `CREATE TRIGGER fail_rj BEFORE INSERT ON replace_journals BEGIN SELECT RAISE(ABORT, 'injected journal write failure'); END;`); err != nil {
			_ = rawDB.Close()
			t.Fatal(err)
		}
		_ = rawDB.Close()

		jv, err := a.EnqueueDownloadWithPolicy("rf-rc01", dlDir, "replace", c.ApprovalToken)
		if err != nil {
			t.Fatal(err)
		}
		waitUntil(t, 5*time.Second, "job to fail cleanly on journal write error", func() bool {
			j, gerr := a.store.GetJob(ctx, transfer.JobID(jv.ID))
			return gerr == nil && j.State == transfer.StateFailedRecoverable && !a.manager.HasRunnable()
		})
		gotA, _ := os.ReadFile(target)
		gotID, _ := platform.StablePathIdentity(target)
		if string(gotA) != string(origA) || gotID != origID {
			t.Fatalf("target A mutated despite journal write failure: data=%q id=%s", string(gotA), gotID)
		}
	})
}

func TestReplaceBackupCleanupFailure(t *testing.T) {
	ctx := context.Background()
	origA := []byte("ORIGINAL-FILE-A")
	partB := []byte("VERIFIED-PART-B")

	srv := newRC01DriveServer(partB)
	defer srv.Close()

	dir := t.TempDir()
	dbPath := filepath.Join(dir, "rc01_cleanup.db")
	dlDir := filepath.Join(dir, "dl")
	if err := os.MkdirAll(dlDir, 0o755); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(dlDir, "report.txt")
	if err := os.WriteFile(target, origA, 0o600); err != nil {
		t.Fatal(err)
	}

	a := reopenRC01App(t, dbPath)
	defer Shutdown(a, ctx)
	a.driveCli.BaseURL = srv.URL
	a.driveCli.UploadBaseURL = srv.URL
	publishSyntheticAccount(t, a, "principal-A", "tok-A")

	var (
		mu         sync.Mutex
		lockHandle *os.File
		backupPath string
	)
	a.mu.Lock()
	a.onDownloadFinalizeStep = func(id transfer.JobID, step string) {
		if step == "after_commit_before_cleanup" {
			rj, err := a.store.GetReplaceJournal(ctx, id)
			if err == nil && rj != nil {
				// Lock backupPath (os.Open on Windows omits FILE_SHARE_DELETE) so disposal fails.
				f, oerr := os.Open(rj.BackupPath)
				if oerr == nil {
					mu.Lock()
					lockHandle = f
					backupPath = rj.BackupPath
					mu.Unlock()
				}
			}
		}
	}
	a.mu.Unlock()

	c, err := a.CheckDownloadConflict(dlDir, "report.txt")
	if err != nil || !c.Exists || c.ApprovalToken == "" {
		Shutdown(a, ctx)
		t.Fatalf("CheckDownloadConflict() = %+v err=%v", c, err)
	}
	jv, err := a.EnqueueDownloadWithPolicy("rf-rc01", dlDir, "replace", c.ApprovalToken)
	if err != nil {
		Shutdown(a, ctx)
		t.Fatal(err)
	}
	waitUntil(t, 5*time.Second, "job to complete with durable backup cleanup record", func() bool {
		j, gerr := a.store.GetJob(ctx, transfer.JobID(jv.ID))
		if gerr == nil && j.State != transfer.StateQueued && j.State != transfer.StatePreparing && j.State != transfer.StateTransferring && j.State != transfer.StateVerifying && !a.manager.HasRunnable() {
			if j.State != transfer.StateCompleted {
				t.Fatalf("unexpected terminal/non-runnable state = %s (%s: %s)", j.State, j.ErrorCategory, j.SanitizedError)
			}
			return true
		}
		return false
	})

	// B is published and Completed; backup A is still locked and recorded in cleanup_intents.
	gotB, err := os.ReadFile(target)
	if err != nil || string(gotB) != string(partB) {
		Shutdown(a, ctx)
		t.Fatalf("target B = %q err=%v, want %q", string(gotB), err, string(partB))
	}
	intents, err := a.store.ListCleanupIntents(ctx)
	if err != nil || len(intents) != 1 || intents[0].PartPath == "" || intents[0].PartIdentity == "" {
		Shutdown(a, ctx)
		t.Fatalf("expected 1 durable cleanup intent for locked backup, got %+v err=%v", intents, err)
	}
	if err := a.ClearLocalData(); err == nil {
		Shutdown(a, ctx)
		t.Fatal("ClearLocalData succeeded while backup cleanup intent was pending")
	}
	Shutdown(a, ctx)

	// Unlock backup A and reopen app: startup cleanup must retry by exact identity and clear the intent.
	mu.Lock()
	if lockHandle != nil {
		_ = lockHandle.Close()
		lockHandle = nil
	}
	savedBackup := backupPath
	mu.Unlock()

	a2 := reopenRC01App(t, dbPath)
	defer Shutdown(a2, ctx)
	if rem, err := a2.store.ListCleanupIntents(ctx); err != nil || len(rem) != 0 {
		t.Fatalf("cleanup intents after unlock+restart = %+v err=%v, want 0", rem, err)
	}
	if savedBackup != "" {
		if _, err := os.Lstat(savedBackup); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("backup file still exists after retry cleanup: stat err=%v", err)
		}
	}
	if stats := a2.GetLifetimeStats(); stats.TotalFiles != 1 {
		t.Fatalf("TotalFiles after restart = %d, want 1 (never double-counted)", stats.TotalFiles)
	}
}
