package transfer

import (
	"context"
	"math/rand"
	"slices"
	"sync"
	"time"
)

const (
	// DefaultRequestBudgetUnits is 70% of Drive's 325,000 units/min per-user baseline.
	DefaultRequestBudgetUnits = 227500
	RequestBudgetWindow       = 60 * time.Second

	CostMetadata   = 5
	CostCreate     = 50
	CostPutOrProbe = 50
	CostList       = 100
	CostMedia      = 200
)

// CooldownGate coordinates shared monotonic rate-limit cooldowns across workers.
type CooldownGate struct {
	mu        sync.Mutex
	deadline  time.Time
	now       func() time.Time
	sleep     func(context.Context, time.Duration) error
	randFloat func() float64
}

func NewCooldownGate() *CooldownGate {
	return &CooldownGate{
		now:       time.Now,
		sleep:     contextSleep,
		randFloat: rand.Float64,
	}
}

// SetClock replaces the clock and/or sleep function for deterministic testing.
// Passing nil for either argument keeps the current function.
func (g *CooldownGate) SetClock(now func() time.Time, sleep func(context.Context, time.Duration) error) {
	if g == nil {
		return
	}
	g.mu.Lock()
	if now != nil {
		g.now = now
	}
	if sleep != nil {
		g.sleep = sleep
	}
	g.mu.Unlock()
}

// RecordRateLimit monotonically extends the shared cooldown deadline.
func (g *CooldownGate) RecordRateLimit(d time.Duration) {
	if g == nil || d <= 0 {
		return
	}
	g.mu.Lock()
	candidate := g.now().Add(d)
	if candidate.After(g.deadline) {
		g.deadline = candidate
	}
	g.mu.Unlock()
}

// Remaining returns the remaining cooldown duration, or 0 if expired.
func (g *CooldownGate) Remaining() time.Duration {
	if g == nil {
		return 0
	}
	g.mu.Lock()
	rem := g.deadline.Sub(g.now())
	g.mu.Unlock()
	if rem < 0 {
		return 0
	}
	return rem
}

// Wait sleeps cancellably outside locks until the shared cooldown expires,
// adding independent uniform jitter in [0, jitterCeiling] on release.
func (g *CooldownGate) Wait(ctx context.Context, jitterCeiling time.Duration) error {
	if g == nil {
		return nil
	}
	for {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		g.mu.Lock()
		nowFn := g.now
		sleepFn := g.sleep
		randFn := g.randFloat
		rem := g.deadline.Sub(nowFn())
		g.mu.Unlock()
		if rem <= 0 {
			return nil
		}
		waitDur := rem
		if jitterCeiling > 0 && randFn != nil {
			j := randFn()
			if j < 0 {
				j = 0
			} else if j > 1 {
				j = 1
			}
			waitDur += time.Duration(float64(jitterCeiling) * j)
		}
		if err := sleepFn(ctx, waitDur); err != nil {
			return err
		}
	}
}

type budgetEntry struct {
	at    time.Time
	units int
}

// RequestBudget enforces a shared, cancellable FIFO rolling-window unit budget.
type RequestBudget struct {
	mu      sync.Mutex
	limit   int
	window  time.Duration
	entries []budgetEntry
	used    int
	waiters []chan struct{}
	now     func() time.Time
	sleep   func(context.Context, time.Duration) error
}

func NewRequestBudget(limit int, window time.Duration) *RequestBudget {
	if limit <= 0 {
		limit = DefaultRequestBudgetUnits
	}
	if window <= 0 {
		window = RequestBudgetWindow
	}
	return &RequestBudget{
		limit:  limit,
		window: window,
		now:    time.Now,
		sleep:  contextSleep,
	}
}

// SetClock replaces the clock and/or sleep function for deterministic testing.
// Passing nil for either argument keeps the current function.
func (b *RequestBudget) SetClock(now func() time.Time, sleep func(context.Context, time.Duration) error) {
	if b == nil {
		return
	}
	b.mu.Lock()
	if now != nil {
		b.now = now
	}
	if sleep != nil {
		b.sleep = sleep
	}
	b.mu.Unlock()
}

// WaiterCount returns the number of callers currently queued waiting for budget capacity.
func (b *RequestBudget) WaiterCount() int {
	if b == nil {
		return 0
	}
	b.mu.Lock()
	n := len(b.waiters)
	b.mu.Unlock()
	return n
}

func (b *RequestBudget) pruneLocked(now time.Time) {
	cutoff := now.Add(-b.window)
	idx := 0
	for idx < len(b.entries) && !b.entries[idx].at.After(cutoff) {
		b.used -= b.entries[idx].units
		idx++
	}
	if idx > 0 {
		b.entries = b.entries[idx:]
		if b.used < 0 {
			b.used = 0
		}
	}
}

