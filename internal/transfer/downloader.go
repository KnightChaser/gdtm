package transfer

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"time"

	"github.com/KnightChaser/gdtm/internal/drive"
	"github.com/KnightChaser/gdtm/internal/integrity"
	"github.com/KnightChaser/gdtm/internal/platform"
)

// DownloadStore defines the persistence operations required by Downloader.
type DownloadStore interface {
	evidenceStore
	GetJob(ctx context.Context, id JobID) (*Job, error)
	UpdateConfirmedOffset(ctx context.Context, id JobID, offset int64, checkpointAt time.Time) error
}

// DownloadDriveClient defines the Drive operations required by Downloader.
type DownloadDriveClient interface {
	GetFileMetadata(ctx context.Context, fileID string) (*drive.RemoteEntry, error)
	DownloadRange(ctx context.Context, fileID string, start, end, expectedTotal int64, w io.Writer) (int64, error)
}

// Downloader executes the §5.3 resumable download protocol for a single job.
type Downloader struct {
	store       DownloadStore
	drive       DownloadDriveClient
	limiter     *BandwidthLimiter
	retryPolicy RetryPolicy
	retrySet    bool
	cooldown    *CooldownGate
	budget      *RequestBudget
	now            func() time.Time
	preFinalize    func(partPath, targetPath string) error
	onPartOpen     func(partPath string, info os.FileInfo) error
	beginFinalize         func(ctx context.Context) error
	commitComplete        func() error
	abortFinalize         func(to State, category, message string) error
	approvedReplace       *platform.TargetIdentity
	onReplaceRevoke       func()
	onBackupCleanupFailed func(j ReplaceJournal, disposeErr error) error
	onFinalizeStep        func(step string)
	stableIdentity        func(*os.File) (string, error)
}

// SetBandwidthLimiter attaches a dynamic rate limiter to network range downloads.
func (d *Downloader) SetBandwidthLimiter(l *BandwidthLimiter) {
	d.limiter = l
}

// SetRetryPolicy configures per-execution transient retry bounds.
func (d *Downloader) SetRetryPolicy(p RetryPolicy) {
	d.retryPolicy = p
	d.retrySet = true
}

// SetCooldownGate attaches a shared rate-limit cooldown gate.
func (d *Downloader) SetCooldownGate(g *CooldownGate) {
	d.cooldown = g
}

// SetRequestBudget attaches a shared rolling-window request budget.
func (d *Downloader) SetRequestBudget(b *RequestBudget) {
	d.budget = b
}

// SetPreFinalizeCheck registers a callback invoked immediately before publishing a .part file.
func (d *Downloader) SetPreFinalizeCheck(fn func(partPath, targetPath string) error) {
	d.preFinalize = fn
}

// SetOnPartOpen registers a callback invoked with the opened .part handle's FileInfo
// before any truncate or write occurs.
func (d *Downloader) SetOnPartOpen(fn func(partPath string, info os.FileInfo) error) {
	d.onPartOpen = fn
}

// SetFinalizationHooks registers the manager-owned cancellation cutoff and bounded completion commit.
func (d *Downloader) SetFinalizationHooks(begin func(ctx context.Context) error, commit func() error) {
	d.beginFinalize = begin
	d.commitComplete = commit
}

// SetAbortFinalizationHook registers a manager-owned bounded hook to record
// ActionRequired when publication fails after BeginFinalization.
func (d *Downloader) SetAbortFinalizationHook(abort func(to State, category, message string) error) {
	d.abortFinalize = abort
}

// SetApprovedReplace binds the backend-captured target identity authorized for replacement.
func (d *Downloader) SetApprovedReplace(approved *platform.TargetIdentity) {
	if approved == nil {
		d.approvedReplace = nil
		return
	}
	cp := *approved
	d.approvedReplace = &cp
}

// SetOnReplaceRevoked registers a callback invoked when stale replace consent is revoked on conflict.
func (d *Downloader) SetOnReplaceRevoked(fn func()) {
	d.onReplaceRevoke = fn
}

