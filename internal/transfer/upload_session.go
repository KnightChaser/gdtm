package transfer

import (
	"context"
	"errors"
	"io"

	"github.com/KnightChaser/gdtm/internal/drive"
)

// Consumed when the queued job enters Preparing.
type uploadRun struct {
	job *Job
	src UploadSource
	*Uploader
	retry *requestRetry
	req   drive.InitUploadRequest
	uri   string
}

// An earlier POST can commit without returning a usable response.
// Only an explicit 404 for this same ID permits another create attempt.
func (r *uploadRun) create(ctx context.Context, checkID bool) (*drive.RemoteEntry, error) {
	transientRetries := 0
	for {
		if checkID {
			entry, err := r.lookup(ctx, StatePreparing)
			if !errors.Is(err, drive.ErrNotFound) {
				return entry, err
			}
		}
		if err := r.retry.beforeRequest(ctx, CostCreate); err != nil {
			return nil, err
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
		if waitErr := r.retry.wait(ctx, StatePreparing, transientRetries, err); waitErr != nil {
			return nil, waitErr
		}
		if !errors.Is(err, drive.ErrUnauthorized) {
			transientRetries++
		}
		checkID = true
	}
}

func (r *uploadRun) probe(ctx context.Context, phase State) (drive.ChunkResult, error) {
	return retryReadCost(ctx, r.retry, phase, CostPutOrProbe, func() (drive.ChunkResult, error) {
		return r.drive.ProbeUploadSession(ctx, r.uri, r.req.TotalBytes)
	})
}

func (r *uploadRun) lookup(ctx context.Context, phase State) (*drive.RemoteEntry, error) {
	return retryReadCost(ctx, r.retry, phase, CostMetadata, func() (*drive.RemoteEntry, error) {
		return r.drive.GetFileMetadata(ctx, r.req.FileID)
	})
}

// A full 308 prefix alone does not prove that Drive created the object.
func (r *uploadRun) resolve(ctx context.Context, phase State, result drive.ChunkResult, cause error) (*drive.RemoteEntry, error) {
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	if result.Completed {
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
	if r.limiter != nil {
		reader = newThrottledReader(ctx, reader, r.limiter)
	}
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
	putRetries := 0
	for offset < total {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if err := r.retry.beforeRequest(ctx, CostPutOrProbe); err != nil {
			return nil, err
		}
		length := min(job.ChunkSize, total-offset)
		result, err := r.put(ctx, src, offset, length)
		if err != nil {
			// Never repeat a PUT until the same session confirms its prefix.
			// Preserve original err so a successful 401 refresh does not consume a transient retry.
			if waitErr := r.retry.wait(ctx, StateTransferring, putRetries, err); waitErr != nil {
				if offset+length == total || errors.Is(waitErr, drive.ErrSessionExpired) {
					return r.resolve(ctx, StateTransferring, result, waitErr)
				}
				return nil, r.retry.fail(ctx, waitErr)
			}
			if !errors.Is(err, drive.ErrUnauthorized) {
				putRetries++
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
			putRetries = 0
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
			return nil, errors.Join(errors.New("upload stalled"), r.store.UpdateJobState(ctx, job.ID, StateFailedRecoverable, CategoryNoProgress, "Server acknowledged no forward progress"))
		}
	}
	return nil, r.retry.fail(ctx, drive.ErrInvalidRange)
}
