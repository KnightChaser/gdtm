package transfer

import (
	"context"
	"errors"
	"io"

	"github.com/KnightChaser/gdtm/internal/drive"
)

// Consumed when the queued job enters Preparing.
const restartApproved = "restart_approved"

type uploadRun struct {
	*Uploader
	retry *requestRetry
	req   drive.InitUploadRequest
	uri   string
}

// An earlier POST can commit without returning a usable response.
// Only an explicit 404 for this same ID permits another create attempt.
func (r *uploadRun) create(ctx context.Context, checkID bool) (*drive.RemoteEntry, error) {
	for attempt := 0; ; attempt++ {
		if checkID {
			entry, err := r.lookup(ctx, StatePreparing)
			if !errors.Is(err, drive.ErrNotFound) {
				return entry, err
			}
		}
		var entry *drive.RemoteEntry
		var err error
		if r.req.TotalBytes == 0 {
			entry, err = r.drive.CreateZeroByteFile(ctx, r.req)
		} else {
			r.uri, err = r.drive.InitiateResumableUpload(ctx, r.req)
		}
		if err == nil {
			return entry, nil
		}
		if errors.Is(err, drive.ErrAlreadyExists) {
			return r.lookup(ctx, StatePreparing)
		}
		if err = r.retry.wait(ctx, StatePreparing, attempt, err); err != nil {
			return nil, err
		}
		checkID = true
	}
}

func (r *uploadRun) probe(ctx context.Context, phase State) (drive.ChunkResult, error) {
	return retryRead(ctx, r.retry, phase, func() (drive.ChunkResult, error) {
		return r.drive.ProbeUploadSession(ctx, r.uri, r.req.TotalBytes)
	})
}

func (r *uploadRun) lookup(ctx context.Context, phase State) (*drive.RemoteEntry, error) {
	return retryRead(ctx, r.retry, phase, func() (*drive.RemoteEntry, error) {
		return r.drive.GetFileMetadata(ctx, r.req.FileID)
	})
}

func (r *uploadRun) complete(ctx context.Context, entry *drive.RemoteEntry) (*drive.RemoteEntry, error) {
	id := r.retry.id
	if entry == nil || entry.ID != r.req.FileID || entry.Size != r.req.TotalBytes || entry.Trashed {
		return nil, errors.Join(errors.New("remote file mismatch"), r.store.UpdateJobState(ctx, id, StateActionRequired, "verification_failed", "Remote file mismatch"))
	}
	if err := r.store.UpdateConfirmedOffset(ctx, id, r.req.TotalBytes, r.now().UTC()); err != nil {
		return nil, err
	}
	if err := r.store.UpdateJobState(ctx, id, StateVerifying, "", ""); err != nil {
		return nil, err
	}
	if err := r.store.UpdateJobState(ctx, id, StateCompleted, "", ""); err != nil {
		return nil, err
	}
	return entry, nil
}

// A full 308 prefix alone does not prove that Drive created the object.
func (r *uploadRun) resolve(ctx context.Context, phase State, result drive.ChunkResult, cause error) (*drive.RemoteEntry, error) {
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	if result.Completed && result.Entry != nil && result.Entry.ID != "" && result.Entry.Size == r.req.TotalBytes {
		return r.complete(ctx, result.Entry)
	}
	if errors.Is(cause, drive.ErrPermission) || errors.Is(cause, drive.ErrQuota) || errors.Is(cause, drive.ErrUnauthorized) || errors.Is(cause, drive.ErrInvalidRange) {
		return nil, r.retry.fail(ctx, cause)
	}
	entry, err := r.lookup(ctx, phase)
	if err == nil {
		return r.complete(ctx, entry)
	}
	return nil, r.retry.fail(ctx, errors.Join(cause, err))
}

func (r *uploadRun) put(ctx context.Context, src UploadSource, offset, length int64) (drive.ChunkResult, error) {
	var reader io.Reader = io.NewSectionReader(src, offset, length)
	if activity := beginAttempt(ctx, offset, length); activity != nil {
		defer activity.finished.Store(true)
		reader = bodyReader{Reader: reader, attempt: activity}
	}
	return r.drive.UploadChunk(ctx, r.uri, reader, offset, length, r.req.TotalBytes)
}

func (r *uploadRun) send(ctx context.Context, job *Job, src UploadSource) (*drive.RemoteEntry, error) {
	offset, total := job.ConfirmedOffset, job.TotalBytes
	highWater := offset
	stalled := 0
	for offset < total {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		length := min(job.ChunkSize, total-offset)
		result, err := r.put(ctx, src, offset, length)
		if err != nil {
			// Never repeat a PUT until the same session confirms its prefix.
			if err = r.retry.wait(ctx, StateTransferring, stalled, err); err != nil {
				if offset+length == total || errors.Is(err, drive.ErrSessionExpired) {
					return r.resolve(ctx, StateTransferring, result, err)
				}
				return nil, r.retry.fail(ctx, err)
			}
			result, err = r.probe(ctx, StateTransferring)
		} else if !result.Completed && result.ConfirmedBytes < offset {
			result, err = r.probe(ctx, StateTransferring)
		}
		if err != nil {
			if errors.Is(err, drive.ErrSessionExpired) || offset+length == total {
				return r.resolve(ctx, StateTransferring, result, err)
			}
			return nil, r.retry.fail(ctx, err)
		}
		next := result.ConfirmedBytes
		if next < 0 || next > offset+length || result.Completed && offset+length != total {
			return nil, r.retry.fail(ctx, drive.ErrInvalidRange)
		}
		if result.Completed || next == total {
			return r.resolve(ctx, StateTransferring, result, nil)
		}
		// Count rollbacks and repeated offsets until a new high water mark.
		if next > highWater {
			highWater = next
			stalled = 0
		} else if next <= offset {
			stalled++
		}
		if next != offset {
			if err := r.store.UpdateConfirmedOffset(ctx, job.ID, next, r.now().UTC()); err != nil {
				return nil, err
			}
			offset = next
		}
		if stalled >= r.maxNoProgress {
			return nil, errors.Join(errors.New("upload stalled"), r.store.UpdateJobState(ctx, job.ID, StateFailedRecoverable, "no_progress", "Server acknowledged no forward progress"))
		}
	}
	return nil, r.retry.fail(ctx, drive.ErrInvalidRange)
}
