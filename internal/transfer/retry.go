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

// RetryPolicy configures per-request automatic transient retry bounds.
type RetryPolicy struct {
	MaxRetries int
	BaseDelay  time.Duration
	CapDelay   time.Duration
}

// DefaultRetryPolicy returns the default 3-retry, 1s base, 60s cap policy.
func DefaultRetryPolicy() RetryPolicy {
	return RetryPolicy{
		MaxRetries: maxRequestRetries,
		BaseDelay:  baseRetryDelay,
		CapDelay:   maxRetryDelay,
	}
}

// One refresh budget per worker run, shared by data, probes and metadata.
type requestRetry struct {
	store     stateWriter
	id        JobID
	client    any
	refreshed bool
	policy    RetryPolicy
	policySet bool
	cooldown  *CooldownGate
	budget    *RequestBudget
	sleep     func(context.Context, time.Duration) error
	randFloat func() float64
}

func (r *requestRetry) effectivePolicy() RetryPolicy {
	if !r.policySet && r.policy.BaseDelay == 0 && r.policy.CapDelay == 0 {
		return DefaultRetryPolicy()
	}
	p := r.policy
	if p.BaseDelay <= 0 {
		p.BaseDelay = baseRetryDelay
	}
	if p.CapDelay < p.BaseDelay {
		p.CapDelay = max(p.BaseDelay, maxRetryDelay)
	}
	if p.MaxRetries < 0 {
		p.MaxRetries = 0
	}
	return p
}

func (r *requestRetry) beforeRequest(ctx context.Context, cost int) error {
	// If the underlying Drive client enforces centralized request admission at the HTTP boundary,
	// avoid a second budget debit in the runner.
	if selfBudgeted, ok := r.client.(interface{ HandlesRequestBudget() bool }); ok && selfBudgeted.HandlesRequestBudget() {
		return nil
	}
	p := r.effectivePolicy()
	if r.budget != nil && cost > 0 {
		return r.budget.AcquireWithCooldown(ctx, cost, r.cooldown, p.BaseDelay)
	}
	if r.cooldown != nil {
		return r.cooldown.Wait(ctx, p.BaseDelay)
	}
	return nil
}

func (r *requestRetry) wait(ctx context.Context, phase State, attempt int, err error) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if errors.Is(err, drive.ErrUnauthorized) {
		if r.refreshed {
			return err
		}
		if genSrc, ok := r.client.(interface{ RefreshUnauthorized(context.Context, error) error }); ok {
			r.refreshed = true
			return genSrc.RefreshUnauthorized(ctx, err)
		}
		source, ok := r.client.(interface{ RefreshAccessToken(context.Context) error })
		if !ok {
			return err
		}
		r.refreshed = true
		return source.RefreshAccessToken(ctx)
	}
	if !errors.Is(err, drive.ErrTransient) && !errors.Is(err, drive.ErrRateLimit) && !errors.Is(err, drive.ErrShortRead) && !errors.Is(err, io.ErrUnexpectedEOF) {
		return err
	}
	p := r.effectivePolicy()
	var status *drive.RequestError
	hasStatus := errors.As(err, &status)
	if errors.Is(err, drive.ErrRateLimit) && r.cooldown != nil {
		if selfRL, ok := r.client.(interface{ HandlesRateLimit() bool }); !ok || !selfRL.HandlesRateLimit() {
			cd := p.BaseDelay
			if hasStatus && status.RetryAfter > cd {
				cd = status.RetryAfter
			}
			r.cooldown.RecordRateLimit(cd)
		}
	}
	if hasStatus && status.RetryAfter > p.CapDelay {
		return err
	}
	if attempt >= p.MaxRetries {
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

	delay := backoffDelay(attempt, p.BaseDelay, p.CapDelay, randFn)
	if hasStatus {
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
	return retryReadCost(ctx, r, phase, 0, read)
}

func retryReadCost[T any](ctx context.Context, r *requestRetry, phase State, cost int, read func() (T, error)) (T, error) {
	transientRetries := 0
	for {
		if err := r.beforeRequest(ctx, cost); err != nil {
			var zero T
			return zero, err
		}
		value, err := read()
		if err == nil {
			return value, nil
		}
		if waitErr := r.wait(ctx, phase, transientRetries, err); waitErr != nil {
			return value, waitErr
		}
		if !errors.Is(err, drive.ErrUnauthorized) {
			transientRetries++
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

func backoffDelay(attempt int, baseDelay, capDelay time.Duration, randFn func() float64) time.Duration {
	if baseDelay <= 0 {
		baseDelay = baseRetryDelay
	}
	if capDelay < baseDelay {
		capDelay = max(baseDelay, maxRetryDelay)
	}
	exp := math.Pow(2, float64(attempt))
	ceiling := time.Duration(float64(baseDelay) * exp)
	if ceiling > capDelay || ceiling <= 0 {
		ceiling = capDelay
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
