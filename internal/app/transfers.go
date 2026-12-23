package app

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/KnightChaser/gdtm/internal/auth"
	"github.com/KnightChaser/gdtm/internal/checkpoint"
	"github.com/KnightChaser/gdtm/internal/platform"
	"github.com/KnightChaser/gdtm/internal/transfer"
	"github.com/google/uuid"
)

func (a *App) preflightGate(step string) {
	a.mu.Lock()
	fn := a.onPreflightStep
	a.mu.Unlock()
	if fn != nil {
		fn(step)
	}
}

// admitBoundJob atomically revalidates closing state and the captured (accountID, expectedGen)
// snapshot under controlMu immediately before admitting job into Manager and SQLite.
func (a *App) admitBoundJob(ctx context.Context, accountID string, expectedGen uint64, job *transfer.Job) error {
	a.controlMu.Lock()
	defer a.controlMu.Unlock()
	a.mu.Lock()
	closing := a.closing
	a.mu.Unlock()
	if closing {
		return transfer.ErrInvalidTransition
	}
	if err := a.authSvc.ValidateAccountGeneration(ctx, accountID, expectedGen); err != nil {
		return err
	}
	return a.manager.EnqueueWithCommit(job, func() error {
		return a.store.CreateJob(ctx, job)
	})
}

// EnqueueUpload queues a local file for upload to remoteParentID.
func (a *App) EnqueueUpload(localPath, remoteParentID string) (JobView, error) {
	opCtx, ok := a.beginTransferContext()
	if !ok {
		return JobView{}, transfer.ErrInvalidTransition
	}
	defer a.transfers.Done()

	if a.store == nil || a.manager == nil {
		return JobView{}, errors.New("transfer manager not initialized")
	}
	ctx := context.Background()
	acct, gen, boundCtx, err := a.authSvc.CaptureAccount(opCtx)
	if err != nil {
		return JobView{}, err
	}
	a.preflightGate("after_capture")
	info, err := os.Stat(localPath)
	if err != nil {
		return JobView{}, err
	}
	if info.IsDir() {
		return JobView{}, errors.New("directory upload is not supported in MVP; select files")
	}
	if remoteParentID == "" {
		remoteParentID = "root"
	}
	if a.driveCli != nil && remoteParentID != "root" {
		if _, err := a.driveCli.ValidateFolder(boundCtx, remoteParentID); err != nil {
			return JobView{}, err
		}
	}
	a.preflightGate("before_admit")

	a.mu.Lock()
	chunkSize := a.prefs.ChunkSizeBytes
	a.mu.Unlock()

	jobID := transfer.JobID(uuid.NewString())
	if err := a.paths.ReserveUpload(jobID, localPath); err != nil {
		return JobView{}, err
	}

	now := time.Now().UTC()
	job := &transfer.Job{
		ID:                jobID,
		Direction:         transfer.DirectionUpload,
		AccountID:         acct.ID,
		LocalPath:         localPath,
		LocalFileIdentity: info.ModTime().UTC().Format(time.RFC3339Nano),
		RemoteParentID:    remoteParentID,
		OriginalName:      filepath.Base(localPath),
		MimeType:          "application/octet-stream",
		TotalBytes:        info.Size(),
		ChunkSize:         chunkSize,
		State:             transfer.StateQueued,
		CreatedAt:         now,
		UpdatedAt:         now,
	}
	if err := a.admitBoundJob(ctx, acct.ID, gen, job); err != nil {
		a.paths.Release(job.ID)
		return JobView{}, err
	}
	return a.toJobView(job), nil
}

// BatchEnqueueItemError describes a per-file failure during EnqueueUploadBatch.
type BatchEnqueueItemError struct {
	Path  string `json:"path"`
	Error string `json:"error"`
}

// BatchEnqueueResult returns successfully queued jobs and per-item errors.
type BatchEnqueueResult struct {
	Jobs   []JobView               `json:"jobs"`
	Errors []BatchEnqueueItemError `json:"errors,omitempty"`
}

// EnqueueUploadBatch queues multiple local files to remoteParentID, validating the destination folder once.
func (a *App) EnqueueUploadBatch(localPaths []string, remoteParentID string) (BatchEnqueueResult, error) {
	opCtx, ok := a.beginTransferContext()
	if !ok {
		return BatchEnqueueResult{}, transfer.ErrInvalidTransition
	}
	defer a.transfers.Done()

	if a.store == nil || a.manager == nil {
		return BatchEnqueueResult{}, errors.New("transfer manager not initialized")
	}
	ctx := context.Background()
	acct, gen, boundCtx, err := a.authSvc.CaptureAccount(opCtx)
	if err != nil {
		return BatchEnqueueResult{}, err
	}
	a.preflightGate("after_capture")
	if remoteParentID == "" {
		remoteParentID = "root"
	}
	if a.driveCli != nil && remoteParentID != "root" {
		if _, err := a.driveCli.ValidateFolder(boundCtx, remoteParentID); err != nil {
			return BatchEnqueueResult{}, err
		}
	}
	a.preflightGate("before_admit")

	a.mu.Lock()
	chunkSize := a.prefs.ChunkSizeBytes
	a.mu.Unlock()

	endProducer := a.manager.BeginBatchProducer()
	defer endProducer()

	res := BatchEnqueueResult{Jobs: make([]JobView, 0, len(localPaths))}
	for i, localPath := range localPaths {
		if i > 0 {
			a.preflightGate("between_batch_items")
		}
		if err := opCtx.Err(); err != nil {
			rem := localPaths[i:]
			a.manager.RecordBatchAdmissionFailure(len(rem))
			for _, remPath := range rem {
				res.Errors = append(res.Errors, BatchEnqueueItemError{Path: remPath, Error: err.Error()})
			}
			break
		}
		info, err := os.Stat(localPath)
		if err != nil {
			a.manager.RecordBatchAdmissionFailure(1)
			res.Errors = append(res.Errors, BatchEnqueueItemError{Path: localPath, Error: err.Error()})
			continue
		}
		if info.IsDir() {
			a.manager.RecordBatchAdmissionFailure(1)
			res.Errors = append(res.Errors, BatchEnqueueItemError{Path: localPath, Error: "directory upload is not supported in MVP; select files"})
			continue
		}
		jobID := transfer.JobID(uuid.NewString())
		if err := a.paths.ReserveUpload(jobID, localPath); err != nil {
			a.manager.RecordBatchAdmissionFailure(1)
			res.Errors = append(res.Errors, BatchEnqueueItemError{Path: localPath, Error: err.Error()})
			continue
		}
		now := time.Now().UTC()
		job := &transfer.Job{
			ID:                jobID,
			Direction:         transfer.DirectionUpload,
			AccountID:         acct.ID,
			LocalPath:         localPath,
			LocalFileIdentity: info.ModTime().UTC().Format(time.RFC3339Nano),
			RemoteParentID:    remoteParentID,
			OriginalName:      filepath.Base(localPath),
			MimeType:          "application/octet-stream",
			TotalBytes:        info.Size(),
			ChunkSize:         chunkSize,
			State:             transfer.StateQueued,
			CreatedAt:         now,
			UpdatedAt:         now,
		}
		if err := a.admitBoundJob(ctx, acct.ID, gen, job); err != nil {
			a.paths.Release(job.ID)
			a.manager.RecordBatchAdmissionFailure(1)
			res.Errors = append(res.Errors, BatchEnqueueItemError{Path: localPath, Error: err.Error()})
			if errors.Is(err, auth.ErrAccountMismatch) || errors.Is(err, auth.ErrNotSignedIn) || errors.Is(err, transfer.ErrInvalidTransition) {
				if rem := localPaths[i+1:]; len(rem) > 0 {
					a.manager.RecordBatchAdmissionFailure(len(rem))
					for _, remPath := range rem {
						res.Errors = append(res.Errors, BatchEnqueueItemError{Path: remPath, Error: err.Error()})
					}
				}
				break
			}
			continue
		}
		res.Jobs = append(res.Jobs, a.toJobView(job))
	}
	return res, nil
}

