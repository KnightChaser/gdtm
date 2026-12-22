package app

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/KnightChaser/gdtm/internal/platform"
	"github.com/KnightChaser/gdtm/internal/transfer"
)

func seedRecoveryJobAndJournal(t *testing.T, a *App, id transfer.JobID, targetPath, partPath, backupPath, phase string) (origID, partID string) {
	t.Helper()
	ctx := context.Background()
	now := time.Now().UTC()
	var err error
	if backupPath != "" {
		origID, err = platform.StablePathIdentity(backupPath)
		if err != nil {
			t.Fatalf("StablePathIdentity(backup): %v", err)
		}
	}
	if partPath != "" {
		partID, err = platform.StablePathIdentity(partPath)
		if err != nil {
			t.Fatalf("StablePathIdentity(part): %v", err)
		}
	}
	job := &transfer.Job{
		ID:                id,
		Direction:         transfer.DirectionDownload,
		AccountID:         "principal-A",
		LocalPath:         targetPath,
		LocalFileIdentity: partID,
		PartPath:          partPath,
		OriginalName:      filepath.Base(targetPath),
		TotalBytes:        16,
		ChunkSize:         4 << 20,
		State:             transfer.StateActionRequired,
		CreatedAt:         now,
		UpdatedAt:         now,
	}
	if err := a.store.CreateJob(ctx, job); err != nil {
		t.Fatalf("CreateJob(%s): %v", id, err)
	}
	rj := transfer.ReplaceJournal{
		JobID:          id,
		TargetPath:     targetPath,
		BackupPath:     backupPath,
		PartPath:       partPath,
		OrigIdentity:   origID,
		PartIdentity:   partID,
		VerifiedDigest: "deadbeef",
		VerifiedSize:   16,
		Phase:          phase,
		CreatedAt:      now,
		UpdatedAt:      now,
	}
	if err := a.store.SaveReplaceJournal(ctx, rj); err != nil {
		t.Fatalf("SaveReplaceJournal(%s): %v", id, err)
	}
	return origID, partID
}

