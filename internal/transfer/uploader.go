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
	GetJob(ctx context.Context, id JobID) (*Job, error)
	UpdateJobState(ctx context.Context, id JobID, to State, errCategory, sanitizedErr string) error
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
	maxNoProgress int
	now           func() time.Time
}

// NewUploader creates an Uploader wired to store, drive client, and secret protector.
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
	if err := u.store.UpdateJobState(ctx, id, StatePreparing, "", ""); err != nil {
		return nil, err
	}

	total := src.Size()
	if total != job.TotalBytes {
		_ = u.store.UpdateJobState(ctx, id, StateActionRequired, "source_changed", "source file size changed")
		return nil, errors.New("source file size changed")
	}

	// Step 1: Ensure pre-generated Drive file ID is durably saved before create.
	fileID := job.RemoteFileID
	if fileID == "" {
		fileID, err = u.drive.GenerateID(ctx)
		if err != nil {
			_ = u.store.UpdateJobState(ctx, id, StateFailedRecoverable, "drive_error", "failed to generate Drive file ID")
			return nil, err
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

	// Step 2: Zero-byte upload path (no transfer chunks).
	if total == 0 {
		entry, err := u.drive.CreateZeroByteFile(ctx, initReq)
		if err != nil {
			_ = u.store.UpdateJobState(ctx, id, StateFailedRecoverable, "drive_error", "zero-byte create failed")
			return nil, err
		}
		if err := u.store.UpdateJobState(ctx, id, StateVerifying, "", ""); err != nil {
			return nil, err
		}
		if entry.Size != 0 {
			_ = u.store.UpdateJobState(ctx, id, StateActionRequired, "verification_failed", "remote zero-byte size mismatch")
			return nil, errors.New("remote zero-byte size mismatch")
		}
		if err := u.store.UpdateJobState(ctx, id, StateCompleted, "", ""); err != nil {
			return nil, err
		}
		return entry, nil
	}

	// Step 3: Resume existing session via probe, or initiate a new resumable session.
	var sessionURI string
	offset := job.ConfirmedOffset
	if len(job.EncryptedSessionURI) > 0 {
		rawURI, err := u.protector.Unprotect(job.EncryptedSessionURI)
		if err != nil {
			_ = u.store.UpdateJobState(ctx, id, StateActionRequired, "secret_error", "failed to decrypt upload session")
			return nil, err
		}
		sessionURI = string(rawURI)

		probeRes, err := u.drive.ProbeUploadSession(ctx, sessionURI, total)
		if err != nil {
			if errors.Is(err, drive.ErrSessionExpired) {
				// Query pre-generated ID to see if final commit actually succeeded.
				if entry, metaErr := u.drive.GetFileMetadata(ctx, fileID); metaErr == nil && entry.Size == total {
					_ = u.store.UpdateConfirmedOffset(ctx, id, total, u.now().UTC())
					_ = u.store.UpdateJobState(ctx, id, StateVerifying, "", "")
					_ = u.store.UpdateJobState(ctx, id, StateCompleted, "", "")
					return entry, nil
				}
				_ = u.store.UpdateJobState(ctx, id, StateActionRequired, "session_expired", "upload session expired; user approval required to restart")
				return nil, drive.ErrSessionExpired
			}
			_ = u.store.UpdateJobState(ctx, id, StateFailedRecoverable, "network_error", "session probe failed")
			return nil, err
		}
		if probeRes.Completed {
			_ = u.store.UpdateConfirmedOffset(ctx, id, total, u.now().UTC())
			_ = u.store.UpdateJobState(ctx, id, StateVerifying, "", "")
			_ = u.store.UpdateJobState(ctx, id, StateCompleted, "", "")
			return probeRes.Entry, nil
		}
		offset = probeRes.ConfirmedBytes
		if err := u.store.UpdateConfirmedOffset(ctx, id, offset, u.now().UTC()); err != nil {
			return nil, err
		}
	} else {
		sessionURI, err = u.drive.InitiateResumableUpload(ctx, initReq)
		if err != nil {
			if errors.Is(err, drive.ErrAlreadyExists) {
				if entry, metaErr := u.drive.GetFileMetadata(ctx, fileID); metaErr == nil && entry.Size == total {
					_ = u.store.UpdateConfirmedOffset(ctx, id, total, u.now().UTC())
					_ = u.store.UpdateJobState(ctx, id, StateVerifying, "", "")
					_ = u.store.UpdateJobState(ctx, id, StateCompleted, "", "")
					return entry, nil
				}
			}
			_ = u.store.UpdateJobState(ctx, id, StateFailedRecoverable, "drive_error", "failed to initiate resumable upload")
			return nil, err
		}
		ct, err := u.protector.Protect([]byte(sessionURI))
		if err != nil {
			_ = u.store.UpdateJobState(ctx, id, StateActionRequired, "secret_error", "failed to encrypt upload session")
			return nil, err
		}
		if err := u.store.SaveEncryptedSessionURI(ctx, id, ct, u.now().UTC()); err != nil {
			return nil, err
		}
	}

	if err := u.store.UpdateJobState(ctx, id, StateTransferring, "", ""); err != nil {
		return nil, err
	}

	// Step 4: Sequential bounded chunk PUTs.
	noProgress := 0
	for offset < total {
		if err := ctx.Err(); err != nil {
			return nil, err
		}

		chunkLen := job.ChunkSize
		if offset+chunkLen > total {
			chunkLen = total - offset
		}
		var reader io.Reader = io.NewSectionReader(src, offset, chunkLen)
		activity := beginAttempt(ctx, offset, chunkLen)
		if activity != nil {
			reader = bodyReader{Reader: reader, attempt: activity}
		}

		res, err := u.drive.UploadChunk(ctx, sessionURI, reader, offset, chunkLen, total)
		if activity != nil {
			activity.finished.Store(true)
		}
		if err != nil {
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			// On lost final response, reconcile pre-generated ID before failing.
			if offset+chunkLen == total {
				if entry, metaErr := u.drive.GetFileMetadata(ctx, fileID); metaErr == nil && entry.Size == total {
					_ = u.store.UpdateConfirmedOffset(ctx, id, total, u.now().UTC())
					_ = u.store.UpdateJobState(ctx, id, StateVerifying, "", "")
					_ = u.store.UpdateJobState(ctx, id, StateCompleted, "", "")
					return entry, nil
				}
			}
			if errors.Is(err, drive.ErrSessionExpired) {
				_ = u.store.UpdateJobState(ctx, id, StateActionRequired, "session_expired", "upload session expired during transfer")
				return nil, err
			}
			_ = u.store.UpdateJobState(ctx, id, StateFailedRecoverable, "upload_error", "chunk upload failed")
			return nil, err
		}

		if res.Completed {
			_ = u.store.UpdateConfirmedOffset(ctx, id, total, u.now().UTC())
			_ = u.store.UpdateJobState(ctx, id, StateVerifying, "", "")
			_ = u.store.UpdateJobState(ctx, id, StateCompleted, "", "")
			return res.Entry, nil
		}

		if res.ConfirmedBytes <= offset {
			noProgress++
			if noProgress >= u.maxNoProgress {
				_ = u.store.UpdateJobState(ctx, id, StateFailedRecoverable, "no_progress", "server acknowledged no forward progress")
				return nil, errors.New("upload stalled: no forward progress")
			}
			continue
		}
		noProgress = 0
		offset = res.ConfirmedBytes
		if err := u.store.UpdateConfirmedOffset(ctx, id, offset, u.now().UTC()); err != nil {
			return nil, err
		}
	}

	return nil, errors.New("upload loop exited without completion")
}