// DownloadConflict describes whether a download target file already exists locally.
type DownloadConflict struct {
	Exists        bool   `json:"exists"`
	TargetPath    string `json:"targetPath"`
	SuggestedName string `json:"suggestedName,omitempty"`
	ApprovalToken string `json:"approvalToken,omitempty"`
}

// CheckDownloadConflict checks whether fileName already exists in destDir,
// captures backend-owned target identity for any eligible existing file,
// and suggests a unique name.
func (a *App) CheckDownloadConflict(destDir, fileName string) (DownloadConflict, error) {
	if !a.beginTransfer() {
		return DownloadConflict{}, transfer.ErrInvalidTransition
	}
	defer a.transfers.Done()
	targetPath, err := platform.SafeTargetPath(destDir, fileName)
	if err != nil {
		return DownloadConflict{}, err
	}
	reserved := a.paths != nil && a.paths.IsTargetReserved(targetPath)
	ident, idErr := platform.CaptureTargetIdentity(targetPath)
	if errors.Is(idErr, os.ErrNotExist) && !reserved {
		return DownloadConflict{Exists: false, TargetPath: targetPath}, nil
	}
	if idErr != nil && !errors.Is(idErr, os.ErrNotExist) && !errors.Is(idErr, platform.ErrIdentityMismatch) {
		return DownloadConflict{}, idErr
	}
	_, suggested, err := a.paths.SuggestUniqueName(destDir, fileName)
	if err != nil {
		return DownloadConflict{}, err
	}
	var token string
	if idErr == nil && !reserved {
		token = uuid.NewString()
		a.mu.Lock()
		curInstance := a.instanceGen
		if a.pendingReplaceApprovals == nil {
			a.pendingReplaceApprovals = make(map[string]replaceConsent)
		}
		if len(a.pendingReplaceApprovals) >= 256 {
			var oldestKey string
			var oldestTime time.Time
			for k, v := range a.pendingReplaceApprovals {
				if oldestKey == "" || v.CreatedAt.Before(oldestTime) {
					oldestKey, oldestTime = k, v.CreatedAt
				}
			}
			delete(a.pendingReplaceApprovals, oldestKey)
		}
		a.pendingReplaceApprovals[token] = replaceConsent{
			TargetPath:  targetPath,
			Identity:    ident,
			Operation:   "single_replace",
			InstanceGen: curInstance,
			CreatedAt:   time.Now().UTC(),
		}
		a.mu.Unlock()
	}
	return DownloadConflict{
		Exists:        true,
		TargetPath:    targetPath,
		SuggestedName: suggested,
		ApprovalToken: token,
	}, nil
}

var errDownloadSkipped = errors.New("download skipped: target already exists")

// BatchDownloadItem describes one requested Drive file within EnqueueDownloadBatch.
type BatchDownloadItem struct {
	RemoteFileID  string `json:"remoteFileId"`
	Name          string `json:"name,omitempty"`
	ApprovalToken string `json:"approvalToken,omitempty"`
	BatchID       string `json:"batchId,omitempty"`
}

// BatchReplacePrep holds batch-scoped single-use replacement approvals bound to one batch operation.
type BatchReplacePrep struct {
	BatchID string              `json:"batchId"`
	Items   []BatchDownloadItem `json:"items"`
}

const batchApprovalTTL = 15 * time.Minute

// PrepareDownloadBatchReplace inspects every selected download target in destDir and mints
// batch-scoped single-use replacement approvals isolated from single-file prompts and other batches.
// Absent targets receive no approval token and use exclusive creation; ineligible targets receive no token.
func (a *App) PrepareDownloadBatchReplace(items []BatchDownloadItem, destDir string) (BatchReplacePrep, error) {
	if !a.beginTransfer() {
		return BatchReplacePrep{}, transfer.ErrInvalidTransition
	}
	defer a.transfers.Done()

	now := time.Now().UTC()
	batchID := uuid.NewString()
	a.mu.Lock()
	curInstance := a.instanceGen
	// Prune expired batch scopes opportunistically.
	for id, sc := range a.batchReplaceApprovals {
		if sc == nil || now.After(sc.ExpiresAt) || sc.InstanceGen != curInstance {
			delete(a.batchReplaceApprovals, id)
		}
	}
	a.mu.Unlock()

	tokens := make(map[string]replaceConsent)
	out := make([]BatchDownloadItem, len(items))
	for i, item := range items {
		out[i] = BatchDownloadItem{
			RemoteFileID: item.RemoteFileID,
			Name:         item.Name,
			BatchID:      batchID,
		}
		if strings.TrimSpace(item.Name) == "" {
			continue
		}
		targetPath, err := platform.SafeTargetPath(destDir, item.Name)
		if err != nil {
			continue
		}
		reserved := a.paths != nil && a.paths.IsTargetReserved(targetPath)
		ident, idErr := platform.CaptureTargetIdentity(targetPath)
		if idErr == nil && !reserved {
			tok := uuid.NewString()
			tokens[tok] = replaceConsent{
				TargetPath:   targetPath,
				Identity:     ident,
				RemoteFileID: item.RemoteFileID,
				Operation:    "batch_replace",
				InstanceGen:  curInstance,
				BatchID:      batchID,
				CreatedAt:    now,
			}
			out[i].ApprovalToken = tok
		}
	}

	if len(tokens) > 0 {
		a.mu.Lock()
		if a.instanceGen == curInstance && !a.closing && !a.resetting && !a.unavailable {
			if a.batchReplaceApprovals == nil {
				a.batchReplaceApprovals = make(map[string]*batchApprovalScope)
			}
			a.batchReplaceApprovals[batchID] = &batchApprovalScope{
				BatchID:     batchID,
				DestDir:     destDir,
				InstanceGen: curInstance,
				CreatedAt:   now,
				ExpiresAt:   now.Add(batchApprovalTTL),
				Tokens:      tokens,
			}
		}
		a.mu.Unlock()
	}

	return BatchReplacePrep{BatchID: batchID, Items: out}, nil
}

