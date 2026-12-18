package transfer

import (
	"context"
	"errors"
	"io"
	"math"
	"math/rand"
	"syscall"
	"time"

	"github.com/KnightChaser/gdtm/internal/drive"
)

const (
	baseRetryDelay    = time.Second
	maxRetryDelay     = 60 * time.Second
	maxRequestRetries = 3
)

type stateWriter interface {
	UpdateJobState(context.Context, JobID, State, string, string) error
}

func isDiskFull(err error) bool {
	return errors.Is(err, syscall.ENOSPC) || nativeDiskFull(err)
}

// One refresh budget per worker run, shared by data, probes and metadata.
type requestRetry struct {
	store     stateWriter
	id        JobID
	client    any
	refreshed bool
	sleep     func(context.Context, time.Duration) error
	randFloat func() float64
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
	// Three retries per request. A longer server delay requires manual resume.
	if attempt >= maxRequestRetries {
		return err
	}
	randFn := r.randFloat
	if randFn == nil {
		randFn = rand.Float64
	}
	sleepFn := r.sleep
	if sleepFn == nil {
		sleepFn = contextSleep
	}

	delay := backoffDelay(attempt, randFn)
	var status *drive.RequestError
	if errors.As(err, &status) {
		if status.RetryAfter > maxRetryDelay {
			return err
		}
		delay = max(delay, status.RetryAfter)
	}
	if e := r.store.UpdateJobState(ctx, r.id, StateRetryWaiting, "", ""); e != nil {
		return e
	}
	if e := sleepFn(ctx, delay); e != nil {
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
		state, category, message = StateFailedRecoverable, CategoryDiskFull, "Free disk space before resuming."
	case errors.Is(err, drive.ErrPermission):
		category, message = CategoryPermission, "Drive permission denied"
	case errors.Is(err, drive.ErrQuota):
		category, message = CategoryQuota, "Drive quota exhausted"
	case errors.Is(err, drive.ErrUnauthorized):
		category, message = CategoryAuthRequired, "Drive authentication required"
	case errors.Is(err, drive.ErrSessionExpired):
		category, message = CategorySessionExpired, "Upload session expired. Approval required to restart."
	case errors.Is(err, drive.ErrRateLimit):
		state, category, message = StateFailedRecoverable, CategoryRateLimit, "Drive rate limit exceeded"
	default:
		state, category, message = StateFailedRecoverable, CategoryDriveError, "Drive transfer failed"
	}
	return errors.Join(err, r.store.UpdateJobState(ctx, r.id, state, category, message))
}

func backoffDelay(attempt int, randFn func() float64) time.Duration {
	exp := math.Pow(2, float64(attempt))
	ceiling := time.Duration(float64(baseRetryDelay) * exp)
	if ceiling > maxRetryDelay || ceiling <= 0 {
		ceiling = maxRetryDelay
	}
	jitter := randFn()
	if jitter < 0 {
		jitter = 0
	}
	if jitter > 1 {
		jitter = 1
	}
	return time.Duration(float64(ceiling) * jitter)
}

func contextSleep(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return nil
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}
