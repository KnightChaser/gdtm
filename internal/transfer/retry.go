package transfer

import (
	"context"
	"errors"
	"math"
	"math/rand"
	"net/http"
	"os"
	"syscall"
	"time"
)

// ErrorClass categorizes failures for retry and state-machine routing (§5.4).
type ErrorClass int

const (
	ClassTransient ErrorClass = iota
	ClassAuthReconnect
	ClassPermanent
	ClassDiskOrPermission
)

// RetryableError attaches an HTTP status code or Retry-After hint to an error.
type RetryableError struct {
	Err        error
	StatusCode int
	RetryAfter time.Duration
}

func (e *RetryableError) Error() string { return e.Err.Error() }
func (e *RetryableError) Unwrap() error { return e.Err }

func isDiskFull(err error) bool {
	return errors.Is(err, syscall.ENOSPC) || nativeDiskFull(err)
}

// ClassifyError maps an error/status code to its retry classification.
func ClassifyError(err error) ErrorClass {
	if err == nil {
		return ClassTransient
	}
	if errors.Is(err, os.ErrPermission) || isDiskFull(err) {
		return ClassDiskOrPermission
	}
	var re *RetryableError
	if errors.As(err, &re) {
		switch {
		case re.StatusCode == http.StatusUnauthorized:
			return ClassAuthReconnect
		case re.StatusCode == http.StatusTooManyRequests || re.StatusCode >= 500:
			return ClassTransient
		case re.StatusCode == http.StatusBadRequest || re.StatusCode == http.StatusNotFound || re.StatusCode == http.StatusForbidden:
			return ClassPermanent
		}
	}
	return ClassTransient
}

// RetryPolicy executes operations with exponential backoff, full jitter, and context cancellation.
type RetryPolicy struct {
	BaseDelay   time.Duration
	MaxDelay    time.Duration
	MaxAttempts int
	RandFloat64 func() float64
	Sleep       func(ctx context.Context, d time.Duration) error
}

// DefaultRetryPolicy returns the §5.4 default retry policy (1s..60s, max 8 attempts).
func DefaultRetryPolicy() *RetryPolicy {
	return &RetryPolicy{
		BaseDelay:   time.Second,
		MaxDelay:    60 * time.Second,
		MaxAttempts: 8,
		RandFloat64: rand.Float64,
		Sleep:       contextSleep,
	}
}

// Do runs op until it succeeds, hits a non-retryable error, exhausts MaxAttempts, or ctx is cancelled.
func (p *RetryPolicy) Do(ctx context.Context, op func(attempt int) error) error {
	maxAttempts := p.MaxAttempts
	if maxAttempts <= 0 {
		maxAttempts = 1
	}
	sleepFn := p.Sleep
	if sleepFn == nil {
		sleepFn = contextSleep
	}
	randFn := p.RandFloat64
	if randFn == nil {
		randFn = rand.Float64
	}

	for attempt := 0; attempt < maxAttempts; attempt++ {
		if err := ctx.Err(); err != nil {
			return err
		}
		err := op(attempt)
		if err == nil {
			return nil
		}
		class := ClassifyError(err)
		if class == ClassPermanent || class == ClassDiskOrPermission || class == ClassAuthReconnect {
			return err
		}
		if attempt == maxAttempts-1 {
			return err
		}

		delay := p.backoffDelay(attempt, err, randFn)
		if sleepErr := sleepFn(ctx, delay); sleepErr != nil {
			return sleepErr
		}
	}
	return nil
}

func (p *RetryPolicy) backoffDelay(attempt int, err error, randFn func() float64) time.Duration {
	var re *RetryableError
	if errors.As(err, &re) && re.RetryAfter > 0 {
		return re.RetryAfter
	}
	exp := math.Pow(2, float64(attempt))
	ceiling := time.Duration(float64(p.BaseDelay) * exp)
	if ceiling > p.MaxDelay || ceiling <= 0 {
		ceiling = p.MaxDelay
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
