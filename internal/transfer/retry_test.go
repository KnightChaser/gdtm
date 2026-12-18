package transfer

import (
	"context"
	"errors"
	"os"
	"testing"
	"time"

	"github.com/KnightChaser/gdtm/internal/drive"
)

func TestRequestRetryInjectableBackoffAndPermanentStop(t *testing.T) {
	var sleeps []time.Duration
	store := newMemUploadStore(&Job{ID: "r1", State: StateTransferring})
	r := &requestRetry{
		store:     store,
		id:        "r1",
		randFloat: func() float64 { return 0.5 },
		sleep: func(_ context.Context, d time.Duration) error {
			sleeps = append(sleeps, d)
			return nil
		},
	}

	attempts := 0
	_, err := retryRead(context.Background(), r, StateTransferring, func() (int, error) {
		attempts++
		if attempts < 3 {
			return 0, drive.ErrTransient
		}
		return 42, nil
	})
	if err != nil || attempts != 3 || len(sleeps) != 2 {
		t.Fatalf("transient retry = (err=%v, attempts=%d, sleeps=%v)", err, attempts, sleeps)
	}

	// Permanent / permission errors must not retry.
	permAttempts := 0
	_, err = retryRead(context.Background(), r, StateTransferring, func() (int, error) {
		permAttempts++
		return 0, os.ErrPermission
	})
	if !errors.Is(err, os.ErrPermission) || permAttempts != 1 {
		t.Fatalf("expected 1 attempt on permission error, got %d, %v", permAttempts, err)
	}
}

func TestRequestRetryCancellationInterruptsBackoff(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	store := newMemUploadStore(&Job{ID: "r2", State: StateTransferring})
	r := &requestRetry{
		store:     store,
		id:        "r2",
		randFloat: func() float64 { return 1.0 },
		sleep:     contextSleep,
	}

	go func() {
		time.Sleep(20 * time.Millisecond)
		cancel()
	}()

	start := time.Now()
	_, err := retryRead(ctx, r, StateTransferring, func() (int, error) {
		return 0, drive.ErrRateLimit
	})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("expected context.Canceled, got %v", err)
	}
	if time.Since(start) > time.Second {
		t.Fatal("cancellation did not interrupt backoff promptly")
	}
}
