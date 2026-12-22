package app

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/KnightChaser/gdtm/internal/checkpoint"
	"github.com/KnightChaser/gdtm/internal/transfer"
)

func TestReplaceRecoveryStatusAfterRestart(t *testing.T) {
	ctx := context.Background()

	t.Run("JournalOnly_TwoReopensAndResolution", func(t *testing.T) {
		dir := t.TempDir()
		dbPath := filepath.Join(dir, "gdtm.db")
		dlDir := filepath.Join(dir, "dl")
		_ = os.MkdirAll(dlDir, 0o700)

		target := filepath.Join(dlDir, "report.txt")
		part := target + ".gdtm.part"
		backup := target + ".gdtm.bak.1"
		_ = os.WriteFile(backup, []byte("ORIG-A-16-BYTES!"), 0o600)
		_ = os.WriteFile(part, []byte("PART-B-16-BYTES!"), 0o600)
		_ = os.WriteFile(target, []byte("THRD-C-16-BYTES!"), 0o600)

		a0 := reopenRC01App(t, dbPath)
		seedRecoveryJobAndJournal(t, a0, "j-only", target, part, backup, transfer.ReplacePhaseIntent)
		Shutdown(a0, ctx)

		// Reopen #1
		a1 := reopenRC01App(t, dbPath)
		st1 := a1.GetRecoveryStatus()
		if st1.PendingCount != 1 || st1.Unknown || st1.Reason == "" {
			Shutdown(a1, ctx)
			t.Fatalf("reopen1 RecoveryStatus = %+v, want PendingCount=1 Unknown=false non-empty Reason", st1)
		}
		Shutdown(a1, ctx)

		// Reopen #2 (idempotent persistence)
		a2 := reopenRC01App(t, dbPath)
		defer Shutdown(a2, ctx)
		st2 := a2.GetRecoveryStatus()
		if st2 != st1 {
			t.Fatalf("reopen2 RecoveryStatus = %+v, want %+v", st2, st1)
		}

		// Resolution clears recovery status.
		if err := a2.store.DeleteReplaceJournal(ctx, "j-only"); err != nil {
			t.Fatal(err)
		}
		a2.refreshRecoveryStatus(ctx, a2.store, nil)
		stAfter := a2.GetRecoveryStatus()
		if stAfter.PendingCount != 0 || stAfter.Unknown || stAfter.Reason != "" {
			t.Fatalf("after resolution RecoveryStatus = %+v, want clean", stAfter)
		}
	})

	t.Run("IntentOnly_TwoReopensAndResolution", func(t *testing.T) {
		dir := t.TempDir()
		dbPath := filepath.Join(dir, "gdtm.db")
		part := filepath.Join(dir, "orphan.bin.gdtm.part")
		_ = os.WriteFile(part, []byte("unverified-part"), 0o600)

		a0 := reopenRC01App(t, dbPath)
		// Empty PartIdentity forces replay to refuse deletion and retain the durable intent.
		if err := a0.store.CommitRemovalWithIntents(ctx, nil, []checkpoint.CleanupIntent{{
			JobID:     "intent-only-1",
			PartPath:  part,
			PartSize:  15,
			CreatedAt: time.Now().UTC(),
		}}); err != nil {
			Shutdown(a0, ctx)
			t.Fatal(err)
		}
		Shutdown(a0, ctx)

		a1 := reopenRC01App(t, dbPath)
		st1 := a1.GetRecoveryStatus()
		if st1.PendingCount != 1 || st1.Unknown || st1.Reason == "" {
			Shutdown(a1, ctx)
			t.Fatalf("reopen1 intent-only RecoveryStatus = %+v, want PendingCount=1", st1)
		}
		Shutdown(a1, ctx)

		a2 := reopenRC01App(t, dbPath)
		defer Shutdown(a2, ctx)
		st2 := a2.GetRecoveryStatus()
		if st2.PendingCount != 1 || st2.Unknown || st2.Reason == "" {
			t.Fatalf("reopen2 intent-only RecoveryStatus = %+v, want PendingCount=1", st2)
		}

		// Resolve intent and confirm status clears.
		if err := a2.store.DeleteCleanupIntent(ctx, "intent-only-1"); err != nil {
			t.Fatal(err)
		}
		a2.refreshRecoveryStatus(ctx, a2.store, nil)
		if st := a2.GetRecoveryStatus(); st.PendingCount != 0 || st.Unknown || st.Reason != "" {
			t.Fatalf("after intent resolution RecoveryStatus = %+v, want clean", st)
		}
	})

	t.Run("MixedIndependentObligations", func(t *testing.T) {
		dir := t.TempDir()
		dbPath := filepath.Join(dir, "gdtm.db")
		target := filepath.Join(dir, "report.txt")
		part := target + ".gdtm.part"
		backup := target + ".gdtm.bak.1"
		otherPart := filepath.Join(dir, "other.bin.gdtm.part")
		_ = os.WriteFile(backup, []byte("ORIG-A-16-BYTES!"), 0o600)
		_ = os.WriteFile(part, []byte("PART-B-16-BYTES!"), 0o600)
		_ = os.WriteFile(target, []byte("THRD-C-16-BYTES!"), 0o600)
		_ = os.WriteFile(otherPart, []byte("other-unverified"), 0o600)

		a0 := reopenRC01App(t, dbPath)
		seedRecoveryJobAndJournal(t, a0, "j-mix-1", target, part, backup, transfer.ReplacePhaseIntent)
		if err := a0.store.CommitRemovalWithIntents(ctx, nil, []checkpoint.CleanupIntent{{
			JobID:     "j-mix-2",
			PartPath:  otherPart,
			PartSize:  16,
			CreatedAt: time.Now().UTC(),
		}}); err != nil {
			Shutdown(a0, ctx)
			t.Fatal(err)
		}
		Shutdown(a0, ctx)

		a1 := reopenRC01App(t, dbPath)
		defer Shutdown(a1, ctx)
		st := a1.GetRecoveryStatus()
		if st.PendingCount != 2 || st.Unknown || st.Reason == "" {
			t.Fatalf("mixed obligations RecoveryStatus = %+v, want PendingCount=2 Unknown=false", st)
		}
	})

	t.Run("DuplicateHandoffSameBackup_CountedOnce", func(t *testing.T) {
		dir := t.TempDir()
		dbPath := filepath.Join(dir, "gdtm.db")
		target := filepath.Join(dir, "report.txt")
		part := target + ".gdtm.part"
		backup := target + ".gdtm.bak.1"
		_ = os.WriteFile(backup, []byte("ORIG-A-16-BYTES!"), 0o600)
		_ = os.WriteFile(part, []byte("PART-B-16-BYTES!"), 0o600)
		_ = os.WriteFile(target, []byte("THRD-C-16-BYTES!"), 0o600)

		a0 := reopenRC01App(t, dbPath)
		seedRecoveryJobAndJournal(t, a0, "j-dup", target, part, backup, transfer.ReplacePhaseIntent)
		// Simulate temporary handoff where both replace_journals(j-dup) and cleanup_intents(replace-backup:j-dup) exist.
		if err := a0.store.CommitRemovalWithIntents(ctx, nil, []checkpoint.CleanupIntent{{
			JobID:     replaceBackupIntentID("j-dup"),
			PartPath:  backup,
			PartSize:  16,
			CreatedAt: time.Now().UTC(),
		}}); err != nil {
			Shutdown(a0, ctx)
			t.Fatal(err)
		}
		Shutdown(a0, ctx)

		a1 := reopenRC01App(t, dbPath)
		defer Shutdown(a1, ctx)
		st := a1.GetRecoveryStatus()
		if st.PendingCount != 1 || st.Unknown || st.Reason == "" {
			t.Fatalf("duplicate handoff RecoveryStatus = %+v, want PendingCount=1 (deduplicated)", st)
		}
	})

	t.Run("EmptyAndCleanResetClearsStaleWarnings", func(t *testing.T) {
		dir := t.TempDir()
		dbPath := filepath.Join(dir, "gdtm.db")

		a := reopenRC01App(t, dbPath)
		defer Shutdown(a, ctx)
		if st := a.GetRecoveryStatus(); st.PendingCount != 0 || st.Unknown || st.Reason != "" {
			t.Fatalf("empty DB RecoveryStatus = %+v, want clean", st)
		}

		// Simulate a stale warning, then run ClearLocalData -> must clear stale warnings cleanly.
		a.mu.Lock()
		a.pendingCleanupCount = 3
		a.pendingCleanupUnknown = true
		a.pendingCleanupErr = "stale warning"
		a.mu.Unlock()

		if err := a.ClearLocalData(); err != nil {
			t.Fatalf("ClearLocalData() = %v", err)
		}
		if st := a.GetRecoveryStatus(); st.PendingCount != 0 || st.Unknown || st.Reason != "" {
			t.Fatalf("after clean reset RecoveryStatus = %+v, want clean", st)
		}
	})

	t.Run("FailedQuery_ReportsUnknownNeverClean", func(t *testing.T) {
		dir := t.TempDir()
		dbPath := filepath.Join(dir, "gdtm.db")

		a := reopenRC01App(t, dbPath)
		defer Shutdown(a, ctx)

		a.mu.Lock()
		a.listReplaceJournalsFn = func(context.Context) ([]transfer.ReplaceJournal, error) {
			return nil, errors.New("injected replace_journals query failure")
		}
		a.mu.Unlock()
		st1 := a.refreshRecoveryStatus(ctx, a.store, nil)
		if !st1.Unknown || st1.Reason == "" {
			t.Fatalf("failed journal query RecoveryStatus = %+v, want Unknown=true and non-empty Reason", st1)
		}

		a.mu.Lock()
		a.listReplaceJournalsFn = nil
		a.listCleanupIntentsFn = func(context.Context) ([]checkpoint.CleanupIntent, error) {
			return nil, errors.New("injected cleanup_intents query failure")
		}
		a.mu.Unlock()
		st2 := a.refreshRecoveryStatus(ctx, a.store, nil)
		if !st2.Unknown || st2.Reason == "" {
			t.Fatalf("failed intent query RecoveryStatus = %+v, want Unknown=true and non-empty Reason", st2)
		}
	})
}