// CancelDownloadBatchApprovals releases any unconsumed batch-scoped replacement approvals.
func (a *App) CancelDownloadBatchApprovals(batchID string) {
	if batchID == "" {
		return
	}
	a.mu.Lock()
	delete(a.batchReplaceApprovals, batchID)
	a.mu.Unlock()
}

func (a *App) pendingApprovalCounts() (singleCount, batchScopes, batchTokens int) {
	a.mu.Lock()
	defer a.mu.Unlock()
	singleCount = len(a.pendingReplaceApprovals)
	batchScopes = len(a.batchReplaceApprovals)
	for _, sc := range a.batchReplaceApprovals {
		if sc != nil {
			batchTokens += len(sc.Tokens)
		}
	}
	return singleCount, batchScopes, batchTokens
}

// BatchDownloadOutcome records the per-item decision for one selected download.
type BatchDownloadOutcome struct {
	RemoteFileID string `json:"remoteFileId"`
	Name         string `json:"name,omitempty"`
	Status       string `json:"status"` // "admitted", "skipped", "rejected", "unattempted"
	JobID        string `json:"jobId,omitempty"`
	Error        string `json:"error,omitempty"`
}

// BatchDownloadResult returns accepted jobs and complete per-item accounting for a batch download.
// Invariant: Selected == Admitted + Skipped + Rejected + Unattempted.
type BatchDownloadResult struct {
	Jobs        []JobView              `json:"jobs"`
	Outcomes    []BatchDownloadOutcome `json:"outcomes"`
	Selected    int                    `json:"selected"`
	Admitted    int                    `json:"admitted"`
	Skipped     int                    `json:"skipped"`
	Rejected    int                    `json:"rejected"`
	Unattempted int                    `json:"unattempted"`
}

// EnqueueDownload queues a remote Drive file for download into destDir.
func (a *App) EnqueueDownload(remoteFileID, destDir string) (JobView, error) {
	return a.EnqueueDownloadWithPolicy(remoteFileID, destDir, "", "")
}

// EnqueueDownloadWithPolicy enqueues a download with an explicit conflict policy ("", "replace", or "rename").
func (a *App) EnqueueDownloadWithPolicy(remoteFileID, destDir, conflictPolicy, customName string) (JobView, error) {
	opCtx, ok := a.beginTransferContext()
	if !ok {
		return JobView{}, transfer.ErrInvalidTransition
	}
	defer a.transfers.Done()

	if a.store == nil || a.manager == nil {
		return JobView{}, errors.New("transfer manager not initialized")
	}
	acct, gen, boundCtx, err := a.authSvc.CaptureAccount(opCtx)
	if err != nil {
		return JobView{}, err
	}
	a.preflightGate("after_capture")
	return a.enqueueDownloadItem(acct, gen, boundCtx, remoteFileID, destDir, conflictPolicy, customName, "")
}

// EnqueueDownloadBatch validates and enqueues multiple Drive downloads under one scoped batch producer
// and one captured account snapshot, returning complete per-item accounting.
func (a *App) EnqueueDownloadBatch(items []BatchDownloadItem, destDir, conflictPolicy string) (BatchDownloadResult, error) {
	// Always release any batch-scoped approval state referenced by this call on every exit path.
	seenBatchIDs := make(map[string]struct{})
	for _, it := range items {
		if bid := strings.TrimSpace(it.BatchID); bid != "" {
			seenBatchIDs[bid] = struct{}{}
		}
	}
	defer func() {
		if len(seenBatchIDs) == 0 {
			return
		}
		a.mu.Lock()
		for bid := range seenBatchIDs {
			delete(a.batchReplaceApprovals, bid)
		}
		a.mu.Unlock()
	}()

	opCtx, ok := a.beginTransferContext()
	if !ok {
		return BatchDownloadResult{}, transfer.ErrInvalidTransition
	}
	defer a.transfers.Done()

	if a.store == nil || a.manager == nil {
		return BatchDownloadResult{}, errors.New("transfer manager not initialized")
	}
	policy := strings.TrimSpace(conflictPolicy)
	if policy == "" {
		policy = "rename"
	}
	switch policy {
	case "rename", "skip", "replace":
	default:
		return BatchDownloadResult{}, fmt.Errorf("unsupported batch download conflict policy: %q", policy)
	}

	res := BatchDownloadResult{
		Jobs:     make([]JobView, 0, len(items)),
		Outcomes: make([]BatchDownloadOutcome, 0, len(items)),
		Selected: len(items),
	}
	if len(items) == 0 {
		return res, nil
	}

	acct, gen, boundCtx, err := a.authSvc.CaptureAccount(opCtx)
	if err != nil {
		return BatchDownloadResult{}, err
	}
	a.preflightGate("after_capture")

	endProducer := a.manager.BeginBatchProducer()
	defer endProducer()

	for i, item := range items {
		if i > 0 {
			a.preflightGate("between_batch_items")
		}
		if err := opCtx.Err(); err != nil {
			rem := items[i:]
			res.Unattempted += len(rem)
			a.manager.RecordBatchAdmissionFailure(len(rem))
			for _, remItem := range rem {
				res.Outcomes = append(res.Outcomes, BatchDownloadOutcome{
					RemoteFileID: remItem.RemoteFileID,
					Name:         remItem.Name,
					Status:       "unattempted",
					Error:        err.Error(),
				})
			}
			break
		}

		itemPolicy := policy
		itemArg := ""
		itemBatchID := strings.TrimSpace(item.BatchID)
		if policy == "replace" {
			if tok := strings.TrimSpace(item.ApprovalToken); tok != "" {
				itemPolicy = "replace"
				itemArg = tok
			} else {
				// Never silently overwrite when approval is missing; allow only if target does not exist.
				itemPolicy = "batch_no_replace"
			}
		}

		jv, err := a.enqueueDownloadItem(acct, gen, boundCtx, item.RemoteFileID, destDir, itemPolicy, itemArg, itemBatchID)
		if err != nil {
			if policy == "skip" && errors.Is(err, errDownloadSkipped) {
				res.Skipped++
				res.Outcomes = append(res.Outcomes, BatchDownloadOutcome{
					RemoteFileID: item.RemoteFileID,
					Name:         item.Name,
					Status:       "skipped",
				})
				continue
			}

			fatal := errors.Is(err, context.Canceled) ||
				errors.Is(err, context.DeadlineExceeded) ||
				errors.Is(err, auth.ErrAccountMismatch) ||
				errors.Is(err, auth.ErrNotSignedIn) ||
				errors.Is(err, transfer.ErrInvalidTransition)

			res.Rejected++
			a.manager.RecordBatchAdmissionFailure(1)
			res.Outcomes = append(res.Outcomes, BatchDownloadOutcome{
				RemoteFileID: item.RemoteFileID,
				Name:         item.Name,
				Status:       "rejected",
				Error:        err.Error(),
			})
			if fatal {
				if rem := items[i+1:]; len(rem) > 0 {
					res.Unattempted += len(rem)
					a.manager.RecordBatchAdmissionFailure(len(rem))
					for _, remItem := range rem {
						res.Outcomes = append(res.Outcomes, BatchDownloadOutcome{
							RemoteFileID: remItem.RemoteFileID,
							Name:         remItem.Name,
							Status:       "unattempted",
							Error:        err.Error(),
						})
					}
				}
				break
			}
			continue
		}

		res.Admitted++
		res.Jobs = append(res.Jobs, jv)
		res.Outcomes = append(res.Outcomes, BatchDownloadOutcome{
			RemoteFileID: item.RemoteFileID,
			Name:         jv.OriginalName,
			Status:       "admitted",
			JobID:        jv.ID,
		})
	}
	return res, nil
}

