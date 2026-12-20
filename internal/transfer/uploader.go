package transfer

import (
	"context"
	"errors"
	"fmt"
	"io"
	"time"

	"github.com/KnightChaser/gdtm/internal/drive"
	"github.com/KnightChaser/gdtm/internal/platform"
)

const (
	defaultMaxNoProgress = 3
)

// UploadStore defines the persistence operations required by Uploader.
type UploadStore interface {
	evidenceStore
	GetJob(ctx context.Context, id JobID) (*Job, error)
	SaveRemoteFileID(ctx context.Context, id JobID, remoteFileID string) error
	SaveEncryptedSessionURI(ctx context.Context, id JobID, ciphertext []byte, activityAt time.Time) error
	UpdateConfirmedOffset(ctx context.Context, id JobID, offset int64, checkpointAt time.Time) error
}

// UploadDriveClient defines the Drive operations required by Uploader.
type UploadDriveClient interface {
	GenerateID(ctx context.Context) (string, error)
	GetFileMetadata(ctx context.Context, fileID string) (*drive.RemoteEntry, error)
	CreateZeroByteFile(ctx context.Context, req drive.InitUploadRequest) (*drive.RemoteEntry, error)
	InitiateResumableUpload(ctx context.Context, req drive.InitUploadRequest) (string, error)
	UploadChunk(ctx context.Context, sessionURI string, r io.Reader, offset, length, total int64) (drive.ChunkResult, error)
	ProbeUploadSession(ctx context.Context, sessionURI string, total int64) (drive.ChunkResult, error)
}

// UploadSource provides bounded, random-access reads over the local file without copying.
type UploadSource interface {
	io.ReaderAt
	Size() int64
}

// Uploader executes the §5.2 resumable upload protocol for a single job.
type Uploader struct {
	store         UploadStore
	drive         UploadDriveClient
	protector     platform.SecretProtector
	limiter       *BandwidthLimiter
	retryPolicy   RetryPolicy
	retrySet      bool
	cooldown      *CooldownGate
	budget        *RequestBudget
	maxNoProgress int
	now           func() time.Time
}

// SetBandwidthLimiter attaches a dynamic rate limiter to network chunk uploads.
func (u *Uploader) SetBandwidthLimiter(l *BandwidthLimiter) {
	u.limiter = l
}

// SetRetryPolicy configures per-execution transient retry bounds.
func (u *Uploader) SetRetryPolicy(p RetryPolicy) {
	u.retryPolicy = p
	u.retrySet = true
}

// SetCooldownGate attaches a shared rate-limit cooldown gate.
func (u *Uploader) SetCooldownGate(g *CooldownGate) {
	u.cooldown = g
}

// SetRequestBudget attaches a shared rolling-window request budget.
func (u *Uploader) SetRequestBudget(b *RequestBudget) {
	u.budget = b
}
func NewUploader(store UploadStore, driveClient UploadDriveClient, protector platform.SecretProtector) *Uploader {
	return &Uploader{
		store:         store,
		drive:         driveClient,
		protector:     protector,
		maxNoProgress: defaultMaxNoProgress,
		now:           time.Now,
	}
}

// RunUpload executes or resumes an upload job from Queued or Paused state.
func (u *Uploader) RunUpload(ctx context.Context, id JobID, src UploadSource) (*drive.RemoteEntry, error) {
	job, err := u.store.GetJob(ctx, id)
	if err != nil {
		return nil, err
	}
	if job.Direction != DirectionUpload {
		return nil, fmt.Errorf("job %s is not an upload job", id)
	}
	if job.State != StatePreparing {
		if err := u.store.UpdateJobState(ctx, id, StatePreparing, "", ""); err != nil {
			return nil, err
		}
	}

	total := src.Size()
	if err := u.bindSource(ctx, job, src); err != nil {
		return nil, err
	}

	// Step 1: Ensure pre-generated Drive file ID is durably saved before create.
	retry := &requestRetry{
		store:     u.store,
		client:    u.drive,
		id:        id,
		policy:    u.retryPolicy,
		policySet: u.retrySet,
		cooldown:  u.cooldown,
		budget:    u.budget,
	}
	fileID := job.RemoteFileID
	if fileID == "" {
		fileID, err = retryReadCost(ctx, retry, StatePreparing, CostMetadata, func() (string, error) { return u.drive.GenerateID(ctx) })
		if err != nil {
			return nil, retry.fail(ctx, err)
		}
		if err := u.store.SaveRemoteFileID(ctx, id, fileID); err != nil {
			return nil, err
		}
	}

	initReq := drive.InitUploadRequest{
		FileID:     fileID,
		Name:       job.OriginalName,
		ParentID:   job.RemoteParentID,
		MimeType:   job.MimeType,
		TotalBytes: total,
		AppProperties: map[string]string{
			"gdtmJobId": string(job.ID),
		},
	}

	run := uploadRun{Uploader: u, retry: retry, req: initReq, job: job, src: src}
	if job.ErrorCategory == acceptUnverified {
		entry, err := run.lookup(ctx, StatePreparing)
		if err != nil {
			return nil, retry.fail(ctx, err)
		}
		return run.complete(ctx, entry)
	}
	approved := job.ErrorCategory == restartApproved
	if len(job.EncryptedSessionURI) > 0 && !approved {
		uri, err := u.protector.Unprotect(job.EncryptedSessionURI)
		if err != nil {
			return nil, errors.Join(err, u.store.UpdateJobState(ctx, id, StateActionRequired, CategorySecretError, "Failed to decrypt upload session"))
		}
		run.uri = string(uri)
		result, err := run.probe(ctx, StatePreparing)
		if err != nil || result.Completed || result.ConfirmedBytes == total {
			return run.resolve(ctx, StatePreparing, result, err)
		}
		job.ConfirmedOffset = result.ConfirmedBytes
	} else {
		if !approved && job.ConfirmedOffset > 0 {
			return run.resolve(ctx, StatePreparing, drive.ChunkResult{}, drive.ErrSessionExpired)
		}
		entry, err := run.create(ctx, job.RemoteFileID != "")
		if err != nil {
			return nil, retry.fail(ctx, err)
		}
		if entry != nil || total == 0 {
			return run.complete(ctx, entry)
		}
		ct, err := u.protector.Protect([]byte(run.uri))
		if err != nil {
			return nil, errors.Join(err, u.store.UpdateJobState(ctx, id, StateActionRequired, CategorySecretError, "Failed to encrypt upload session"))
		}
		if err = u.store.SaveEncryptedSessionURI(ctx, id, ct, u.now().UTC()); err != nil {
			return nil, err
		}
		job.ConfirmedOffset = 0
	}
	if len(job.EncryptedSessionURI) > 0 || approved {
		if err = u.store.UpdateConfirmedOffset(ctx, id, job.ConfirmedOffset, u.now().UTC()); err != nil {
			return nil, err
		}
	}
	if err = u.store.UpdateJobState(ctx, id, StateTransferring, "", ""); err != nil {
		return nil, err
	}
	return run.send(ctx, job, src)
}
