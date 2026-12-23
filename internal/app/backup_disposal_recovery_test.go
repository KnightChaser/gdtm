package app

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/KnightChaser/gdtm/internal/checkpoint"
	"github.com/KnightChaser/gdtm/internal/platform"
	"github.com/KnightChaser/gdtm/internal/transfer"
)

// TEST-03: Deferred cleanup recovery preserves an in-place modified backup across repeated restarts.
func TestDeferredBackupCleanupPreservesModifiedFile(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "gdtm.db")
	backup := filepath.Join(dir, "report.txt.gdtm.bak.1")
	origBytes := []byte("ORIGINAL-BACKUP-A")
	if err := os.WriteFile(backup, origBytes, 0o600); err != nil {
		t.Fatal(err)
	}
	ident, err := platform.CaptureTargetIdentity(backup)
	if err != nil {
		t.Fatalf("CaptureTargetIdentity(backup) = %v", err)
	}

	// Persist a realistic deferred replacement backup cleanup intent.
	a0 := reopenRC01App(t, dbPath)
	intent := checkpoint.CleanupIntent{
		JobID:        replaceBackupIntentID("job-def-1"),
		PartPath:     backup,
		PartIdentity: ident.StableID,
		PartSize:     ident.Size,
		PartModTime:  ident.ModTimeUnix,
		LastError:    "sharing violation during initial disposal",
		CreatedAt:    time.Now().UTC(),
	}
	if err := a0.store.CommitRemovalWithIntents(ctx, nil, []checkpoint.CleanupIntent{intent}); err != nil {
		Shutdown(a0, ctx)
		t.Fatal(err)
	}
	Shutdown(a0, ctx)

	// Modify backup A in place without changing its NTFS file identity.
	f, err := os.OpenFile(backup, os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString("-USER-EDITED"); err != nil {
		_ = f.Close()
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	afterID, err := platform.StablePathIdentity(backup)
	if err != nil || afterID != ident.StableID {
		t.Fatalf("expected NTFS file identity unchanged after in-place edit: before=%q after=%q err=%v", ident.StableID, afterID, err)
	}
	wantBytes := append(append([]byte(nil), origBytes...), []byte("-USER-EDITED")...)

	// Repeat startup recovery twice: modified backup MUST survive and obligation MUST stay recorded.
	for attempt := 1; attempt <= 2; attempt++ {
		a := reopenRC01App(t, dbPath)
		gotBytes, readErr := os.ReadFile(backup)
		if readErr != nil || string(gotBytes) != string(wantBytes) {
			Shutdown(a, ctx)
			t.Fatalf("reopen #%d: modified backup deleted or altered: (%q, %v)", attempt, gotBytes, readErr)
		}
		intents, listErr := a.store.ListCleanupIntents(ctx)
		if listErr != nil || len(intents) != 1 || intents[0].JobID != replaceBackupIntentID("job-def-1") {
			Shutdown(a, ctx)
			t.Fatalf("reopen #%d: cleanup intent not preserved: (%+v, %v)", attempt, intents, listErr)
		}
		st := a.GetRecoveryStatus()
		if st.PendingCount != 1 || st.Reason == "" {
			Shutdown(a, ctx)
			t.Fatalf("reopen #%d: RecoveryStatus = %+v, want PendingCount=1 and non-empty Reason", attempt, st)
		}
		Shutdown(a, ctx)
	}
}

// TEST-04 & TEST-06 (app layer): Normal post-completion disposal rejects an in-place modified
// backup while keeping the download Completed and recording a durable cleanup intent;
// unmodified deferred backups (both non-empty and zero-byte) and ordinary .part cleanup succeed.
func TestBackupCleanupNormalCompletionPreservesModifiedBackup(t *testing.T) {
	ctx := context.Background()
	origA := []byte("ORIGINAL-CONTENT-A")
	newB := []byte("NEW-DOWNLOADED-CONTENT-B-1234567890")
	srv := newRC01DriveServer(newB)
	defer srv.Close()

	dir := t.TempDir()
	dbPath := filepath.Join(dir, "gdtm_normal_disposal.db")
	dlDir := filepath.Join(dir, "dl")
	if err := os.MkdirAll(dlDir, 0o755); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(dlDir, "report.txt")
	if err := os.WriteFile(target, origA, 0o600); err != nil {
		t.Fatal(err)
	}

	a := reopenRC01App(t, dbPath)
	a.driveCli.BaseURL = srv.URL
	a.driveCli.UploadBaseURL = srv.URL
	publishSyntheticAccount(t, a, "principal-A", "tok-A")

	var (
		mu         sync.Mutex
		backupPath string
		modErr     error
	)
	a.mu.Lock()
	a.onDownloadFinalizeStep = func(id transfer.JobID, step string) {
		if step == "after_commit_before_cleanup" {
			rj, err := a.store.GetReplaceJournal(ctx, id)
			if err == nil && rj != nil {
				f, oerr := os.OpenFile(rj.BackupPath, os.O_WRONLY|os.O_APPEND, 0o600)
				if oerr == nil {
					_, werr := f.WriteString("-MODIFIED-BEFORE-DISPOSAL")
					cerr := f.Close()
					mu.Lock()
					backupPath = rj.BackupPath
					if werr != nil {
						modErr = werr
					} else {
						modErr = cerr
					}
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
	waitUntil(t, 5*time.Second, "download to remain Completed with preserved modified backup", func() bool {
		j, gerr := a.store.GetJob(ctx, transfer.JobID(jv.ID))
		if gerr == nil && j.State != transfer.StateQueued && j.State != transfer.StatePreparing && j.State != transfer.StateTransferring && j.State != transfer.StateVerifying && !a.manager.HasRunnable() {
			if j.State != transfer.StateCompleted {
				t.Fatalf("download was converted away from Completed: state=%s (%s: %s)", j.State, j.ErrorCategory, j.SanitizedError)
			}
			return true
		}
		return false
	})

	mu.Lock()
	bp := backupPath
	me := modErr
	mu.Unlock()
	if bp == "" || me != nil {
		Shutdown(a, ctx)
		t.Fatalf("failed to modify backup in hook: backupPath=%q err=%v", bp, me)
	}

	// Destination MUST contain published B.
	if gotB, err := os.ReadFile(target); err != nil || string(gotB) != string(newB) {
		Shutdown(a, ctx)
		t.Fatalf("destination B altered or missing: (%q, %v)", gotB, err)
	}
	// Modified backup A MUST survive intact.
	wantA := string(origA) + "-MODIFIED-BEFORE-DISPOSAL"
	if gotA, err := os.ReadFile(bp); err != nil || string(gotA) != wantA {
		Shutdown(a, ctx)
		t.Fatalf("modified backup A deleted or altered: (%q, %v), want %q", gotA, err, wantA)
	}
	// Durable cleanup intent and visible RecoveryStatus MUST be present.
	intents, err := a.store.ListCleanupIntents(ctx)
	if err != nil || len(intents) != 1 || intents[0].JobID != replaceBackupIntentID(transfer.JobID(jv.ID)) {
		Shutdown(a, ctx)
		t.Fatalf("expected 1 durable backup cleanup intent, got %+v err=%v", intents, err)
	}
	if st := a.GetRecoveryStatus(); st.PendingCount != 1 || st.Reason == "" {
		Shutdown(a, ctx)
		t.Fatalf("expected visible RecoveryStatus with PendingCount=1, got %+v", st)
	}
	Shutdown(a, ctx)

	// Restarting MUST still preserve the modified backup and keep the cleanup intent.
	a2 := reopenRC01App(t, dbPath)
	defer Shutdown(a2, ctx)
	if gotA, err := os.ReadFile(bp); err != nil || string(gotA) != wantA {
		t.Fatalf("after restart: modified backup A deleted or altered: (%q, %v)", gotA, err)
	}
	if st := a2.GetRecoveryStatus(); st.PendingCount != 1 {
		t.Fatalf("after restart: RecoveryStatus = %+v, want PendingCount=1", st)
	}
}

func TestDeferredBackupCleanupSucceedsForValidBackupsAndOrdinaryParts(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "gdtm_valid_deferred.db")

	nonEmptyBak := filepath.Join(dir, "valid.bak")
	zeroByteBak := filepath.Join(dir, "empty.bak")
	ordinaryPart := filepath.Join(dir, "download.part")

	if err := os.WriteFile(nonEmptyBak, []byte("unmodified-backup"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(zeroByteBak, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(ordinaryPart, []byte("partial-download-bytes"), 0o600); err != nil {
		t.Fatal(err)
	}

	idNonEmpty, err := platform.CaptureTargetIdentity(nonEmptyBak)
	if err != nil {
		t.Fatal(err)
	}
	idZero, err := platform.CaptureTargetIdentity(zeroByteBak)
	if err != nil {
		t.Fatal(err)
	}
	idPart, err := platform.StablePathIdentity(ordinaryPart)
	if err != nil {
		t.Fatal(err)
	}

	a0 := reopenRC01App(t, dbPath)
	intents := []checkpoint.CleanupIntent{
		{
			JobID:        replaceBackupIntentID("job-valid-1"),
			PartPath:     nonEmptyBak,
			PartIdentity: idNonEmpty.StableID,
			PartSize:     idNonEmpty.Size,
			PartModTime:  idNonEmpty.ModTimeUnix,
			CreatedAt:    time.Now().UTC(),
		},
		{
			JobID:        replaceBackupIntentID("job-valid-zero"),
			PartPath:     zeroByteBak,
			PartIdentity: idZero.StableID,
			PartSize:     0,
			PartModTime:  idZero.ModTimeUnix,
			CreatedAt:    time.Now().UTC(),
		},
		{
			JobID:        "job-ordinary-part",
			PartPath:     ordinaryPart,
			PartIdentity: idPart,
			PartSize:     22,
			PartModTime:  0, // ordinary .part cleanup does not require PartModTime
			CreatedAt:    time.Now().UTC(),
		},
	}
	if err := a0.store.CommitRemovalWithIntents(ctx, nil, intents); err != nil {
		Shutdown(a0, ctx)
		t.Fatal(err)
	}
	Shutdown(a0, ctx)

	a1 := reopenRC01App(t, dbPath)
	defer Shutdown(a1, ctx)

	for _, p := range []string{nonEmptyBak, zeroByteBak, ordinaryPart} {
		if _, err := os.Lstat(p); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("expected %s to be deleted during deferred cleanup, err=%v", p, err)
		}
	}
	rem, err := a1.store.ListCleanupIntents(ctx)
	if err != nil || len(rem) != 0 {
		t.Fatalf("expected 0 remaining cleanup intents, got %+v err=%v", rem, err)
	}
	if st := a1.GetRecoveryStatus(); st.PendingCount != 0 || st.Unknown || st.Reason != "" {
		t.Fatalf("expected clean RecoveryStatus, got %+v", st)
	}
}