// SetOnBackupCleanupFailed registers a callback invoked when post-commit disposal of
// the displaced original backup fails (e.g. locked file) so a durable retryable cleanup
// record can be persisted.
func (d *Downloader) SetOnBackupCleanupFailed(fn func(j ReplaceJournal, disposeErr error) error) {
	d.onBackupCleanupFailed = fn
}

// SetOnFinalizeStep registers a deterministic step barrier hook for tests.
func (d *Downloader) SetOnFinalizeStep(fn func(step string)) {
	d.onFinalizeStep = fn
}

// NewDownloader creates a Downloader wired to store and driveClient.
func NewDownloader(store DownloadStore, driveClient DownloadDriveClient) *Downloader {
	return &Downloader{
		store: store,
		drive: driveClient,
		now:   time.Now,
	}
}

// RunDownload never publishes a partial or unacknowledged file.
func (d *Downloader) RunDownload(ctx context.Context, id JobID, allowReplace bool) error {
	j, err := d.store.GetJob(ctx, id)
	if err != nil {
		return err
	}
	if j.Direction != DirectionDownload {
		return fmt.Errorf("job %s is not a download job", id)
	}
	if j.State != StatePreparing {
		if err = d.store.UpdateJobState(ctx, id, StatePreparing, "", ""); err != nil {
			return err
		}
	}
	retry := &requestRetry{
		store:     d.store,
		id:        id,
		client:    d.drive,
		policy:    d.retryPolicy,
		policySet: d.retrySet,
		cooldown:  d.cooldown,
		budget:    d.budget,
	}
	metadata := func() (*drive.RemoteEntry, error) { return d.drive.GetFileMetadata(ctx, j.RemoteFileID) }
	meta, err := retryReadCost(ctx, retry, StatePreparing, CostMetadata, metadata)
	if err != nil {
		return retry.fail(ctx, err)
	}
	if !sameDownload(j, meta) {
		return mismatch(ctx, d.store, j, "remote_changed", "Remote file changed or is unavailable")
	}
	j.RemoteVersion = meta.Version
	j.RemoteChecksum = RemoteDigest(meta)
	if err = d.store.SaveEvidence(ctx, j); err != nil {
		return err
	}
	part := j.PartPath
	if part == "" {
		part = platform.PartFilePath(j.LocalPath, string(id))
	}
	path := part
	// Reconcile a prior rename only with durable finalization intent, verified digest,
	// and matching stable file identity. A remote hash alone establishes content equality, not ownership.
	if _, err := os.Lstat(part); errors.Is(err, os.ErrNotExist) && j.ConfirmedOffset == j.TotalBytes {
		if info, err := os.Lstat(j.LocalPath); err == nil && !allowReplace {
			if !info.Mode().IsRegular() || info.Size() != j.TotalBytes || !j.FinalizationIntent || j.SourceChecksum == "" || j.LocalFileIdentity == "" {
				return mismatch(ctx, d.store, j, "target_exists", "Cannot verify ownership of existing target")
			}
			actualID, idErr := platform.StablePathIdentity(j.LocalPath)
			if idErr != nil || actualID != j.LocalFileIdentity {
				return mismatch(ctx, d.store, j, "target_exists", "Existing target identity does not match verified transfer")
			}
			path = j.LocalPath
		}
	}
	if path == part {
		if err := d.receive(ctx, j, part, retry); err != nil {
			return err
		}
	}
	if err := d.store.UpdateJobState(ctx, id, StateVerifying, "", ""); err != nil {
		return err
	}
	var (
		protectedPart *platform.ProtectedPart
		info          os.FileInfo
		sha, md5      string
	)
	if path == part {
		var openErr error
		protectedPart, openErr = platform.OpenProtectedPart(part, j.LocalFileIdentity, j.TotalBytes)
		if openErr != nil {
			return mismatch(ctx, d.store, j, "local_corrupt", "Cannot protect partial file for verification")
		}
		defer protectedPart.Close()
		if d.onFinalizeStep != nil {
			d.onFinalizeStep("during_verify")
		}
		tracked, finishHash := trackHashReader(ctx, PhaseVerifyDownload, j.TotalBytes, protectedPart.Reader())
		var hashErr error
		sha, md5, hashErr = integrity.NewStreamingVerifier().HashReader(ctx, tracked)
		finishHash()
		if hashErr != nil {
			return hashErr
		}
		if d.onFinalizeStep != nil {
			d.onFinalizeStep("after_hash")
		}
	} else {
		var statErr error
		info, statErr = os.Lstat(path)
		if statErr != nil {
			return statErr
		}
		if !info.Mode().IsRegular() || info.Size() != j.TotalBytes {
			return mismatch(ctx, d.store, j, "local_corrupt", "Unexpected local file")
		}
		f, err := os.Open(path)
		if err != nil {
			return err
		}
		tracked, finishHash := trackHashReader(ctx, PhaseVerifyDownload, j.TotalBytes, f)
		var hashErr error
		sha, md5, hashErr = integrity.NewStreamingVerifier().HashReader(ctx, tracked)
		finishHash()
		_ = f.Close()
		if hashErr != nil {
			return hashErr
		}
	}
	if j.SourceChecksum != "" && j.SourceChecksum != sha {
		return mismatch(ctx, d.store, j, "local_corrupt", "Local content changed")
	}
	j.SourceChecksum = sha
	latest, err := retryReadCost(ctx, retry, StateVerifying, CostMetadata, metadata)
	if err != nil {
		return retry.fail(ctx, err)
	}
	if !sameDownload(j, latest) || latest.Version != meta.Version || latest.HeadRevisionID != meta.HeadRevisionID || RemoteDigest(latest) != RemoteDigest(meta) {
		return mismatch(ctx, d.store, j, "remote_changed", "Remote file changed before finalization")
	}
	ready, err := verifyContent(ctx, d.store, j, sha, md5, latest)
	if err != nil || !ready {
		return err
	}
	if protectedPart != nil {
		if err := protectedPart.Verify(); err != nil {
			return mismatch(ctx, d.store, j, "local_corrupt", "Partial file changed or linked during verification")
		}
	} else {
		current, err := os.Lstat(path)
		if err != nil {
			return err
		}
		if !os.SameFile(info, current) || info.Size() != current.Size() || !info.ModTime().Equal(current.ModTime()) {
			return mismatch(ctx, d.store, j, "local_corrupt", "File changed during verification")
		}
	}
	if d.onFinalizeStep != nil {
		d.onFinalizeStep("before_intent")
	}
	if d.beginFinalize != nil {
		if err := d.beginFinalize(ctx); err != nil {
			return err
		}
	} else if err := ctx.Err(); err != nil {
		return err
	}
	// Persist FinalizationIntent with verified digest before any filesystem move.
	j.FinalizationIntent = true
	finCtx, finCancel := context.WithTimeout(context.Background(), 10*time.Second)
	saveErr := d.store.SaveEvidence(finCtx, j)
	finCancel()
	if saveErr != nil {
		return errors.Join(ErrRecoveryRequired, saveErr)
	}
	if d.onFinalizeStep != nil {
		d.onFinalizeStep("after_intent")
	}
	type replaceJournalStore interface {
		SaveReplaceJournal(ctx context.Context, j ReplaceJournal) error
		DeleteReplaceJournal(ctx context.Context, id JobID) error
	}
	var (
		activeJournal *ReplaceJournal
		displaced     *platform.DisplacedBackup
		journalStore, _ = d.store.(replaceJournalStore)
	)
	if path == part {
		recordFinalizeConflict := func(category, msg string) error {
			if d.onReplaceRevoke != nil {
				d.onReplaceRevoke()
			}
			if d.abortFinalize != nil {
				return d.abortFinalize(StateActionRequired, category, msg)
			}
			cctx, ccancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer ccancel()
			return d.store.UpdateJobState(cctx, id, StateActionRequired, category, msg)
		}
		if d.preFinalize != nil {
			if err := d.preFinalize(part, j.LocalPath); err != nil {
				return errors.Join(err, recordFinalizeConflict("path_conflict", err.Error()))
			}
		}
		if allowReplace {
			if d.approvedReplace == nil {
				err := platform.ErrIdentityMismatch
				return errors.Join(err, recordFinalizeConflict("target_exists", "Replacement requires a fresh conflict approval for the current destination file"))
			}
			backupPath, err := platform.PlanReplaceBackupPath(j.LocalPath, string(id))
			if err != nil {
				return errors.Join(err, recordFinalizeConflict("target_exists", "Cannot allocate unique backup path for replacement"))
			}
			rj := ReplaceJournal{
				JobID:           id,
				CanonicalTarget: d.approvedReplace.CanonicalPath,
				TargetPath:      j.LocalPath,
				BackupPath:      backupPath,
				OrigIdentity:    d.approvedReplace.StableID,
				OrigSize:        d.approvedReplace.Size,
				OrigModTime:     d.approvedReplace.ModTimeUnix,
				PartPath:        part,
				PartIdentity:    j.LocalFileIdentity,
				VerifiedDigest:  j.SourceChecksum,
				VerifiedSize:    j.TotalBytes,
				Phase:           ReplacePhaseIntent,
				CreatedAt:       time.Now().UTC(),
				UpdatedAt:       time.Now().UTC(),
			}
			// Durably persist replacement journal BEFORE any filesystem mutation.
			if journalStore != nil {
				jctx, jcancel := context.WithTimeout(context.Background(), 10*time.Second)
				jerr := journalStore.SaveReplaceJournal(jctx, rj)
				jcancel()
				if jerr != nil {
					return errors.Join(ErrRecoveryRequired, jerr)
				}
			}
			activeJournal = &rj
			if d.onFinalizeStep != nil {
				d.onFinalizeStep("after_journal")
			}

			// Verify source protection is still intact BEFORE displacing A.
			if err := protectedPart.Verify(); err != nil {
				if journalStore != nil {
					dctx, dcancel := context.WithTimeout(context.Background(), 10*time.Second)
					_ = journalStore.DeleteReplaceJournal(dctx, id)
					dcancel()
				}
				return errors.Join(err, recordFinalizeConflict("local_corrupt", "Partial file protection invalidated before displacing target"))
			}

			// Step 1: Displace verified original A to planned unique backup path.
			disp, dispErr := platform.DisplaceApprovedTarget(j.LocalPath, backupPath, d.approvedReplace)
			if dispErr != nil {
				if journalStore != nil {
					dctx, dcancel := context.WithTimeout(context.Background(), 10*time.Second)
					_ = journalStore.DeleteReplaceJournal(dctx, id)
					dcancel()
				}
				return errors.Join(dispErr, recordFinalizeConflict("target_exists", "Destination changed or became unavailable; fresh replacement decision required"))
			}
			displaced = disp
			if d.onFinalizeStep != nil {
				d.onFinalizeStep("after_displace_a")
			}

			// Step 2: Publish the exact protected handle B exclusively (ReplaceIfExists=false).
			if pubErr := protectedPart.PublishExclusive(j.LocalPath); pubErr != nil {
				restoreErr := displaced.RestoreExclusive(j.LocalPath)
				displaced.Close()
				displaced = nil
				if restoreErr == nil {
					if journalStore != nil {
						dctx, dcancel := context.WithTimeout(context.Background(), 10*time.Second)
						_ = journalStore.DeleteReplaceJournal(dctx, id)
						dcancel()
					}
					return errors.Join(pubErr, recordFinalizeConflict("target_exists", "Destination publication failed; original restored"))
				}
				combined := errors.Join(pubErr, fmt.Errorf("restore original failed: %w", restoreErr))
				if journalStore != nil {
					rj.Phase = ReplacePhaseRecoveryRequired
					rj.LastError = combined.Error()
					rj.UpdatedAt = time.Now().UTC()
					jctx, jcancel := context.WithTimeout(context.Background(), 10*time.Second)
					_ = journalStore.SaveReplaceJournal(jctx, rj)
					jcancel()
				}
				return errors.Join(combined, recordFinalizeConflict(CategoryRecoveryRequired, "Interrupted replacement requires recovery"))
			}
			// Release both handles promptly after publication succeeds; DB completion commits before backup disposal.
			_ = protectedPart.Close()
			displaced.Close()
			displaced = nil
			if d.onFinalizeStep != nil {
				d.onFinalizeStep("after_publish_b")
			}
		} else {
			if err := protectedPart.PublishExclusive(j.LocalPath); err != nil {
				return errors.Join(err, recordFinalizeConflict("target_exists", "Cannot publish download without replacing the target"))
			}
			_ = protectedPart.Close()
		}
	}
	if d.onFinalizeStep != nil {
		d.onFinalizeStep("after_move")
	}
	if d.onFinalizeStep != nil {
		d.onFinalizeStep("before_commit")
	}
	var commitErr error
	if d.commitComplete != nil {
		commitErr = d.commitComplete()
	} else {
		finCommitCtx, finCommitCancel := context.WithTimeout(context.Background(), 10*time.Second)
		commitErr = d.store.UpdateJobState(finCommitCtx, id, StateCompleted, "", "")
		finCommitCancel()
	}
	if commitErr != nil {
		// Leave replace_journals and backup A intact for startup reconciliation.
		return commitErr
	}

	// Step 3: After completion is durable in DB, dispose of owned backup A by exact identity.
	if activeJournal != nil {
		if journalStore != nil {
			activeJournal.Phase = ReplacePhaseCommitted
			activeJournal.UpdatedAt = time.Now().UTC()
			jctx, jcancel := context.WithTimeout(context.Background(), 10*time.Second)
			_ = journalStore.SaveReplaceJournal(jctx, *activeJournal)
			jcancel()
		}
		if d.onFinalizeStep != nil {
			d.onFinalizeStep("after_commit_before_cleanup")
		}
		disposeErr := platform.DeleteVerifiedBackup(
			activeJournal.BackupPath,
			activeJournal.OrigIdentity,
			activeJournal.OrigSize,
			activeJournal.OrigModTime,
		)
		if disposeErr == nil || errors.Is(disposeErr, os.ErrNotExist) {
			if journalStore != nil {
				dctx, dcancel := context.WithTimeout(context.Background(), 10*time.Second)
				_ = journalStore.DeleteReplaceJournal(dctx, id)
				dcancel()
			}
		} else {
			recorded := false
			if d.onBackupCleanupFailed != nil {
				if recErr := d.onBackupCleanupFailed(*activeJournal, disposeErr); recErr == nil {
					recorded = true
				}
			}
			if recorded && journalStore != nil {
				dctx, dcancel := context.WithTimeout(context.Background(), 10*time.Second)
				_ = journalStore.DeleteReplaceJournal(dctx, id)
				dcancel()
			} else if journalStore != nil {
				activeJournal.Phase = ReplacePhaseCommitted
				activeJournal.LastError = disposeErr.Error()
				activeJournal.UpdatedAt = time.Now().UTC()
				jctx, jcancel := context.WithTimeout(context.Background(), 10*time.Second)
				_ = journalStore.SaveReplaceJournal(jctx, *activeJournal)
				jcancel()
			}
		}
	}
	return nil
}