func (a *App) enqueueDownloadItem(
	acct *auth.Account,
	gen uint64,
	boundCtx context.Context,
	remoteFileID, destDir, conflictPolicy, customName, batchID string,
) (JobView, error) {
	ctx := context.Background()
	meta, err := a.driveCli.GetFileMetadata(boundCtx, remoteFileID)
	if err != nil {
		return JobView{}, err
	}
	if meta.UnsupportedReason != "" {
		return JobView{}, errors.New(meta.UnsupportedReason)
	}
	a.preflightGate("before_admit")
	id := transfer.JobID(uuid.NewString())
	var cand downloadCandidate
	switch conflictPolicy {
	case "rename":
		if trimmed := strings.TrimSpace(customName); trimmed != "" {
			cand, err = a.paths.ReserveNewDownload(id, destDir, trimmed, true)
		} else {
			cand, err = a.paths.ReserveUniqueDownload(id, destDir, meta.Name)
		}
	case "skip":
		cand, err = a.paths.ReserveNewDownload(id, destDir, meta.Name, true)
		if err != nil {
			if targetPath, pErr := platform.SafeTargetPath(destDir, meta.Name); pErr == nil {
				if a.paths.IsTargetReserved(targetPath) {
					return JobView{}, fmt.Errorf("%w: %w", errDownloadSkipped, err)
				}
				if _, stErr := os.Stat(targetPath); stErr == nil {
					return JobView{}, fmt.Errorf("%w: %w", errDownloadSkipped, err)
				}
			}
		}
	case "batch_no_replace":
		cand, err = a.paths.ReserveNewDownload(id, destDir, meta.Name, true)
	case "replace":
		cand, err = a.paths.ReserveNewDownload(id, destDir, meta.Name, false)
	default:
		cand, err = a.paths.ReserveNewDownload(id, destDir, meta.Name, false)
	}
	if err != nil {
		return JobView{}, err
	}
	committed := false
	defer func() {
		if committed {
			return
		}
		a.paths.Release(id)
		a.mu.Lock()
		delete(a.replaceJobs, id)
		a.mu.Unlock()
	}()

	checkSpace := a.checkDestSpace
	if checkSpace == nil {
		checkSpace = platform.CheckDestinationSpace
	}
	if err := checkSpace(destDir, meta.Size); err != nil {
		return JobView{}, err
	}

	var approvedConsent *replaceConsent
	if conflictPolicy == "replace" {
		token := strings.TrimSpace(customName)
		if token == "" {
			return JobView{}, fmt.Errorf("%w: replace requires a fresh conflict approval for the current destination file", platform.ErrIdentityMismatch)
		}
		now := time.Now().UTC()
		a.mu.Lock()
		curInstance := a.instanceGen
		var (
			consent replaceConsent
			ok      bool
		)
		if batchID != "" {
			if scope := a.batchReplaceApprovals[batchID]; scope != nil && scope.InstanceGen == curInstance && !now.After(scope.ExpiresAt) {
				consent, ok = scope.Tokens[token]
				if ok {
					delete(scope.Tokens, token) // single-use approval
				}
			}
		} else {
			consent, ok = a.pendingReplaceApprovals[token]
			if ok {
				delete(a.pendingReplaceApprovals, token) // single-use approval
			}
		}
		a.mu.Unlock()
		if !ok {
			return JobView{}, fmt.Errorf("%w: replacement approval is missing, expired, or already used", platform.ErrIdentityMismatch)
		}
		if consent.InstanceGen != 0 && consent.InstanceGen != curInstance {
			return JobView{}, fmt.Errorf("%w: replacement approval belongs to a previous application session", platform.ErrIdentityMismatch)
		}
		if consent.TargetPath != cand.TargetPath {
			return JobView{}, fmt.Errorf("%w: replacement approval does not match destination path", platform.ErrIdentityMismatch)
		}
		if batchID != "" {
			if consent.Operation != "batch_replace" || consent.BatchID != batchID {
				return JobView{}, fmt.Errorf("%w: replacement approval does not match batch operation", platform.ErrIdentityMismatch)
			}
			if consent.RemoteFileID != "" && consent.RemoteFileID != remoteFileID {
				return JobView{}, fmt.Errorf("%w: replacement approval does not match requested file", platform.ErrIdentityMismatch)
			}
		} else if consent.Operation != "" && consent.Operation != "single_replace" {
			return JobView{}, fmt.Errorf("%w: replacement approval does not match single-file operation", platform.ErrIdentityMismatch)
		}
		currentIdent, idErr := platform.CaptureTargetIdentity(cand.TargetPath)
		if idErr != nil {
			return JobView{}, fmt.Errorf("%w: destination changed or became unavailable while prompt was open", platform.ErrIdentityMismatch)
		}
		if currentIdent != consent.Identity {
			return JobView{}, fmt.Errorf("%w: destination file changed while conflict prompt was open", platform.ErrIdentityMismatch)
		}
		approvedConsent = &consent
	}

	a.mu.Lock()
	chunkSize := a.prefs.ChunkSizeBytes
	if approvedConsent != nil {
		if a.replaceJobs == nil {
			a.replaceJobs = make(map[transfer.JobID]replaceConsent)
		}
		a.replaceJobs[id] = *approvedConsent
	}
	a.mu.Unlock()

	now := time.Now().UTC()
	job := &transfer.Job{
		ID:            id,
		Direction:     transfer.DirectionDownload,
		AccountID:     acct.ID,
		LocalPath:     cand.TargetPath,
		PartPath:      cand.PartPath,
		RemoteFileID:  meta.ID,
		RemoteVersion: meta.Version,
		OriginalName:  cand.OriginalName,
		MimeType:      meta.MimeType,
		TotalBytes:    meta.Size,
		ChunkSize:     chunkSize,
		State:         transfer.StateQueued,
		CreatedAt:     now,
		UpdatedAt:     now,
	}
	if err := a.admitBoundJob(ctx, acct.ID, gen, job); err != nil {
		return JobView{}, err
	}
	committed = true
	return a.toJobView(job), nil
}

