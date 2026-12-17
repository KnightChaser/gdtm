package transfer

import (
	"context"
	"errors"
	"io"

	"github.com/KnightChaser/gdtm/internal/drive"
)

type stateWriter interface {
	UpdateJobState(context.Context, JobID, State, string, string) error
}

// One refresh budget per worker run, shared by data, probes and metadata.
type requestRetry struct {
	store     stateWriter
	id        JobID
	client    any
	refreshed bool
}

func (r *requestRetry) wait(ctx context.Context, phase State, attempt int, err error) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if errors.Is(err, drive.ErrUnauthorized) {
		source, ok := r.client.(interface{ RefreshAccessToken(context.Context) error })
		if r.refreshed || !ok {
			return err
		}
		r.refreshed = true
		return source.RefreshAccessToken(ctx)
	}
	if !errors.Is(err, drive.ErrTransient) && !errors.Is(err, drive.ErrRateLimit) && !errors.Is(err, drive.ErrShortRead) && !errors.Is(err, io.ErrUnexpectedEOF) {
		return err
	}
	policy := DefaultRetryPolicy()
	// Three retries per request. A longer server delay requires manual resume.
	if attempt >= 3 {
		return err
	}
	delay := policy.backoffDelay(attempt, err, policy.RandFloat64)
	var status *drive.RequestError
	if errors.As(err, &status) {
		if status.RetryAfter > policy.MaxDelay {
			return err
		}
		delay = max(delay, status.RetryAfter)
	}
	if e := r.store.UpdateJobState(ctx, r.id, StateRetryWaiting, "", ""); e != nil {
		return e
	}
	if e := policy.Sleep(ctx, delay); e != nil {
		return e
	}
	return r.store.UpdateJobState(ctx, r.id, phase, "", "")
}

// Only reads and session probes can be replayed directly.
func retryRead[T any](ctx context.Context, r *requestRetry, phase State, read func() (T, error)) (T, error) {
	for attempt := 0; ; attempt++ {
		value, err := read()
		if err == nil {
			return value, nil
		}
		if err = r.wait(ctx, phase, attempt, err); err != nil {
			return value, err
		}
	}
}

func (r *requestRetry) fail(ctx context.Context, err error) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	state, category, message := StateActionRequired, "", ""
	switch {
	case isDiskFull(err):
		state, category, message = StateFailedRecoverable, "disk_full", "Free disk space before resuming."
	case errors.Is(err, drive.ErrPermission):
		category, message = "permission", "Drive permission denied"
	case errors.Is(err, drive.ErrQuota):
		category, message = "quota", "Drive quota exhausted"
	case errors.Is(err, drive.ErrUnauthorized):
		category, message = "auth_required", "Drive authentication required"
	case errors.Is(err, drive.ErrSessionExpired):
		category, message = "session_expired", "Upload session expired. Approval required to restart."
	case errors.Is(err, drive.ErrRateLimit):
		state, category, message = StateFailedRecoverable, "rate_limit", "Drive rate limit exceeded"
	default:
		state, category, message = StateFailedRecoverable, "drive_error", "Drive transfer failed"
	}
	return errors.Join(err, r.store.UpdateJobState(ctx, r.id, state, category, message))
}