func TestRemoveRejectsUnresolvedReplaceJournal(t *testing.T) {
	ctx := context.Background()

	phases := []string{
		transfer.ReplacePhaseIntent,
		transfer.ReplacePhaseCommitted,
		transfer.ReplacePhaseRecoveryRequired,
	}

	for _, phase := range phases {
		phase := phase
		t.Run("SingleRemove_Blocked_"+string(phase), func(t *testing.T) {
			dir := t.TempDir()
			dbPath := filepath.Join(dir, "gdtm.db")
			target := filepath.Join(dir, "report.txt")
			part := target + ".gdtm.part"
			backup := target + ".gdtm.bak.1"
			_ = os.WriteFile(part, []byte("PART-B-16-BYTES!"), 0o600)
			_ = os.WriteFile(backup, []byte("ORIG-A-16-BYTES!"), 0o600)

			a := reopenRC01App(t, dbPath)
			defer Shutdown(a, ctx)
			publishSyntheticAccount(t, a, "principal-A", "tok-A")

			seedRecoveryJobAndJournal(t, a, "rj-job", target, part, backup, phase)

			err := a.RemoveJob("rj-job")
			if !errors.Is(err, transfer.ErrRecoveryRequired) {
				t.Fatalf("RemoveJob(phase=%s) = %v, want ErrRecoveryRequired", phase, err)
			}

			// Job, journal, files, and zero cleanup intents must be preserved.
			if j, gerr := a.store.GetJob(ctx, "rj-job"); gerr != nil || j.State != transfer.StateActionRequired {
				t.Fatalf("job after rejected remove = (%+v, %v), want ActionRequired", j, gerr)
			}
			if rj, rerr := a.store.GetReplaceJournal(ctx, "rj-job"); rerr != nil || rj == nil {
				t.Fatalf("journal after rejected remove = (%+v, %v), want preserved", rj, rerr)
			}
			if intents, ierr := a.store.ListCleanupIntents(ctx); ierr != nil || len(intents) != 0 {
				t.Fatalf("cleanup_intents after rejected remove = (%d, %v), want 0", len(intents), ierr)
			}
			if gotB, err := os.ReadFile(part); err != nil || string(gotB) != "PART-B-16-BYTES!" {
				t.Fatalf("part file altered or deleted: (%q, %v)", gotB, err)
			}
			if gotA, err := os.ReadFile(backup); err != nil || string(gotA) != "ORIG-A-16-BYTES!" {
				t.Fatalf("backup file altered or deleted: (%q, %v)", gotA, err)
			}
		})
	}

	t.Run("SingleRemove_DBLookupFailureTreatedAsUnsafe", func(t *testing.T) {
		dir := t.TempDir()
		dbPath := filepath.Join(dir, "gdtm.db")
		target := filepath.Join(dir, "report.txt")
		part := target + ".gdtm.part"
		_ = os.WriteFile(part, []byte("PART-B-16-BYTES!"), 0o600)

		a := reopenRC01App(t, dbPath)
		defer Shutdown(a, ctx)
		publishSyntheticAccount(t, a, "principal-A", "tok-A")

		now := time.Now().UTC()
		partID, _ := platform.StablePathIdentity(part)
		_ = a.store.CreateJob(ctx, &transfer.Job{
			ID: "rj-err", Direction: transfer.DirectionDownload, AccountID: "principal-A",
			LocalPath: target, LocalFileIdentity: partID, PartPath: part, OriginalName: "report.txt",
			TotalBytes: 16, ChunkSize: 4 << 20, State: transfer.StatePaused, CreatedAt: now, UpdatedAt: now,
		})
		a.getReplaceJournalLookup = func(context.Context, transfer.JobID) (*transfer.ReplaceJournal, error) {
			return nil, errors.New("injected sqlite read error")
		}
		if err := a.RemoveJob("rj-err"); !errors.Is(err, transfer.ErrRecoveryRequired) {
			t.Fatalf("RemoveJob(journal lookup error) = %v, want ErrRecoveryRequired", err)
		}
		if _, err := a.store.GetJob(ctx, "rj-err"); err != nil {
			t.Fatalf("job deleted despite lookup error: %v", err)
		}
		if _, err := os.Stat(part); err != nil {
			t.Fatalf("part deleted despite lookup error: %v", err)
		}
	})

	t.Run("SingleRemove_SucceedsAfterGenuineResolution", func(t *testing.T) {
		dir := t.TempDir()
		dbPath := filepath.Join(dir, "gdtm.db")
		target := filepath.Join(dir, "report.txt")
		part := target + ".gdtm.part"
		backup := target + ".gdtm.bak.1"
		_ = os.WriteFile(part, []byte("PART-B-16-BYTES!"), 0o600)
		_ = os.WriteFile(backup, []byte("ORIG-A-16-BYTES!"), 0o600)

		a := reopenRC01App(t, dbPath)
		defer Shutdown(a, ctx)
		publishSyntheticAccount(t, a, "principal-A", "tok-A")

		seedRecoveryJobAndJournal(t, a, "rj-resolve", target, part, backup, transfer.ReplacePhaseRecoveryRequired)
		if err := a.RemoveJob("rj-resolve"); !errors.Is(err, transfer.ErrRecoveryRequired) {
			t.Fatalf("RemoveJob(before resolution) = %v, want ErrRecoveryRequired", err)
		}

		// Genuine durable resolution removes the journal row.
		if err := a.store.DeleteReplaceJournal(ctx, "rj-resolve"); err != nil {
			t.Fatalf("DeleteReplaceJournal() = %v", err)
		}
		if err := a.RemoveJob("rj-resolve"); err != nil {
			t.Fatalf("RemoveJob(after resolution) = %v, want nil", err)
		}
		if jobs, err := a.ListJobs(); err != nil || len(jobs) != 0 {
			t.Fatalf("ListJobs() after resolved remove = (%d, %v), want 0", len(jobs), err)
		}
	})
}