// ListJobs returns all persisted jobs formatted with current preferences.
func (a *App) ListJobs() ([]JobView, error) {
	if !a.beginTransfer() {
		return nil, transfer.ErrInvalidTransition
	}
	defer a.transfers.Done()

	if a.store == nil {
		return nil, nil
	}
	a.viewMu.Lock()
	defer a.viewMu.Unlock()
	jobs, err := a.store.ListJobs(context.Background())
	if err != nil {
		return nil, err
	}
	views := make([]JobView, 0, len(jobs))
	for _, j := range jobs {
		views = append(views, a.versionedView(j, a.activityFor(j)))
	}
	return views, nil
}

type transferCommand func(context.Context, transfer.JobID) error

func (a *App) runCommand(id string, command transferCommand) error {
	if !a.beginTransfer() {
		return transfer.ErrInvalidTransition
	}
	defer a.transfers.Done()
	if a.manager == nil || a.store == nil {
		return errors.New("transfer manager not initialized")
	}
	return command(context.Background(), transfer.JobID(id))
}

func (a *App) PauseJob(id string) error {
	return a.runCommand(id, func(ctx context.Context, jid transfer.JobID) error {
		return a.manager.Pause(ctx, jid)
	})
}

func (a *App) ResumeJob(id string) error {
	return a.runCommand(id, func(ctx context.Context, jid transfer.JobID) error {
		if reason := a.paths.ConflictReason(jid); reason != "" {
			return fmt.Errorf("%w: %s", ErrPathReserved, reason)
		}
		a.controlMu.Lock()
		defer a.controlMu.Unlock()
		return a.manager.Resume(ctx, jid)
	})
}

// RestartExpiredUpload authorizes a new session for the same Drive ID.
func (a *App) RestartExpiredUpload(id string) error {
	return a.runCommand(id, func(ctx context.Context, jid transfer.JobID) error {
		a.controlMu.Lock()
		defer a.controlMu.Unlock()
		return a.manager.RestartExpiredUpload(ctx, jid)
	})
}

// AcknowledgeUnverified requests revalidation before accepting a missing checksum.
func (a *App) AcknowledgeUnverified(id string) error {
	return a.runCommand(id, func(ctx context.Context, jid transfer.JobID) error {
		a.controlMu.Lock()
		defer a.controlMu.Unlock()
		return a.manager.AcknowledgeUnverified(ctx, jid)
	})
}

func (a *App) CancelJob(id string) error {
	return a.runCommand(id, func(ctx context.Context, id transfer.JobID) error {
		a.cancelMu.Lock()
		defer a.cancelMu.Unlock()
		_, err := a.cancelAndClean(ctx, id)
		return err
	})
}

func (a *App) ensureNoUnresolvedReplaceJournal(ctx context.Context, ids ...transfer.JobID) error {
	if len(ids) == 0 || a.store == nil {
		return nil
	}
	lookup := a.getReplaceJournalLookup
	if lookup == nil {
		lookup = a.store.GetReplaceJournal
	}
	for _, id := range ids {
		rj, err := lookup(ctx, id)
		if err != nil {
			if errors.Is(err, checkpoint.ErrNotFound) {
				continue
			}
			return fmt.Errorf("%w: could not verify replacement journal for job %s: %w", transfer.ErrRecoveryRequired, id, err)
		}
		if rj != nil {
			return fmt.Errorf("%w: job %s has an unresolved replacement recovery journal (%s); resolve recovery before removing", transfer.ErrRecoveryRequired, id, rj.Phase)
		}
	}
	return nil
}

// Both callers hold cancelMu until all checkpoint writes have finished.
// Cancelled can be visible to the UI while the remote DELETE is in flight.
func (a *App) cancelAndClean(ctx context.Context, id transfer.JobID) (*transfer.Job, error) {
	if err := a.ensureNoUnresolvedReplaceJournal(ctx, id); err != nil {
		return nil, err
	}
	if err := a.manager.Cancel(ctx, id); err != nil {
		return nil, err
	}
	job, err := a.store.GetJob(ctx, id)
	if err != nil {
		return nil, err
	}
	return job, a.abortIncomplete(ctx, job)
}

func (a *App) abortIncomplete(ctx context.Context, job *transfer.Job) error {
	if job.Direction != transfer.DirectionUpload || job.State != transfer.StateCancelled || len(job.EncryptedSessionURI) == 0 {
		return nil
	}
	boundCtx, err := a.authSvc.BindAccount(ctx, job.AccountID)
	if err != nil {
		return errors.New("job cancelled; remote cleanup skipped due to account mismatch")
	}
	rawURI, err := a.protector.Unprotect(job.EncryptedSessionURI)
	if err != nil {
		return errors.New("job cancelled; session cleanup unavailable")
	}
	abortCtx, cancel := context.WithTimeout(boundCtx, 10*time.Second)
	defer cancel()
	if err = a.driveCli.AbortUploadSession(abortCtx, string(rawURI)); err != nil {
		return errors.New("job cancelled; remote cleanup failed")
	}
	// Clear only after successful cleanup so a failed abort remains retryable.
	if err = a.store.SaveEncryptedSessionURI(ctx, job.ID, nil, time.Now().UTC()); err != nil {
		return errors.Join(transfer.ErrRecoveryRequired, err)
	}
	return nil
}

// RemoveJob preserves the original upload source and completed downloads.
func (a *App) RemoveJob(id string) error {
	return a.runCommand(id, a.removeJob)
}

