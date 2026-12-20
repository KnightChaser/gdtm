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

func TestBudgetWaiterWakeup(t *testing.T) {
	var clockMu sync.Mutex
	now := time.Date(2026, 12, 20, 0, 0, 0, 0, time.UTC)
	wakeSleep := make(chan struct{})

	b := NewRequestBudget(100, 60*time.Second)
	b.now = func() time.Time {
		clockMu.Lock()
		defer clockMu.Unlock()
		return now
	}
	b.sleep = func(ctx context.Context, _ time.Duration) error {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-wakeSleep:
			return nil
		}
	}

	// Fill 80 of 100 units.
	if err := b.Acquire(context.Background(), 80); err != nil {
		t.Fatalf("Acquire(80) = %v", err)
	}

	// Queue a 30-unit head request, then a 10-unit follower.
	headCtx, cancelHead := context.WithCancel(context.Background())
	headDone := make(chan error, 1)
	go func() {
		headDone <- b.Acquire(headCtx, 30)
	}()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		b.mu.Lock()
		n := len(b.waiters)
		b.mu.Unlock()
		if n == 1 {
			break
		}
		time.Sleep(2 * time.Millisecond)
	}

	followerDone := make(chan error, 1)
	go func() {
		followerDone <- b.Acquire(context.Background(), 10)
	}()
	deadline = time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		b.mu.Lock()
		n := len(b.waiters)
		b.mu.Unlock()
		if n == 2 {
			break
		}
		time.Sleep(2 * time.Millisecond)
	}

	// Confirm FIFO blocks the 10-unit follower while 30-unit head is waiting.
	select {
	case err := <-followerDone:
		cancelHead()
		t.Fatalf("follower completed before head cancelled: err=%v", err)
	case <-time.After(20 * time.Millisecond):
	}

	// Cancel head WITHOUT advancing fake time: follower must wake and complete immediately!
	cancelHead()
	if err := <-headDone; !errors.Is(err, context.Canceled) {
		t.Fatalf("head Acquire(30) = %v, want context.Canceled", err)
	}
	select {
	case err := <-followerDone:
		if err != nil {
			t.Fatalf("follower Acquire(10) = %v, want nil", err)
		}
	case <-time.After(1 * time.Second):
		t.Fatal("follower did not wake promptly after head cancellation")
	}
	if used := b.Used(); used != 90 {
		t.Fatalf("Used() = %d, want 90", used)
	}
	b.mu.Lock()
	leaked := len(b.waiters)
	b.mu.Unlock()
	if leaked != 0 {
		t.Fatalf("waiters leaked = %d, want 0", leaked)
	}

	// Middle cancellation + simultaneous expiry without double charging.
	h2Ctx, cancelH2 := context.WithCancel(context.Background())
	midCtx, cancelMid := context.WithCancel(context.Background())
	h2Done := make(chan error, 1)
	midDone := make(chan error, 1)
	tailDone := make(chan error, 1)
	go func() { h2Done <- b.Acquire(h2Ctx, 20) }()
	for {
		b.mu.Lock()
		n := len(b.waiters)
		b.mu.Unlock()
		if n == 1 {
			break
		}
		time.Sleep(2 * time.Millisecond)
	}
	go func() { midDone <- b.Acquire(midCtx, 25) }()
	for {
		b.mu.Lock()
		n := len(b.waiters)
		b.mu.Unlock()
		if n == 2 {
			break
		}
		time.Sleep(2 * time.Millisecond)
	}
	go func() { tailDone <- b.Acquire(context.Background(), 15) }()
	for {
		b.mu.Lock()
		n := len(b.waiters)
		b.mu.Unlock()
		if n == 3 {
			break
		}
		time.Sleep(2 * time.Millisecond)
	}

	cancelMid()
	if err := <-midDone; !errors.Is(err, context.Canceled) {
		cancelH2()
		t.Fatalf("middle cancel = %v, want context.Canceled", err)
	}

	// Advance fake clock past 60s window and wake sleep: h2 (20) + tail (15) = 35 units, 0 waiters.
	clockMu.Lock()
	now = now.Add(61 * time.Second)
	clockMu.Unlock()
	close(wakeSleep)
	if err := <-h2Done; err != nil {
		t.Fatalf("h2 Acquire(20) = %v", err)
	}
	if err := <-tailDone; err != nil {
		t.Fatalf("tail Acquire(15) = %v", err)
	}
	cancelH2()
	if used := b.Used(); used != 35 {
		t.Fatalf("Used() after expiry = %d, want 35 (no double charging)", used)
	}
	b.mu.Lock()
	leaked = len(b.waiters)
	b.mu.Unlock()
	if leaked != 0 {
		t.Fatalf("waiters leaked after expiry = %d, want 0", leaked)
	}
}

func TestCooldownExtendsWhileBudgetBlocked(t *testing.T) {
	var clockMu sync.Mutex
	now := time.Date(2026, 12, 20, 0, 0, 0, 0, time.UTC)
	getNow := func() time.Time {
		clockMu.Lock()
		defer clockMu.Unlock()
		return now
	}
	budgetWake := make(chan struct{})
	cooldownEntered := make(chan struct{}, 1)
	cooldownWake := make(chan struct{})

	b := NewRequestBudget(100, 5*time.Second)
	b.now = getNow
	b.sleep = func(ctx context.Context, _ time.Duration) error {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-budgetWake:
			return nil
		}
	}

	cd := NewCooldownGate()
	cd.now = getNow
	cd.randFloat = func() float64 { return 0 }
	cd.sleep = func(ctx context.Context, _ time.Duration) error {
		select {
		case cooldownEntered <- struct{}{}:
		default:
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-cooldownWake:
			return nil
		}
	}

	// Fill budget to 100/100 so next AcquireWithCooldown blocks on budget.
	if err := b.Acquire(context.Background(), 100); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		done <- b.AcquireWithCooldown(context.Background(), 10, cd, 0)
	}()
	for {
		b.mu.Lock()
		n := len(b.waiters)
		b.mu.Unlock()
		if n == 1 {
			break
		}
		time.Sleep(2 * time.Millisecond)
	}

	// Inject a 429 cooldown (30s) while caller is blocked on budget, then expire budget first (+10s).
	cd.RecordRateLimit(30 * time.Second)
	clockMu.Lock()
	now = now.Add(10 * time.Second)
	clockMu.Unlock()
	close(budgetWake)

	// Caller must enter cooldown wait instead of dispatching early!
	select {
	case <-cooldownEntered:
	case err := <-done:
		t.Fatalf("dispatched early while cooldown active: err=%v", err)
	case <-time.After(1 * time.Second):
		t.Fatal("timed out waiting for caller to recheck cooldown after budget expiry")
	}
	if used := b.Used(); used != 0 {
		t.Fatalf("budget was consumed before cooldown expired: used=%d, want 0", used)
	}

	// Advance clock past cooldown and release cooldown sleep -> caller now completes and debits 10.
	clockMu.Lock()
	now = now.Add(25 * time.Second)
	clockMu.Unlock()
	close(cooldownWake)

	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("AcquireWithCooldown() = %v", err)
		}
	case <-time.After(1 * time.Second):
		t.Fatal("timed out waiting for AcquireWithCooldown after cooldown expired")
	}
	if used := b.Used(); used != 10 {
		t.Fatalf("Used() after admission = %d, want 10", used)
	}
}