func TestBulkRemoveRejectsUnresolvedReplaceJournal(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "gdtm.db")
	safePart := filepath.Join(dir, "safe.bin.gdtm.part")
	blockedTarget := filepath.Join(dir, "blocked.bin")
	blockedPart := blockedTarget + ".gdtm.part"
	blockedBackup := blockedTarget + ".gdtm.bak.1"
	_ = os.WriteFile(safePart, []byte("SAFE-PART"), 0o600)
	_ = os.WriteFile(blockedPart, []byte("BLOCKED-PART-16!"), 0o600)
	_ = os.WriteFile(blockedBackup, []byte("BLOCKED-ORIG-16!"), 0o600)

	a := reopenRC01App(t, dbPath)
	defer Shutdown(a, ctx)
	publishSyntheticAccount(t, a, "principal-A", "tok-A")

	now := time.Now().UTC()
	safePartID, _ := platform.StablePathIdentity(safePart)
	if err := a.store.CreateJob(ctx, &transfer.Job{
		ID: "safe-1", Direction: transfer.DirectionDownload, AccountID: "principal-A",
		LocalPath: filepath.Join(dir, "safe.bin"), LocalFileIdentity: safePartID, PartPath: safePart, OriginalName: "safe.bin",
		TotalBytes: 9, ChunkSize: 4 << 20, State: transfer.StatePaused, CreatedAt: now, UpdatedAt: now,
	}); err != nil {
		t.Fatal(err)
	}
	seedRecoveryJobAndJournal(t, a, "blocked-1", blockedTarget, blockedPart, blockedBackup, transfer.ReplacePhaseCommitted)

	// 1. Mixed batch must be rejected atomically: NEITHER safe-1 NOR blocked-1 may be deleted.
	err := a.RemoveJobs([]string{"safe-1", "blocked-1"})
	if !errors.Is(err, transfer.ErrRecoveryRequired) {
		t.Fatalf("RemoveJobs(mixed) = %v, want ErrRecoveryRequired", err)
	}
	if _, err := a.store.GetJob(ctx, "safe-1"); err != nil {
		t.Fatalf("safe-1 was deleted despite mixed batch rejection: %v", err)
	}
	if _, err := a.store.GetJob(ctx, "blocked-1"); err != nil {
		t.Fatalf("blocked-1 was deleted despite journal: %v", err)
	}
	if intents, err := a.store.ListCleanupIntents(ctx); err != nil || len(intents) != 0 {
		t.Fatalf("cleanup_intents after rejected bulk remove = (%d, %v), want 0", len(intents), err)
	}
	if _, err := os.Stat(safePart); err != nil {
		t.Fatalf("safe.part removed despite rejected bulk remove: %v", err)
	}
	if _, err := os.Stat(blockedPart); err != nil {
		t.Fatalf("blocked.part removed despite rejected bulk remove: %v", err)
	}

	// 2. Direct SQLite deletion paths (DeleteJob / BatchDeleteJobs) must also reject.
	if err := a.store.DeleteJob(ctx, "blocked-1"); !errors.Is(err, transfer.ErrRecoveryRequired) {
		t.Fatalf("store.DeleteJob(blocked-1) = %v, want ErrRecoveryRequired", err)
	}
	if err := a.store.BatchDeleteJobs(ctx, []transfer.JobID{"safe-1", "blocked-1"}); !errors.Is(err, transfer.ErrRecoveryRequired) {
		t.Fatalf("store.BatchDeleteJobs(mixed) = %v, want ErrRecoveryRequired", err)
	}

	// 3. Barrier: journal appears BETWEEN precheck and SQLite commit -> tx recheck must roll back atomically
	// and preserve BOTH safe-1 and blocked-1 in manager membership and DB!
	if err := a.store.DeleteReplaceJournal(ctx, "blocked-1"); err != nil {
		t.Fatal(err)
	}
	origID, _ := platform.StablePathIdentity(blockedBackup)
	partID, _ := platform.StablePathIdentity(blockedPart)
	injected := false
	a.getJobLookup = func(lctx context.Context, id transfer.JobID) (*transfer.Job, error) {
		if !injected && id == "blocked-1" {
			injected = true
			if err := a.store.SaveReplaceJournal(lctx, transfer.ReplaceJournal{
				JobID: "blocked-1", TargetPath: blockedTarget, BackupPath: blockedBackup, PartPath: blockedPart,
				OrigIdentity: origID, PartIdentity: partID, VerifiedDigest: "deadbeef", VerifiedSize: 16,
				Phase: transfer.ReplacePhaseIntent, CreatedAt: now, UpdatedAt: now,
			}); err != nil {
				return nil, err
			}
		}
		return a.store.GetJob(lctx, id)
	}
	if err := a.RemoveJobs([]string{"safe-1", "blocked-1"}); !errors.Is(err, transfer.ErrRecoveryRequired) {
		t.Fatalf("RemoveJobs(journal appeared before commit) = %v, want ErrRecoveryRequired", err)
	}
	a.getJobLookup = nil
	if jobs, err := a.ListJobs(); err != nil || len(jobs) != 2 {
		t.Fatalf("ListJobs() after tx rollback = (%d, %v), want 2 preserved jobs", len(jobs), err)
	}
	if _, err := a.store.GetJob(ctx, "safe-1"); err != nil {
		t.Fatalf("safe-1 deleted on tx rollback: %v", err)
	}
	if intents, err := a.store.ListCleanupIntents(ctx); err != nil || len(intents) != 0 {
		t.Fatalf("cleanup_intents after tx rollback = (%d, %v), want 0", len(intents), err)
	}

	// 4. Genuine resolution allows ordinary bulk removal of both jobs.
	if err := a.store.DeleteReplaceJournal(ctx, "blocked-1"); err != nil {
		t.Fatal(err)
	}
	if err := a.RemoveJobs([]string{"safe-1", "blocked-1"}); err != nil {
		t.Fatalf("RemoveJobs(after resolution) = %v, want nil", err)
	}
	if jobs, err := a.ListJobs(); err != nil || len(jobs) != 0 {
		t.Fatalf("ListJobs() after resolved bulk remove = (%d, %v), want 0", len(jobs), err)
	}
}