// MoveJob reorders a Queued or Paused job by delta (-1 up, +1 down).
func (a *App) MoveJob(id string, delta int) error {
	if !a.beginTransfer() {
		return transfer.ErrInvalidTransition
	}
	defer a.transfers.Done()
	if a.manager == nil || a.store == nil {
		return errors.New("transfer manager not initialized")
	}
	ctx := context.Background()
	return a.manager.MoveJob(
		ctx,
		transfer.JobID(id),
		delta,
		func() ([]transfer.JobID, error) {
			all, err := a.store.ListJobs(ctx)
			if err != nil {
				return nil, err
			}
			ids := make([]transfer.JobID, 0)
			for _, j := range all {
				if j.State == transfer.StatePaused {
					ids = append(ids, j.ID)
				}
			}
			return ids, nil
		},
		func(aID, bID transfer.JobID) error {
			return a.store.SwapJobOrder(ctx, aID, bID)
		},
	)
}

// PauseAllJobs pauses all queued and active transfers in a single batch.
func (a *App) PauseAllJobs() error {
	if !a.beginTransfer() {
		return transfer.ErrInvalidTransition
	}
	defer a.transfers.Done()
	a.controlMu.Lock()
	defer a.controlMu.Unlock()
	if a.manager == nil || a.store == nil {
		return errors.New("transfer manager not initialized")
	}
	ctx := context.Background()
	return a.manager.PauseAll(ctx, func(ids []transfer.JobID) error {
		return a.store.BatchUpdateJobState(ctx, ids, transfer.StatePaused)
	})
}

// ResumeAllJobs resumes all paused transfers in a single batch.
func (a *App) ResumeAllJobs() error {
	if !a.beginTransfer() {
		return transfer.ErrInvalidTransition
	}
	defer a.transfers.Done()
	a.controlMu.Lock()
	defer a.controlMu.Unlock()
	if a.manager == nil || a.store == nil {
		return errors.New("transfer manager not initialized")
	}
	ctx := context.Background()
	all, err := a.store.ListJobs(ctx)
	if err != nil {
		return err
	}
	pausedIDs := make([]transfer.JobID, 0)
	var firstConflict string
	for _, j := range all {
		if j.State == transfer.StatePaused {
			if reason := a.paths.ConflictReason(j.ID); reason != "" {
				if firstConflict == "" {
					firstConflict = reason
				}
				continue
			}
			pausedIDs = append(pausedIDs, j.ID)
		}
	}
	if len(pausedIDs) == 0 && firstConflict != "" {
		return fmt.Errorf("%w: %s", ErrPathReserved, firstConflict)
	}
	return a.manager.ResumeAll(ctx, pausedIDs, func(ids []transfer.JobID) error {
		return a.store.BatchUpdateJobState(ctx, ids, transfer.StateQueued)
	})
}

// CancelJobs cancels multiple jobs in a single SQLite transaction. Requires all transfers to be paused first.
// Stale Completed IDs are skipped and never overwritten.
func (a *App) CancelJobs(ids []string) error {
	if !a.beginTransfer() {
		return transfer.ErrInvalidTransition
	}
	defer a.transfers.Done()
	if a.manager == nil || a.store == nil {
		return errors.New("transfer manager not initialized")
	}
	jobIDs := dedupeJobIDs(ids)
	if len(jobIDs) == 0 {
		return nil
	}
	ctx := context.Background()
	a.controlMu.Lock()
	defer a.controlMu.Unlock()
	if err := a.ensureNoUnresolvedReplaceJournal(ctx, jobIDs...); err != nil {
		return err
	}
	var cancelledIDs []transfer.JobID
	if err := a.manager.CancelBatch(ctx, jobIDs, func(batch []transfer.JobID) error {
		cancelledIDs = append([]transfer.JobID(nil), batch...)
		return a.store.BatchCancelJobs(ctx, batch)
	}); err != nil {
		return err
	}
	var errs []error
	getJob := a.getJobLookup
	if getJob == nil {
		getJob = a.store.GetJob
	}
	for _, id := range cancelledIDs {
		j, err := getJob(ctx, id)
		if err != nil {
			if !errors.Is(err, checkpoint.ErrNotFound) {
				errs = append(errs, fmt.Errorf("job %s: post-cancel lookup: %w", id, err))
			}
			continue
		}
		if err := a.abortIncomplete(ctx, j); err != nil {
			errs = append(errs, fmt.Errorf("job %s: %w", id, err))
		}
	}
	return errors.Join(errs...)
}

// releaseJobOwnership idempotently releases path reservations and replace consent for id.
func (a *App) releaseJobOwnership(id transfer.JobID) {
	if a.paths != nil {
		a.paths.Release(id)
	}
	a.mu.Lock()
	delete(a.replaceJobs, id)
	a.mu.Unlock()
}

// handleJobTerminal runs outside Manager.mu when a job commits Completed or Cancelled
// after its writer has stopped, completely independent of Wails UI event delivery.
func (a *App) handleJobTerminal(j transfer.Job) {
	if j.State == transfer.StateCompleted {
		a.recordCompletedJob(j.ID, j.Direction, j.TotalBytes)
		a.releaseJobOwnership(j.ID)
		return
	}
	if j.State == transfer.StateCancelled {
		// Always revoke replace consent on cancellation.
		a.mu.Lock()
		delete(a.replaceJobs, j.ID)
		a.mu.Unlock()
		// Keep .part reservation if a partial file still exists on disk pending removal,
		// while releasing the destination target so a new transfer can use the filename.
		if j.Direction == transfer.DirectionDownload && j.PartPath != "" {
			if _, err := os.Stat(j.PartPath); err == nil {
				if a.paths != nil {
					a.paths.ReleaseTarget(j.ID)
				}
				return
			}
		}
		if a.paths != nil {
			a.paths.Release(j.ID)
		}
	}
}

func (a *App) buildCleanupIntent(j *transfer.Job) (checkpoint.CleanupIntent, bool, error) {
	if j == nil || j.State == transfer.StateCompleted {
		return checkpoint.CleanupIntent{}, false, nil
	}
	var intent checkpoint.CleanupIntent
	intent.JobID = j.ID
	intent.AccountID = j.AccountID
	intent.PartSize = -1
	intent.CreatedAt = time.Now().UTC()
	needed := false
	if j.Direction == transfer.DirectionDownload && j.PartPath != "" {
		statFn := a.statPart
		if statFn == nil {
			statFn = os.Stat
		}
		info, err := statFn(j.PartPath)
		if err == nil {
			intent.PartPath = j.PartPath
			intent.PartIdentity = j.LocalFileIdentity
			intent.PartSize = info.Size()
			intent.PartModTime = info.ModTime().UTC().UnixNano()
			needed = true
		} else if !errors.Is(err, os.ErrNotExist) {
			return checkpoint.CleanupIntent{}, false, fmt.Errorf("stat part %s: %w", j.PartPath, err)
		}
		// Confirmed os.ErrNotExist: no future file deletion obligation.
	}
	if j.Direction == transfer.DirectionUpload && len(j.EncryptedSessionURI) > 0 {
		intent.EncryptedSessionURI = append([]byte(nil), j.EncryptedSessionURI...)
		needed = true
	}
	return intent, needed, nil
}

