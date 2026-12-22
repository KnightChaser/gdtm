package app

import (
	"context"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/KnightChaser/gdtm/internal/checkpoint"
	"github.com/KnightChaser/gdtm/internal/integrity"
	"github.com/KnightChaser/gdtm/internal/platform"
	"github.com/KnightChaser/gdtm/internal/transfer"
)

const replaceBackupIntentPrefix = "replace-backup:"

func replaceBackupIntentID(jobID transfer.JobID) transfer.JobID {
	return transfer.JobID(replaceBackupIntentPrefix + string(jobID))
}

// refreshRecoveryStatus derives the authoritative recovery snapshot from remaining durable
// replace_journals and cleanup_intents outside a.mu, deduplicating temporary handoff pairs
// that represent the same backup while preserving independent obligations, then publishes
// count, unknown flag, and sanitized reason together under a.mu.
func (a *App) refreshRecoveryStatus(ctx context.Context, store *checkpoint.SQLiteStore, priorErr error) RecoveryStatus {
	if store == nil {
		st := RecoveryStatus{
			PendingCount: 0,
			Unknown:      true,
			Reason:       "application store unavailable; recovery status unknown",
		}
		a.mu.Lock()
		a.pendingCleanupCount = st.PendingCount
		a.pendingCleanupUnknown = st.Unknown
		a.pendingCleanupErr = st.Reason
		a.mu.Unlock()
		return st
	}

	a.mu.Lock()
	listJournals := a.listReplaceJournalsFn
	listIntents := a.listCleanupIntentsFn
	a.mu.Unlock()
	if listJournals == nil {
		listJournals = store.ListReplaceJournals
	}
	if listIntents == nil {
		listIntents = store.ListCleanupIntents
	}

	journals, jErr := listJournals(ctx)
	intents, iErr := listIntents(ctx)

	obligations := make(map[string]struct{}, len(journals)+len(intents))
	hasJournal := false
	hasStandaloneIntent := false
	for _, rj := range journals {
		obligations["replace:"+string(rj.JobID)] = struct{}{}
		hasJournal = true
	}
	for _, in := range intents {
		idStr := string(in.JobID)
		if origJobID, isBackup := strings.CutPrefix(idStr, replaceBackupIntentPrefix); isBackup {
			key := "replace:" + origJobID
			if _, already := obligations[key]; !already {
				obligations[key] = struct{}{}
				hasStandaloneIntent = true
			}
		} else {
			obligations["cleanup:"+idStr] = struct{}{}
			hasStandaloneIntent = true
		}
	}

	st := RecoveryStatus{PendingCount: len(obligations)}
	switch {
	case jErr != nil || iErr != nil:
		st.Unknown = true
		st.Reason = "recovery status unknown; manual verification required"
	case st.PendingCount > 0:
		switch {
		case hasJournal && hasStandaloneIntent:
			st.Reason = "unresolved replacement and cleanup recovery items require resolution"
		case hasJournal:
			st.Reason = "unresolved replacement recovery items require resolution"
		case priorErr != nil:
			st.Reason = "pending cleanup recovery required"
		default:
			st.Reason = "pending cleanup items require resolution"
		}
	case priorErr != nil:
		st.Unknown = true
		st.Reason = "recovery replay reported an error; verification required"
	default:
		st.Reason = ""
	}

	a.mu.Lock()
	a.pendingCleanupCount = st.PendingCount
	a.pendingCleanupUnknown = st.Unknown
	a.pendingCleanupErr = st.Reason
	a.mu.Unlock()
	return st
}

// recordReplaceBackupCleanup persists a durable, retryable CleanupIntent for a displaced
// original backup A after verified part B has been durably committed as Completed.
func (a *App) recordReplaceBackupCleanup(ctx context.Context, store *checkpoint.SQLiteStore, paths *pathRegistry, j transfer.ReplaceJournal, disposeErr error) error {
	if store == nil {
		return errors.New("store unavailable")
	}
	intent := checkpoint.CleanupIntent{
		JobID:        replaceBackupIntentID(j.JobID),
		PartPath:     j.BackupPath,
		PartIdentity: j.OrigIdentity,
		PartSize:     j.OrigSize,
		PartModTime:  j.OrigModTime,
		LastError:    disposeErr.Error(),
		CreatedAt:    time.Now().UTC(),
	}
	if err := store.CommitRemovalWithIntents(ctx, nil, []checkpoint.CleanupIntent{intent}); err != nil {
		return err
	}
	if paths != nil && j.BackupPath != "" {
		_ = paths.ReserveDownload(intent.JobID, "", j.BackupPath)
	}
	a.refreshRecoveryStatus(ctx, store, disposeErr)
	return nil
}