func TestRecoveryCandidatesSurviveRemovalAttempt(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "gdtm.db")
	dlDir := filepath.Join(dir, "dl")
	if err := os.MkdirAll(dlDir, 0o700); err != nil {
		t.Fatal(err)
	}

	target := filepath.Join(dlDir, "report.txt")
	part := target + ".gdtm.part"
	backup := target + ".gdtm.bak.1"
	origA := []byte("ORIGINAL-FILE-A!")
	partB := []byte("VERIFIED-PART-B!")
	thirdC := []byte("THIRD-PARTY-C!!!")

	_ = os.WriteFile(backup, origA, 0o600)
	_ = os.WriteFile(part, partB, 0o600)
	_ = os.WriteFile(target, thirdC, 0o600)

	origID, _ := platform.StablePathIdentity(backup)
	partID, _ := platform.StablePathIdentity(part)
	thirdID, _ := platform.StablePathIdentity(target)

	// Seed displaced state where C appeared at target before restore.
	a0 := reopenRC01App(t, dbPath)
	publishSyntheticAccount(t, a0, "principal-A", "tok-A")
	seedRecoveryJobAndJournal(t, a0, "crash-abc", target, part, backup, transfer.ReplacePhaseIntent)
	now := time.Now().UTC()
	_ = a0.store.CreateJob(ctx, &transfer.Job{
		ID: "safe-sibling", Direction: transfer.DirectionUpload, AccountID: "principal-A",
		LocalPath: filepath.Join(dir, "up.bin"), OriginalName: "up.bin", TotalBytes: 4, ChunkSize: 4 << 20,
		State: transfer.StatePaused, CreatedAt: now, UpdatedAt: now,
	})
	Shutdown(a0, ctx)

	assertPreserved := func(t *testing.T, a *App, label string) {
		t.Helper()
		gotA, errA := os.ReadFile(backup)
		gotB, errB := os.ReadFile(part)
		gotC, errC := os.ReadFile(target)
		if errA != nil || string(gotA) != string(origA) {
			t.Fatalf("[%s] A(backup) altered: (%q, %v)", label, gotA, errA)
		}
		if errB != nil || string(gotB) != string(partB) {
			t.Fatalf("[%s] B(part) altered: (%q, %v)", label, gotB, errB)
		}
		if errC != nil || string(gotC) != string(thirdC) {
			t.Fatalf("[%s] C(target) altered: (%q, %v)", label, gotC, errC)
		}
		if id, err := platform.StablePathIdentity(backup); err != nil || id != origID {
			t.Fatalf("[%s] A identity changed: (%q, %v)", label, id, err)
		}
		if id, err := platform.StablePathIdentity(part); err != nil || id != partID {
			t.Fatalf("[%s] B identity changed: (%q, %v)", label, id, err)
		}
		if id, err := platform.StablePathIdentity(target); err != nil || id != thirdID {
			t.Fatalf("[%s] C identity changed: (%q, %v)", label, id, err)
		}
		job, err := a.store.GetJob(ctx, "crash-abc")
		if err != nil || job.State != transfer.StateActionRequired {
			t.Fatalf("[%s] job state = (%+v, %v), want ActionRequired", label, job, err)
		}
		rj, err := a.store.GetReplaceJournal(ctx, "crash-abc")
		if err != nil || rj == nil || rj.Phase != transfer.ReplacePhaseRecoveryRequired {
			t.Fatalf("[%s] journal = (%+v, %v), want recovery_required", label, rj, err)
		}
		if intents, err := a.store.ListCleanupIntents(ctx); err != nil || len(intents) != 0 {
			t.Fatalf("[%s] cleanup_intents = (%d, %v), want 0", label, len(intents), err)
		}
		if !a.paths.IsTargetReserved(target) {
			t.Fatalf("[%s] target reservation lost", label)
		}
		if owner := a.paths.OwnerOf(part); owner != "crash-abc" {
			t.Fatalf("[%s] part reservation owner = %q, want crash-abc", label, owner)
		}
		if owner := a.paths.OwnerOf(backup); owner == "" {
			t.Fatalf("[%s] backup reservation lost", label)
		}
	}

	// Reopen #1: reconcile quarantines crash-abc, then single & bulk removal attempts must fail without mutation.
	a1 := reopenRC01App(t, dbPath)
	defer Shutdown(a1, ctx)
	assertPreserved(t, a1, "reopen1-before-remove")
	if err := a1.RemoveJob("crash-abc"); !errors.Is(err, transfer.ErrRecoveryRequired) {
		t.Fatalf("RemoveJob(crash-abc) = %v, want ErrRecoveryRequired", err)
	}
	if err := a1.RemoveJobs([]string{"safe-sibling", "crash-abc"}); !errors.Is(err, transfer.ErrRecoveryRequired) {
		t.Fatalf("RemoveJobs(mixed crash-abc) = %v, want ErrRecoveryRequired", err)
	}
	assertPreserved(t, a1, "reopen1-after-remove")
	Shutdown(a1, ctx)

	// Reopen #2: everything must still be intact and quarantined identically.
	a2 := reopenRC01App(t, dbPath)
	defer Shutdown(a2, ctx)
	assertPreserved(t, a2, "reopen2")
}