func sameDownload(j *Job, e *drive.RemoteEntry) bool {
	return e != nil && e.ID == j.RemoteFileID && !e.SizeMissing && e.Size == j.TotalBytes &&
		!e.Trashed && !e.IsFolder && !e.IsShortcut && !e.IsGoogleNative && e.CanDownload &&
		(j.RemoteVersion == "" || j.RemoteVersion == e.Version) &&
		(j.RemoteChecksum == "" || j.RemoteChecksum == RemoteDigest(e))
}

func (d *Downloader) receive(ctx context.Context, job *Job, partPath string, retry *requestRetry) (result error) {
	id := job.ID
	if info, err := os.Lstat(partPath); err == nil && !info.Mode().IsRegular() {
		return mismatch(ctx, d.store, job, "local_corrupt", "Invalid partial file")
	}
	var f *os.File
	var err error
	fresh := job.ConfirmedOffset == 0 && job.ErrorCategory != restartApproved && job.LocalFileIdentity == ""
	if fresh {
		f, err = os.OpenFile(partPath, os.O_CREATE|os.O_EXCL|os.O_RDWR, 0600)
		if errors.Is(err, os.ErrExist) {
			return mismatch(ctx, d.store, job, "local_corrupt", "Unexpected existing partial file")
		}
	} else {
		f, err = os.OpenFile(partPath, os.O_CREATE|os.O_RDWR, 0600)
	}
	if err != nil {
		return errors.Join(err, d.store.UpdateJobState(ctx, id, StateActionRequired, "local_io", "Cannot open partial file"))
	}
	defer func() { result = errors.Join(result, f.Close()) }()
	stat, err := f.Stat()
	if err != nil {
		return err
	}
	if !stat.Mode().IsRegular() {
		return mismatch(ctx, d.store, job, "local_corrupt", "Invalid partial file")
	}
	if target, err := os.Stat(job.LocalPath); err == nil && os.SameFile(stat, target) {
		return mismatch(ctx, d.store, job, "target_exists", "Partial file aliases the destination")
	}
	idFn := d.stableIdentity
	if idFn == nil {
		idFn = platform.StableFileIdentity
	}
	fileID, idErr := idFn(f)
	if idErr != nil || fileID == "" {
		return mismatch(ctx, d.store, job, "local_corrupt", "Cannot verify partial file identity")
	}
	if job.LocalFileIdentity != "" && job.LocalFileIdentity != fileID {
		return mismatch(ctx, d.store, job, "local_corrupt", "Partial file identity changed")
	}
	if d.onPartOpen != nil {
		if err := d.onPartOpen(partPath, stat); err != nil {
			return mismatch(ctx, d.store, job, "path_conflict", err.Error())
		}
	}
	if job.LocalFileIdentity == "" {
		job.LocalFileIdentity = fileID
		if err := d.store.SaveEvidence(ctx, job); err != nil {
			return err
		}
	}
	offset := job.ConfirmedOffset
	if job.ErrorCategory == restartApproved {
		offset = 0
		job.ConfirmedOffset = 0
		if err := f.Truncate(0); err != nil {
			return err
		}
		if err := d.store.UpdateConfirmedOffset(ctx, id, 0, time.Now().UTC()); err != nil {
			return err
		}
	}
	if stat.Size() < offset {
		return mismatch(ctx, d.store, job, "local_corrupt", "Some downloaded chunks are missing (Partial file shorter than checkpoint). Restart the download from the beginning.")
	}
	if stat.Size() > offset {
		if err := f.Truncate(offset); err != nil {
			return err
		}
	}
	if err := f.Sync(); err != nil {
		return err
	}
	if err := d.store.UpdateJobState(ctx, id, StateTransferring, "", ""); err != nil {
		return err
	}

	for offset < job.TotalBytes {
		if err := ctx.Err(); err != nil {
			return err
		}

		end := offset + job.ChunkSize - 1
		if end >= job.TotalBytes {
			end = job.TotalBytes - 1
		}

		n, err := retryReadCost(ctx, retry, StateTransferring, CostMedia, func() (int64, error) {
			if _, err := f.Seek(offset, io.SeekStart); err != nil {
				return 0, err
			}
			var destination io.Writer = f
			activity := beginAttempt(ctx, offset, end-offset+1)
			if activity != nil {
				destination = fileWriter{Writer: f, attempt: activity}
			}
			if d.limiter != nil {
				destination = newThrottledWriter(ctx, destination, d.limiter)
			}
			n, err := d.drive.DownloadRange(ctx, job.RemoteFileID, offset, end, job.TotalBytes, destination)
			if activity != nil {
				activity.finished.Store(true)
			}

			if err == nil && n <= 0 {
				err = drive.ErrShortRead
			}
			if err != nil {
				// Never replay a range over an uncommitted tail.
				if truncErr := f.Truncate(offset); truncErr != nil {
					return 0, truncErr
				}
				if syncErr := f.Sync(); syncErr != nil {
					return 0, syncErr
				}
			}
			return n, err
		})
		if err != nil {
			return retry.fail(ctx, err)
		}
		if err := f.Sync(); err != nil {
			return err
		}
		offset += n
		if err := d.store.UpdateConfirmedOffset(ctx, id, offset, d.now().UTC()); err != nil {
			return err
		}
	}

	return nil
}