func hashFileSHA256(ctx context.Context, path string) (string, int64, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return "", 0, err
	}
	if !info.Mode().IsRegular() {
		return "", 0, platform.ErrIdentityMismatch
	}
	f, err := os.Open(path)
	if err != nil {
		return "", 0, err
	}
	defer f.Close()
	sha, _, err := integrity.NewStreamingVerifier().HashReader(ctx, f)
	if err != nil {
		return "", 0, err
	}
	return sha, info.Size(), nil
}

// reconcileReplaceJournals inspects every durable replace_journals row against actual
// on-disk file identities and digests, restoring or completing safely and idempotently.
// It never infers ownership from filenames, .bak suffixes, or file sizes alone, and never
// renews replacement consent across restarts.
func (a *App) reconcileReplaceJournals(ctx context.Context, store *checkpoint.SQLiteStore, paths *pathRegistry) error {
	if store == nil {
		return nil
	}
	journals, err := store.ListReplaceJournals(ctx)
	if err != nil {
		return err
	}
	var errs []error
	for _, rj := range journals {
		if rerr := a.reconcileOneReplaceJournal(ctx, store, paths, rj); rerr != nil {
			errs = append(errs, fmt.Errorf("replace journal %s: %w", rj.JobID, rerr))
		}
	}
	joined := errors.Join(errs...)
	a.refreshRecoveryStatus(ctx, store, joined)
	return joined
}