func (a *App) processCleanupIntents(ctx context.Context, intents []checkpoint.CleanupIntent) error {
	var errs []error
	for _, in := range intents {
		remaining := in
		var itemErrs []error

		if remaining.PartPath != "" {
			if isReplaceBackupIntent(remaining.JobID) {
				if remaining.PartSize < 0 || remaining.PartIdentity == "" || remaining.PartModTime == 0 {
					itemErrs = append(itemErrs, errors.New("backup file has incomplete identity or metadata evidence; refusing to delete"))
				} else if err := platform.DeleteVerifiedBackup(remaining.PartPath, remaining.PartIdentity, remaining.PartSize, remaining.PartModTime); err != nil && !errors.Is(err, os.ErrNotExist) {
					if errors.Is(err, platform.ErrIdentityMismatch) {
						itemErrs = append(itemErrs, errors.New("backup file identity or metadata changed since approval; preserving backup"))
					} else {
						itemErrs = append(itemErrs, fmt.Errorf("remove backup %s: %w", remaining.PartPath, err))
					}
				} else {
					remaining.PartPath = ""
					remaining.PartIdentity = ""
					remaining.PartSize = -1
					remaining.PartModTime = 0
				}
			} else if remaining.PartSize < 0 || remaining.PartIdentity == "" {
				itemErrs = append(itemErrs, fmt.Errorf("part file %s has unverified identity; refusing to delete", remaining.PartPath))
			} else if err := platform.DeleteOwnedFile(remaining.PartPath, remaining.PartIdentity); err != nil && !errors.Is(err, os.ErrNotExist) {
				itemErrs = append(itemErrs, fmt.Errorf("remove part %s: %w", remaining.PartPath, err))
			} else {
				remaining.PartPath = ""
				remaining.PartIdentity = ""
				remaining.PartSize = -1
				remaining.PartModTime = 0
			}
		}

		if len(remaining.EncryptedSessionURI) > 0 {
			if a.driveCli == nil {
				itemErrs = append(itemErrs, errors.New("remote cleanup client unavailable"))
			} else if remaining.AccountID == "" {
				itemErrs = append(itemErrs, errors.New("remote cleanup skipped: missing account identity"))
			} else if boundCtx, bindErr := a.authSvc.BindAccount(ctx, remaining.AccountID); bindErr != nil {
				itemErrs = append(itemErrs, errors.New("remote cleanup skipped due to account mismatch"))
			} else if rawURI, err := a.protector.Unprotect(remaining.EncryptedSessionURI); err != nil {
				itemErrs = append(itemErrs, errors.New("session cleanup unavailable"))
			} else {
				abortCtx, cancel := context.WithTimeout(boundCtx, 10*time.Second)
				abortErr := a.driveCli.AbortUploadSession(abortCtx, string(rawURI))
				cancel()
				if abortErr != nil {
					itemErrs = append(itemErrs, errors.New("remote cleanup failed"))
				} else {
					remaining.EncryptedSessionURI = nil
				}
			}
		}

		if len(itemErrs) > 0 {
			joined := errors.Join(itemErrs...)
			remaining.LastError = joined.Error()
			if updErr := a.store.UpdateCleanupIntent(ctx, remaining); updErr != nil {
				joined = errors.Join(joined, fmt.Errorf("persist pending cleanup: %w", updErr))
			}
			errs = append(errs, fmt.Errorf("job %s: %w", in.JobID, joined))
			continue
		}
		if err := a.store.DeleteCleanupIntent(ctx, in.JobID); err != nil {
			errs = append(errs, fmt.Errorf("job %s: acknowledge cleanup: %w", in.JobID, err))
			continue
		}
		a.releaseJobOwnership(in.JobID)
	}
	joined := errors.Join(errs...)
	if a.store != nil {
		a.refreshRecoveryStatus(ctx, a.store, joined)
	}
	return joined
}

// RemoveJobs removes multiple jobs in a single SQLite transaction, committing durable
// cleanup intents before any filesystem or remote side effects.
func (a *App) RemoveJobs(ids []string) error {
	if !a.beginTransfer() {
		return transfer.ErrInvalidTransition
	}
	defer a.transfers.Done()
	if a.manager == nil || a.store == nil {
		return errors.New("transfer manager not initialized")
	}
	jobIDs := dedupeJobIDs(ids)
	if len(jobIDs) == 0 {
		return nil
	}
	ctx := context.Background()
	if a.onBeforeRemoveCommit != nil {
		a.onBeforeRemoveCommit()
	}
	a.controlMu.Lock()
	defer a.controlMu.Unlock()
	if err := a.ensureNoUnresolvedReplaceJournal(ctx, jobIDs...); err != nil {
		return err
	}

	var (
		intents     []checkpoint.CleanupIntent
		noIntentIDs []transfer.JobID
	)
	getJob := a.getJobLookup
	if getJob == nil {
		getJob = a.store.GetJob
	}
	if err := a.manager.RemoveBatch(ctx, jobIDs, func(batch []transfer.JobID) error {
		intents = nil
		noIntentIDs = nil
		validIDs := make([]transfer.JobID, 0, len(batch))
		for _, id := range batch {
			j, err := getJob(ctx, id)
			if err != nil {
				if errors.Is(err, checkpoint.ErrNotFound) {
					continue
				}
				return fmt.Errorf("job %s: %w", id, err)
			}
			validIDs = append(validIDs, id)
			in, ok, err := a.buildCleanupIntent(j)
			if err != nil {
				return err
			}
			if ok {
				intents = append(intents, in)
			} else {
				noIntentIDs = append(noIntentIDs, id)
			}
		}
		return a.store.CommitRemovalWithIntents(ctx, validIDs, intents)
	}); err != nil {
		return err
	}
	for _, id := range noIntentIDs {
		a.releaseJobOwnership(id)
	}
	return a.processCleanupIntents(ctx, intents)
}

func dedupeJobIDs(ids []string) []transfer.JobID {
	seen := make(map[string]bool, len(ids))
	out := make([]transfer.JobID, 0, len(ids))
	for _, id := range ids {
		if id == "" || seen[id] {
			continue
		}
		seen[id] = true
		out = append(out, transfer.JobID(id))
	}
	return out
}

