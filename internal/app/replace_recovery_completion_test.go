package app

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/KnightChaser/gdtm/internal/platform"
	"github.com/KnightChaser/gdtm/internal/transfer"
)

func TestReplaceRecoveryRequiresDurableCompletion(t *testing.T) {
	ctx := context.Background()
	origA := []byte("ORIGINAL-FILE-A!")
	partB := []byte("VERIFIED-PART-B!")
	sumB := sha256.Sum256(partB)
	digestB := hex.EncodeToString(sumB[:])

	setupPublishedFixture := func(t *testing.T, jobID transfer.JobID, createJob bool, jobState transfer.State, jobLocalOverride string) (dbPath, target, part, backup string, rj transfer.ReplaceJournal) {
		t.Helper()
		dir := t.TempDir()
		dbPath = filepath.Join(dir, "gdtm.db")
		target = filepath.Join(dir, "report.txt")
		part = target + ".gdtm.part"
		backup = target + ".gdtm.bak.1"

		if err := os.WriteFile(target, partB, 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(backup, origA, 0o600); err != nil {
			t.Fatal(err)
		}

		partID, err := platform.StablePathIdentity(target)
		if err != nil {
			t.Fatal(err)
		}
		origID, err := platform.StablePathIdentity(backup)
		if err != nil {
			t.Fatal(err)
		}
		bInfo, err := os.Lstat(backup)
		if err != nil {
			t.Fatal(err)
		}

		a := reopenRC01App(t, dbPath)
		now := time.Now().UTC()
		if createJob {
			lp := target
			if jobLocalOverride != "" {
				lp = jobLocalOverride
			}
			if err := a.store.CreateJob(ctx, &transfer.Job{
				ID:             jobID,
				Direction:      transfer.DirectionDownload,
				AccountID:      "principal-A",
				LocalPath:      lp,
				PartPath:       part,
				OriginalName:   filepath.Base(lp),
				TotalBytes:     int64(len(partB)),
				ChunkSize:      4 << 20,
				State:          jobState,
				SourceChecksum: digestB,
				CreatedAt:      now,
				UpdatedAt:      now,
			}); err != nil {
				Shutdown(a, ctx)
				t.Fatal(err)
			}
		}
		rj = transfer.ReplaceJournal{
			JobID:          jobID,
			TargetPath:     target,
			BackupPath:     backup,
			PartPath:       part,
			OrigIdentity:   origID,
			OrigSize:       bInfo.Size(),
			OrigModTime:    bInfo.ModTime().UTC().UnixNano(),
			PartIdentity:   partID,
			VerifiedDigest: digestB,
			VerifiedSize:   int64(len(partB)),
			Phase:          transfer.ReplacePhaseIntent,
			CreatedAt:      now,
			UpdatedAt:      now,
		}
		if err := a.store.SaveReplaceJournal(ctx, rj); err != nil {
			Shutdown(a, ctx)
			t.Fatal(err)
		}
		Shutdown(a, ctx)
		return dbPath, target, part, backup, rj
	}

	assertEvidencePreserved := func(t *testing.T, a *App, jobID transfer.JobID, target, backup string, wantBackup []byte) {
		t.Helper()
		gotA, errA := os.ReadFile(backup)
		if errA != nil || string(gotA) != string(wantBackup) {
			t.Fatalf("backup A not preserved: (%q, %v), want %q", gotA, errA, wantBackup)
		}
		gotB, errB := os.ReadFile(target)
		if errB != nil || string(gotB) != string(partB) {
			t.Fatalf("target B not preserved: (%q, %v)", gotB, errB)
		}
		rj, err := a.store.GetReplaceJournal(ctx, jobID)
		if err != nil || rj == nil || rj.Phase != transfer.ReplacePhaseRecoveryRequired {
			t.Fatalf("journal not retained in recovery_required: (%+v, %v)", rj, err)
		}
		if intents, err := a.store.ListCleanupIntents(ctx); err != nil || len(intents) != 0 {
			t.Fatalf("deferred cleanup scheduled without completion proof: (%d, %v)", len(intents), err)
		}
	}

	t.Run("MissingJobRow_PreservesAAndB_NoDisposal", func(t *testing.T) {
		dbPath, target, _, backup, _ := setupPublishedFixture(t, "j-missing", false, "", "")
		a := reopenRC01App(t, dbPath)
		defer Shutdown(a, ctx)
		assertEvidencePreserved(t, a, "j-missing", target, backup, origA)
	})

	t.Run("TransientReadFailure_PreservesAAndB_ThenRetriesCleanly", func(t *testing.T) {
		dbPath, target, _, backup, _ := setupPublishedFixture(t, "j-readfail", true, transfer.StateVerifying, "")

		a1 := NewApp()
		a1.ctx = ctx
		a1.emit = func(context.Context, string, ...any) {}
		a1.protector = testSecrets{}
		a1.getJobLookup = func(context.Context, transfer.JobID) (*transfer.Job, error) {
			return nil, errors.New("injected transient GetJob failure")
		}
		if err := a1.initWithDBPath(ctx, dbPath); err != nil {
			t.Fatal(err)
		}
		assertEvidencePreserved(t, a1, "j-readfail", target, backup, origA)
		Shutdown(a1, ctx)

		// Reopen #1 without fault: RecoverInterruptedJobs preserved Verifying while the journal
		// existed, so startup reconciliation retries automatically and completes cleanly!
		a2 := reopenRC01App(t, dbPath)
		if _, err := os.Stat(backup); !errors.Is(err, os.ErrNotExist) {
			Shutdown(a2, ctx)
			t.Fatalf("backup A still exists after confirmed completion retry: %v", err)
		}
		if j, err := a2.store.GetJob(ctx, "j-readfail"); err != nil || j.State != transfer.StateCompleted {
			Shutdown(a2, ctx)
			t.Fatalf("job after retry reopen = (%+v, %v), want Completed", j, err)
		}
		stats1 := a2.GetLifetimeStats()
		Shutdown(a2, ctx)

		// Reopen #2: idempotent no-op, exact same single completion count and 0 cleanup intents.
		a3 := reopenRC01App(t, dbPath)
		defer Shutdown(a3, ctx)
		stats2 := a3.GetLifetimeStats()
		if stats1.DownloadedFiles != 1 || stats2.DownloadedFiles != 1 {
			t.Fatalf("stats across two reopens = (%+v, %+v), want 1 file each", stats1, stats2)
		}
		if intents, err := a3.store.ListCleanupIntents(ctx); err != nil || len(intents) != 0 {
			t.Fatalf("cleanup_intents after two reopens = (%d, %v), want 0", len(intents), err)
		}
	})

	t.Run("CancelledJob_NeverConvertedToCompleted_PreservesAAndB", func(t *testing.T) {
		dbPath, target, _, backup, _ := setupPublishedFixture(t, "j-cancelled", true, transfer.StateCancelled, "")
		a := reopenRC01App(t, dbPath)
		defer Shutdown(a, ctx)
		assertEvidencePreserved(t, a, "j-cancelled", target, backup, origA)
		if j, err := a.store.GetJob(ctx, "j-cancelled"); err != nil || j.State != transfer.StateCancelled {
			t.Fatalf("cancelled job mutated to %+v (err=%v)", j, err)
		}
	})

	t.Run("InconsistentOwnership_PreservesAAndB", func(t *testing.T) {
		otherPath := filepath.Join(t.TempDir(), "different.txt")
		dbPath, target, _, backup, _ := setupPublishedFixture(t, "j-mismatch", true, transfer.StateVerifying, otherPath)
		a := reopenRC01App(t, dbPath)
		defer Shutdown(a, ctx)
		assertEvidencePreserved(t, a, "j-mismatch", target, backup, origA)
	})

	t.Run("CompletionWriteFailure_AndZeroRowWrite_PreserveAAndB_ThenRetry", func(t *testing.T) {
		dbPath, target, _, backup, _ := setupPublishedFixture(t, "j-writefail", true, transfer.StateVerifying, "")

		// 1. Injected write error during reconcileReplaceJournals.
		a1 := NewApp()
		a1.ctx = ctx
		a1.emit = func(context.Context, string, ...any) {}
		a1.protector = testSecrets{}
		a1.updateJobStateFn = func(context.Context, transfer.JobID, transfer.State, string, string) error {
			return errors.New("injected sqlite write error")
		}
		if err := a1.initWithDBPath(ctx, dbPath); err != nil {
			t.Fatal(err)
		}
		assertEvidencePreserved(t, a1, "j-writefail", target, backup, origA)

		// 2. Simulated zero-row write (returns nil without changing DB state) -> re-read must catch it!
		a1.updateJobStateFn = func(context.Context, transfer.JobID, transfer.State, string, string) error {
			return nil // affected 0 rows
		}
		if err := a1.reconcileReplaceJournals(ctx, a1.store, a1.paths); err == nil {
			t.Fatal("reconcileReplaceJournals(zero-row write) = nil, want recovery error")
		}
		assertEvidencePreserved(t, a1, "j-writefail", target, backup, origA)
		Shutdown(a1, ctx)
	})

	t.Run("ModifiedBackupMetadata_PreservesBackupAndQuarantines", func(t *testing.T) {
		dbPath, target, _, backup, _ := setupPublishedFixture(t, "j-modbak", true, transfer.StateVerifying, "")

		// Modify backup A in-place (preserving NTFS file identity while altering size/content).
		f, err := os.OpenFile(backup, os.O_WRONLY|os.O_APPEND, 0o600)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = f.WriteString("-MODIFIED")
		_ = f.Close()
		wantModBackup := append(append([]byte(nil), origA...), []byte("-MODIFIED")...)

		a := reopenRC01App(t, dbPath)
		defer Shutdown(a, ctx)
		assertEvidencePreserved(t, a, "j-modbak", target, backup, wantModBackup)
	})

	t.Run("SuccessAndTwoReopens_SingleCompletionNoDuplicateCleanup", func(t *testing.T) {
		dbPath, target, _, backup, _ := setupPublishedFixture(t, "j-ok", true, transfer.StateVerifying, "")

		// Reopen #1: completes durably, disposes A, deletes journal, records lifetime stats once.
		a1 := reopenRC01App(t, dbPath)
		if j, err := a1.store.GetJob(ctx, "j-ok"); err != nil || j.State != transfer.StateCompleted {
			Shutdown(a1, ctx)
			t.Fatalf("reopen1 job = (%+v, %v), want Completed", j, err)
		}
		if _, err := os.Stat(backup); !errors.Is(err, os.ErrNotExist) {
			Shutdown(a1, ctx)
			t.Fatalf("reopen1 backup A still exists: %v", err)
		}
		if gotB, err := os.ReadFile(target); err != nil || string(gotB) != string(partB) {
			Shutdown(a1, ctx)
			t.Fatalf("reopen1 target B = (%q, %v)", gotB, err)
		}
		if rjs, err := a1.store.ListReplaceJournals(ctx); err != nil || len(rjs) != 0 {
			Shutdown(a1, ctx)
			t.Fatalf("reopen1 journals = (%d, %v), want 0", len(rjs), err)
		}
		if intents, err := a1.store.ListCleanupIntents(ctx); err != nil || len(intents) != 0 {
			Shutdown(a1, ctx)
			t.Fatalf("reopen1 cleanup_intents = (%d, %v), want 0", len(intents), err)
		}
		stats1 := a1.GetLifetimeStats()
		if stats1.DownloadedFiles != 1 || stats1.DownloadedBytes != int64(len(partB)) {
			Shutdown(a1, ctx)
			t.Fatalf("reopen1 stats = %+v, want 1 file / %d bytes", stats1, len(partB))
		}
		Shutdown(a1, ctx)

		// Reopen #2: idempotent no-op, exact same single completion count and 0 cleanup rows.
		a2 := reopenRC01App(t, dbPath)
		defer Shutdown(a2, ctx)
		stats2 := a2.GetLifetimeStats()
		if stats2.DownloadedFiles != 1 || stats2.DownloadedBytes != int64(len(partB)) {
			t.Fatalf("reopen2 stats = %+v, want 1 file / %d bytes (no double count)", stats2, len(partB))
		}
		if intents, err := a2.store.ListCleanupIntents(ctx); err != nil || len(intents) != 0 {
			t.Fatalf("reopen2 cleanup_intents = (%d, %v), want 0", len(intents), err)
		}
	})
}