func (a *App) reconcileOneReplaceJournal(ctx context.Context, store *checkpoint.SQLiteStore, paths *pathRegistry, rj transfer.ReplaceJournal) error {
	targetID, targetErr := platform.StablePathIdentity(rj.TargetPath)
	targetExists := targetErr == nil
	targetAbsent := errors.Is(targetErr, os.ErrNotExist)

	partID, partErr := platform.StablePathIdentity(rj.PartPath)
	partExists := partErr == nil
	partAbsent := errors.Is(partErr, os.ErrNotExist)

	backupID, backupErr := platform.StablePathIdentity(rj.BackupPath)
	backupExists := backupErr == nil
	backupAbsent := errors.Is(backupErr, os.ErrNotExist)

	getJob := a.getJobLookup
	if getJob == nil {
		getJob = store.GetJob
	}
	updateJobState := a.updateJobStateFn
	if updateJobState == nil {
		updateJobState = store.UpdateJobState
	}

	job, jobErr := getJob(ctx, rj.JobID)
	markActionRequired := func(cat, msg string) error {
		if jobErr == nil && job != nil &&
			job.State != transfer.StateCompleted &&
			job.State != transfer.StateCancelled &&
			job.State != transfer.StateActionRequired {
			if err := updateJobState(ctx, rj.JobID, transfer.StateActionRequired, cat, msg); err != nil {
				return err
			}
			job.State = transfer.StateActionRequired
		}
		return nil
	}
	quarantine := func(reason string) error {
		rj.Phase = transfer.ReplacePhaseRecoveryRequired
		rj.LastError = reason
		rj.UpdatedAt = time.Now().UTC()
		saveErr := store.SaveReplaceJournal(ctx, rj)
		stateErr := markActionRequired(transfer.CategoryRecoveryRequired, reason)
		if paths != nil {
			if rj.TargetPath != "" || rj.PartPath != "" {
				_ = paths.ReserveDownload(rj.JobID, rj.TargetPath, rj.PartPath)
			}
			if rj.BackupPath != "" {
				_ = paths.ReserveDownload(replaceBackupIntentID(rj.JobID), "", rj.BackupPath)
			}
			paths.RecordConflict(rj.JobID, reason)
		}
		log.Printf("Replace journal recovery required for %s: %s", rj.JobID, reason)
		return errors.Join(errors.New(reason), saveErr, stateErr)
	}

	// Case 1: A is still at target, B is still at part, no backup exists.
	// Preserve both and require a fresh user decision (never renew consent on restart).
	if targetExists && targetID == rj.OrigIdentity && partExists && partID == rj.PartIdentity && backupAbsent {
		if err := markActionRequired("target_exists", "Replacement interrupted before moving destination; fresh decision required"); err != nil {
			return quarantine(fmt.Sprintf("failed to record action required before clearing journal: %v", err))
		}
		return store.DeleteReplaceJournal(ctx, rj.JobID)
	}

	// Case 2: Target is absent, verified A is at backup, verified B is at part.
	// Restore A exclusively (no overwrite), retain B, and request a fresh decision.
	if targetAbsent && backupExists && backupID == rj.OrigIdentity && partExists && partID == rj.PartIdentity {
		if err := platform.RestoreBackupExclusive(rj.BackupPath, rj.TargetPath, rj.OrigIdentity); err != nil {
			return quarantine(fmt.Sprintf("could not restore original destination safely: %v", err))
		}
		if err := markActionRequired("target_exists", "Original destination restored after interrupted replacement; fresh decision required"); err != nil {
			return quarantine(fmt.Sprintf("failed to record action required after restore: %v", err))
		}
		return store.DeleteReplaceJournal(ctx, rj.JobID)
	}

	// Case 3: Verified B is at target (matching PartIdentity + VerifiedDigest + VerifiedSize), part is absent.
	if targetExists && targetID == rj.PartIdentity && partAbsent && rj.VerifiedDigest != "" {
		sha, sz, hErr := hashFileSHA256(ctx, rj.TargetPath)
		if hErr != nil || sha != rj.VerifiedDigest || sz != rj.VerifiedSize {
			return quarantine("destination content does not match verified transfer digest")
		}
		// Require a positive job association and durable Completed proof BEFORE any direct or deferred
		// disposal of backup A. Missing rows, lookup errors, cancelled jobs, and ownership mismatches
		// must preserve A and B and retain the journal.
		if jobErr != nil || job == nil {
			return quarantine(fmt.Sprintf("cannot verify job record before backup disposal: %v", jobErr))
		}
		if job.State == transfer.StateCancelled {
			return quarantine("cancelled transfer cannot be reconciled as completed; preserving backup and destination")
		}
		if job.Direction != transfer.DirectionDownload ||
			filepath.Clean(job.LocalPath) != filepath.Clean(rj.TargetPath) ||
			(job.PartPath != "" && filepath.Clean(job.PartPath) != filepath.Clean(rj.PartPath)) {
			return quarantine("job record does not match replacement journal ownership; preserving backup and destination")
		}
		if job.State != transfer.StateCompleted {
			if err := updateJobState(ctx, rj.JobID, transfer.StateCompleted, "", ""); err != nil {
				return quarantine(fmt.Sprintf("failed to commit reconciled completion: %v", err))
			}
			verifiedJob, vErr := getJob(ctx, rj.JobID)
			if vErr != nil || verifiedJob == nil || verifiedJob.State != transfer.StateCompleted {
				return quarantine(fmt.Sprintf("reconciled completion not durably confirmed: %v", vErr))
			}
			job = verifiedJob
		}
		// Dispose only verified owned A at backupPath (identity + regular file + original size/mtime).
		if backupExists {
			if backupID != rj.OrigIdentity {
				return quarantine("backup file identity does not match approved original; preserving backup")
			}
			bInfo, statErr := os.Lstat(rj.BackupPath)
			if statErr != nil || !bInfo.Mode().IsRegular() {
				return quarantine("backup file metadata could not be verified; preserving backup")
			}
			if (rj.OrigSize > 0 || rj.OrigModTime != 0) &&
				(bInfo.Size() != rj.OrigSize || (rj.OrigModTime != 0 && bInfo.ModTime().UTC().UnixNano() != rj.OrigModTime)) {
				return quarantine("backup file metadata changed since approval; preserving backup")
			}
			if delErr := platform.DeleteOwnedFile(rj.BackupPath, rj.OrigIdentity); delErr != nil && !errors.Is(delErr, os.ErrNotExist) {
				if recErr := a.recordReplaceBackupCleanup(ctx, store, paths, rj, delErr); recErr != nil {
					rj.Phase = transfer.ReplacePhaseCommitted
					rj.LastError = delErr.Error()
					rj.UpdatedAt = time.Now().UTC()
					saveErr := store.SaveReplaceJournal(ctx, rj)
					return errors.Join(delErr, recErr, saveErr)
				}
				return store.DeleteReplaceJournal(ctx, rj.JobID)
			}
		} else if !backupAbsent {
			// Backup stat failed (e.g., permission/reparse error): retain retryable cleanup record.
			if recErr := a.recordReplaceBackupCleanup(ctx, store, paths, rj, backupErr); recErr != nil {
				rj.Phase = transfer.ReplacePhaseCommitted
				rj.LastError = backupErr.Error()
				rj.UpdatedAt = time.Now().UTC()
				saveErr := store.SaveReplaceJournal(ctx, rj)
				return errors.Join(backupErr, recErr, saveErr)
			}
			return store.DeleteReplaceJournal(ctx, rj.JobID)
		}
		return store.DeleteReplaceJournal(ctx, rj.JobID)
	}

	// Case 4: Third-party C at target, or missing/ambiguous evidence.
	// Preserve every candidate file and block conflicting operations.
	return quarantine("ambiguous or conflicting destination state after interrupted replacement")
}
