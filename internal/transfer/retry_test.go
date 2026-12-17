package transfer

import (
	"context"
	"errors"
	"net/http"
	"os"
	"testing"
	"time"
)

func TestRetryPolicyInjectableBackoffAndPermanentStop(t *testing.T) {
	var sleeps []time.Duration
	policy := &RetryPolicy{
		BaseDelay:   time.Second,
		MaxDelay:    10 * time.Second,
		MaxAttempts: 4,
		RandFloat64: func() float64 { return 0.5 },
		Sleep: func(_ context.Context, d time.Duration) error {
			sleeps = append(sleeps, d)
			return nil
		},
	}

	attempts := 0
	err := policy.Do(context.Background(), func(int) error {
		attempts++
		if attempts < 3 {
			return &RetryableError{Err: errors.New("503"), StatusCode: http.StatusServiceUnavailable}
		}
		return nil
	})
	if err != nil || attempts != 3 || len(sleeps) != 2 {
		t.Fatalf("transient retry = (err=%v, attempts=%d, sleeps=%v)", err, attempts, sleeps)
	}

	// Permanent / disk errors must not retry.
	permAttempts := 0
	err = policy.Do(context.Background(), func(int) error {
		permAttempts++
		return os.ErrPermission
	})
	if !errors.Is(err, os.ErrPermission) || permAttempts != 1 {
		t.Fatalf("expected 1 attempt on permission error, got %d, %v", permAttempts, err)
	}
}

func TestRetryPolicyCancellationInterruptsBackoff(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	policy := &RetryPolicy{
		BaseDelay:   5 * time.Second,
		MaxDelay:    10 * time.Second,
		MaxAttempts: 3,
		RandFloat64: func() float64 { return 1.0 },
		Sleep:       contextSleep,
	}

	go func() {
		time.Sleep(20 * time.Millisecond)
		cancel()
	}()

	start := time.Now()
	err := policy.Do(ctx, func(int) error {
		return &RetryableError{Err: errors.New("429"), StatusCode: http.StatusTooManyRequests}
	})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("expected context.Canceled, got %v", err)
	}
	if time.Since(start) > time.Second {
		t.Fatal("cancellation did not interrupt backoff promptly")
	}
}