func (a *App) removeJob(ctx context.Context, id transfer.JobID) error {
	a.cancelMu.Lock()
	defer a.cancelMu.Unlock()
	if err := a.ensureNoUnresolvedReplaceJournal(ctx, id); err != nil {
		return err
	}
	if err := a.manager.Cancel(ctx, id); err != nil {
		return err
	}
	job, err := a.store.GetJob(ctx, id)
	if err != nil {
		return err
	}
	var intents []checkpoint.CleanupIntent
	in, ok, err := a.buildCleanupIntent(job)
	if err != nil {
		return err
	}
	if ok {
		intents = append(intents, in)
	}
	if err := a.manager.RemoveWithCommit(ctx, id, func() error {
		return a.store.CommitRemovalWithIntents(ctx, []transfer.JobID{id}, intents)
	}); err != nil {
		return err
	}
	if len(intents) == 0 {
		a.releaseJobOwnership(id)
		return nil
	}
	return a.processCleanupIntents(ctx, intents)
}

// workerStore delegates checkpoint data to SQLite and lifecycle decisions to Manager.
type workerStore struct {
	*checkpoint.SQLiteStore
	manager       *transfer.Manager
	execCtx       context.Context
	checkpointErr error
	onProgress    func(int64)
}

// A rejected checkpoint must prevent subsequent completion, including
// engine paths that currently discard a persistence error.
func (s *workerStore) UpdateConfirmedOffset(ctx context.Context, id transfer.JobID, n int64, at time.Time) error {
	if err := s.SQLiteStore.UpdateConfirmedOffset(ctx, id, n, at); err != nil {
		s.checkpointErr = errors.Join(transfer.ErrRecoveryRequired, err)
		return s.checkpointErr
	}
	if s.onProgress != nil {
		s.onProgress(n)
	}
	return nil
}

func (s *workerStore) UpdateJobState(ctx context.Context, id transfer.JobID, to transfer.State, category, message string) error {
	if s.checkpointErr != nil {
		return s.checkpointErr
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	targetCtx := ctx
	if s.execCtx != nil {
		targetCtx = s.execCtx
	}
	return s.manager.Transition(targetCtx, id, to, category, message)
}

func (a *App) runJob(ctx context.Context, job *transfer.Job, onProgress func(int64)) error {
	store := &workerStore{SQLiteStore: a.store, manager: a.manager, execCtx: ctx, onProgress: onProgress}
	boundCtx, err := a.authSvc.BindAccount(ctx, job.AccountID)
	if err != nil {
		if writeErr := store.UpdateJobState(ctx, job.ID, transfer.StateActionRequired, transfer.CategoryAccountMismatch, "sign in to the original account"); writeErr != nil {
			return writeErr
		}
		return err
	}
	a.mu.Lock()
	prefs := a.prefs
	cooldown := a.cooldown
	budget := a.reqBudget
	a.mu.Unlock()
	retryPolicy := transfer.RetryPolicy{
		MaxRetries: prefs.MaxRequestRetries,
		BaseDelay:  time.Duration(prefs.RetryBaseSeconds) * time.Second,
		CapDelay:   time.Duration(prefs.RetryCapSeconds) * time.Second,
	}

	if job.Direction == transfer.DirectionUpload {
		if err := a.paths.RecheckUpload(job.ID, job.LocalPath); err != nil {
			_ = store.UpdateJobState(ctx, job.ID, transfer.StateActionRequired, "path_conflict", err.Error())
			return err
		}
		f, err := os.Open(job.LocalPath)
		if err != nil {
			return err
		}
		defer f.Close()
		info, err := f.Stat()
		if err != nil {
			return err
		}
		up := transfer.NewUploader(store, a.driveCli, a.protector)
		up.SetBandwidthLimiter(a.uploadLimiter)
		up.SetRetryPolicy(retryPolicy)
		up.SetCooldownGate(cooldown)
		up.SetRequestBudget(budget)
		_, err = up.RunUpload(boundCtx, job.ID, fileSource{f: f, size: info.Size(), initial: info, queued: job.LocalFileIdentity})
		return errors.Join(err, store.checkpointErr)
	}
	part := job.PartPath
	if part == "" {
		part = platform.PartFilePath(job.LocalPath, string(job.ID))
	}
	if err := a.paths.RecheckDownload(job.ID, job.LocalPath, part); err != nil {
		_ = store.UpdateJobState(ctx, job.ID, transfer.StateActionRequired, "path_conflict", err.Error())
		return err
	}
	dl := transfer.NewDownloader(store, a.downloadClient)
	dl.SetBandwidthLimiter(a.downloadLimiter)
	dl.SetRetryPolicy(retryPolicy)
	dl.SetCooldownGate(cooldown)
	dl.SetRequestBudget(budget)
	dl.SetPreFinalizeCheck(func(partPath, targetPath string) error {
		return a.paths.RecheckDownload(job.ID, targetPath, partPath)
	})
	dl.SetOnPartOpen(func(partPath string, info os.FileInfo) error {
		return a.paths.BindPartIdentity(job.ID, partPath, info)
	})
	dl.SetFinalizationHooks(
		func(c context.Context) error {
			if err := c.Err(); err != nil {
				return err
			}
			return a.manager.BeginFinalization(ctx, job.ID)
		},
		func() error {
			return a.manager.CompleteFinalization(job.ID)
		},
	)
	dl.SetAbortFinalizationHook(func(to transfer.State, category, message string) error {
		return a.manager.AbortFinalization(job.ID, to, category, message)
	})
	dl.SetOnReplaceRevoked(func() {
		a.mu.Lock()
		delete(a.replaceJobs, job.ID)
		a.mu.Unlock()
	})
	dl.SetOnBackupCleanupFailed(func(rj transfer.ReplaceJournal, disposeErr error) error {
		cctx, ccancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer ccancel()
		return a.recordReplaceBackupCleanup(cctx, a.store, a.paths, rj, disposeErr)
	})
	a.mu.Lock()
	consent, allowReplace := a.replaceJobs[job.ID]
	stepHook := a.onDownloadFinalizeStep
	a.mu.Unlock()
	if allowReplace {
		dl.SetApprovedReplace(&consent.Identity)
	}
	if stepHook != nil {
		dl.SetOnFinalizeStep(func(step string) {
			stepHook(job.ID, step)
		})
	}
	return dl.RunDownload(boundCtx, job.ID, allowReplace)
}

func (s fileSource) Validate() error {
	current, err := os.Stat(s.f.Name())
	if err != nil {
		return err
	}
	if !os.SameFile(s.initial, current) || current.Size() != s.size || !current.ModTime().Equal(s.initial.ModTime()) ||
		(s.queued != "" && current.ModTime().UTC().Format(time.RFC3339Nano) != s.queued) {
		return errors.New("source path or modification time changed")
	}
	return nil
}

type fileSource struct {
	initial os.FileInfo
	queued  string
	f       *os.File
	size    int64
}

func (s fileSource) ReadAt(p []byte, off int64) (int, error) { return s.f.ReadAt(p, off) }
func (s fileSource) Size() int64                             { return s.size }
