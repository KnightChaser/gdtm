package transfer

import (
	"context"
	"errors"
	"net/http"
	"sync"
	"testing"
	"time"

	"github.com/KnightChaser/gdtm/internal/drive"
)

type stubStateWriter struct {
	mu     sync.Mutex
	states []State
}

func (s *stubStateWriter) UpdateJobState(_ context.Context, _ JobID, to State, _, _ string) error {
	s.mu.Lock()
	s.states = append(s.states, to)
	s.mu.Unlock()
	return nil
}

type stubAuthClient struct {
	refreshes int
	err       error
}

func (s *stubAuthClient) RefreshAccessToken(context.Context) error {
	s.refreshes++
	return s.err
}

func TestBackoffDelayJitterEndpoints(t *testing.T) {
	base := 2 * time.Second
	capDelay := 10 * time.Second

	if got := backoffDelay(0, base, capDelay, func() float64 { return 0 }); got != 0 {
		t.Fatalf("attempt 0 jitter=0: got %v, want 0", got)
	}
	if got := backoffDelay(0, base, capDelay, func() float64 { return 1 }); got != 2*time.Second {
		t.Fatalf("attempt 0 jitter=1: got %v, want 2s", got)
	}
	if got := backoffDelay(3, base, capDelay, func() float64 { return 1 }); got != 10*time.Second {
		t.Fatalf("attempt 3 jitter=1 (capped): got %v, want 10s", got)
	}
}

func TestZeroRetriesAllowsSingle401RefreshAndDisablesTransientRetry(t *testing.T) {
	auth := &stubAuthClient{}
	sw := &stubStateWriter{}
	r := &requestRetry{
		store:     sw,
		id:        "job-1",
		client:    auth,
		policy:    RetryPolicy{MaxRetries: 0, BaseDelay: time.Second, CapDelay: 10 * time.Second},
		policySet: true,
		sleep:     func(context.Context, time.Duration) error { t.Fatal("sleep should not be called"); return nil },
	}

	// First 401 triggers 1 refresh.
	if err := r.wait(context.Background(), StatePreparing, 0, drive.ErrUnauthorized); err != nil {
		t.Fatalf("first 401 wait() = %v, want nil", err)
	}
	if auth.refreshes != 1 {
		t.Fatalf("refreshes = %d, want 1", auth.refreshes)
	}
	// Second 401 fails.
	if err := r.wait(context.Background(), StatePreparing, 0, drive.ErrUnauthorized); !errors.Is(err, drive.ErrUnauthorized) {
		t.Fatalf("second 401 wait() = %v, want ErrUnauthorized", err)
	}
	// Transient error with MaxRetries=0 fails immediately without sleeping.
	if err := r.wait(context.Background(), StatePreparing, 0, drive.ErrTransient); !errors.Is(err, drive.ErrTransient) {
		t.Fatalf("transient wait() = %v, want ErrTransient", err)
	}
}

func TestRateLimitAboveCapPublishesSharedCooldownAndReturns(t *testing.T) {
	now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	gate := NewCooldownGate()
	gate.now = func() time.Time { return now }

	sw := &stubStateWriter{}
	r := &requestRetry{
		store:     sw,
		id:        "job-rl",
		policy:    RetryPolicy{MaxRetries: 3, BaseDelay: time.Second, CapDelay: 30 * time.Second},
		policySet: true,
		cooldown:  gate,
		sleep:     func(context.Context, time.Duration) error { t.Fatal("should not sleep when RetryAfter > CapDelay"); return nil },
	}

	err := &drive.RequestError{Kind: drive.ErrRateLimit, StatusCode: http.StatusTooManyRequests, RetryAfter: 90 * time.Second}
	if got := r.wait(context.Background(), StateTransferring, 0, err); !errors.Is(got, drive.ErrRateLimit) {
		t.Fatalf("wait() = %v, want ErrRateLimit", got)
	}
	if rem := gate.Remaining(); rem != 90*time.Second {
		t.Fatalf("gate.Remaining() = %v, want 90s", rem)
	}
}

func TestCooldownGateMonotonicAndCancellable(t *testing.T) {
	now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	var slept []time.Duration
	gate := NewCooldownGate()
	gate.now = func() time.Time { return now }
	gate.randFloat = func() float64 { return 0.5 }
	gate.sleep = func(_ context.Context, d time.Duration) error {
		slept = append(slept, d)
		now = now.Add(d)
		return nil
	}

	gate.RecordRateLimit(5 * time.Second)
	gate.RecordRateLimit(2 * time.Second) // shorter must not shrink deadline
	if gate.Remaining() != 5*time.Second {
		t.Fatalf("Remaining() = %v, want 5s", gate.Remaining())
	}
	if err := gate.Wait(context.Background(), 2*time.Second); err != nil {
		t.Fatalf("Wait() = %v", err)
	}
	if len(slept) != 1 || slept[0] != 6*time.Second {
		t.Fatalf("slept = %v, want [6s]", slept)
	}

	// Cancellation while waiting returns context.Canceled.
	gate.RecordRateLimit(10 * time.Second)
	gate.sleep = contextSleep
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := gate.Wait(ctx, time.Second); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled Wait() = %v, want context.Canceled", err)
	}
}

func TestRequestBudgetSlidingWindowAndCancellation(t *testing.T) {
	now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	b := NewRequestBudget(250, 60*time.Second)
	b.now = func() time.Time { return now }
	b.sleep = func(_ context.Context, d time.Duration) error {
		now = now.Add(d)
		return nil
	}

	if err := b.Acquire(context.Background(), 200); err != nil {
		t.Fatalf("Acquire(200) = %v", err)
	}
	if b.Used() != 200 {
		t.Fatalf("Used() = %d, want 200", b.Used())
	}

	// Cancelled waiter must not consume units.
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := b.Acquire(ctx, 100); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled Acquire(100) = %v, want context.Canceled", err)
	}
	if b.Used() != 200 {
		t.Fatalf("Used() after cancelled Acquire = %d, want 200", b.Used())
	}

	// Advancing fake clock past window expires the 200-unit reservation.
	if err := b.Acquire(context.Background(), 100); err != nil {
		t.Fatalf("Acquire(100) after window expiry = %v", err)
	}
	if b.Used() != 100 {
		t.Fatalf("Used() = %d, want 100", b.Used())
	}
}