// Used returns the currently active units in the rolling window.
func (b *RequestBudget) Used() int {
	if b == nil {
		return 0
	}
	b.mu.Lock()
	b.pruneLocked(b.now())
	used := b.used
	b.mu.Unlock()
	return used
}

// Limit returns the configured unit budget per window.
func (b *RequestBudget) Limit() int {
	if b == nil {
		return 0
	}
	return b.limit
}

// Acquire reserves units in FIFO order, waiting cancellably if the window is full.
func (b *RequestBudget) Acquire(ctx context.Context, units int) error {
	return b.AcquireWithCooldown(ctx, units, nil, 0)
}

// AcquireWithCooldown synchronizes shared cooldown and rolling-window budget admission:
// it rechecks cooldown after any budget wait and never consumes budget while a cooldown is active.
func (b *RequestBudget) AcquireWithCooldown(ctx context.Context, units int, cooldown *CooldownGate, jitterCap time.Duration) error {
	if b == nil {
		if cooldown != nil {
			return cooldown.Wait(ctx, jitterCap)
		}
		return nil
	}
	if units <= 0 {
		if cooldown != nil {
			return cooldown.Wait(ctx, jitterCap)
		}
		return nil
	}
	var myCh chan struct{}
	for {
		if cooldown != nil && cooldown.Remaining() > 0 {
			if err := cooldown.Wait(ctx, jitterCap); err != nil {
				b.removeWaiter(myCh)
				return err
			}
		}
		b.mu.Lock()
		if ctx.Err() != nil {
			b.removeWaiterLocked(myCh)
			b.mu.Unlock()
			return ctx.Err()
		}
		if cooldown != nil && cooldown.Remaining() > 0 {
			b.mu.Unlock()
			continue
		}
		now := b.now()
		b.pruneLocked(now)
		atHead := len(b.waiters) == 0 || (myCh != nil && b.waiters[0] == myCh)
		fits := b.used+units <= b.limit || (units > b.limit && b.used == 0)
		if atHead && fits {
			if myCh != nil {
				b.waiters = b.waiters[1:]
			}
			b.entries = append(b.entries, budgetEntry{at: now, units: units})
			b.used += units
			b.signalHeadLocked()
			b.mu.Unlock()
			return nil
		}
		if myCh == nil {
			myCh = make(chan struct{}, 1)
			b.waiters = append(b.waiters, myCh)
			atHead = b.waiters[0] == myCh
		}
		var waitDur time.Duration
		if atHead {
			if len(b.entries) > 0 {
				waitDur = b.entries[0].at.Add(b.window).Sub(now)
			}
			if waitDur <= 0 {
				waitDur = 10 * time.Millisecond
			}
		}
		sleepFn := b.sleep
		b.mu.Unlock()

		if !atHead {
			select {
			case <-ctx.Done():
				b.removeWaiter(myCh)
				return ctx.Err()
			case <-myCh:
				continue
			}
		}

		if sleepFn == nil {
			timer := time.NewTimer(waitDur)
			select {
			case <-ctx.Done():
				if !timer.Stop() {
					select {
					case <-timer.C:
					default:
					}
				}
				b.removeWaiter(myCh)
				return ctx.Err()
			case <-myCh:
				if !timer.Stop() {
					select {
					case <-timer.C:
					default:
					}
				}
			case <-timer.C:
			}
			continue
		}

		waitCtx, cancelWait := context.WithCancel(ctx)
		sleepDone := make(chan error, 1)
		go func() {
			sleepDone <- sleepFn(waitCtx, waitDur)
		}()
		select {
		case <-myCh:
			cancelWait()
			<-sleepDone
		case err := <-sleepDone:
			cancelWait()
			if err != nil {
				b.removeWaiter(myCh)
				return err
			}
		case <-ctx.Done():
			cancelWait()
			<-sleepDone
			b.removeWaiter(myCh)
			return ctx.Err()
		}
	}
}

func (b *RequestBudget) signalHeadLocked() {
	if len(b.waiters) > 0 {
		select {
		case b.waiters[0] <- struct{}{}:
		default:
		}
	}
}

func (b *RequestBudget) removeWaiterLocked(ch chan struct{}) {
	if ch == nil {
		return
	}
	b.waiters = slices.DeleteFunc(b.waiters, func(w chan struct{}) bool { return w == ch })
	b.signalHeadLocked()
}

func (b *RequestBudget) removeWaiter(ch chan struct{}) {
	if ch == nil {
		return
	}
	b.mu.Lock()
	b.removeWaiterLocked(ch)
	b.mu.Unlock()
}
