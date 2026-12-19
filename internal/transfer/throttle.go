package transfer

import (
	"context"
	"io"
	"sync"
	"time"
)

// BandwidthLimiter implements a context-aware, dynamically adjustable token-bucket rate limiter.
// A limit <= 0 means unlimited.
type BandwidthLimiter struct {
	mu     sync.Mutex
	limit  int64
	tokens float64
	last   time.Time
	notify chan struct{}
}

// NewBandwidthLimiter creates a limiter with the given bytes-per-second cap (<= 0 for unlimited).
func NewBandwidthLimiter(bps int64) *BandwidthLimiter {
	if bps < 0 {
		bps = 0
	}
	return &BandwidthLimiter{
		limit:  bps,
		last:   time.Now(),
		notify: make(chan struct{}),
	}
}

// Limit returns the current bytes-per-second limit (0 means unlimited).
func (l *BandwidthLimiter) Limit() int64 {
	if l == nil {
		return 0
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.limit
}

// SetLimit updates the bytes-per-second limit (<= 0 for unlimited) and wakes any waiting callers.
func (l *BandwidthLimiter) SetLimit(bps int64) {
	if l == nil {
		return
	}
	if bps < 0 {
		bps = 0
	}
	l.mu.Lock()
	l.limit = bps
	if bps > 0 {
		_, burst := l.bucketBounds(bps)
		if l.tokens > burst {
			l.tokens = burst
		}
	} else {
		l.tokens = 0
	}
	l.last = time.Now()
	close(l.notify)
	l.notify = make(chan struct{})
	l.mu.Unlock()
}

func (l *BandwidthLimiter) bucketBounds(limit int64) (maxStep int, burst float64) {
	maxStep = int(max(int64(4096), min(limit/8, int64(256*1024))))
	burst = float64(max(int64(maxStep), min(limit/4, int64(1024*1024))))
	return maxStep, burst
}

// Acquire blocks until up to want bytes are permitted or ctx is cancelled.
func (l *BandwidthLimiter) Acquire(ctx context.Context, want int) (int, error) {
	if l == nil || want <= 0 {
		return want, nil
	}
	for {
		if err := ctx.Err(); err != nil {
			return 0, err
		}

		l.mu.Lock()
		limit := l.limit
		if limit <= 0 {
			l.mu.Unlock()
			return want, nil
		}

		now := time.Now()
		maxStep, burst := l.bucketBounds(limit)
		if elapsed := now.Sub(l.last).Seconds(); elapsed > 0 {
			l.tokens += elapsed * float64(limit)
			if l.tokens > burst {
				l.tokens = burst
			}
		}
		l.last = now

		req := min(want, maxStep)
		if l.tokens >= float64(req) {
			l.tokens -= float64(req)
			l.mu.Unlock()
			return req, nil
		}

		deficit := float64(req) - l.tokens
		waitDur := max(time.Millisecond, time.Duration(deficit/float64(limit)*float64(time.Second)))
		ch := l.notify
		l.mu.Unlock()

		timer := time.NewTimer(waitDur)
		select {
		case <-ctx.Done():
			timer.Stop()
			return 0, ctx.Err()
		case <-ch:
			timer.Stop()
		case <-timer.C:
		}
	}
}

// Refund returns unused tokens from a short read/write back to the bucket.
func (l *BandwidthLimiter) Refund(unused int) {
	if l == nil || unused <= 0 {
		return
	}
	l.mu.Lock()
	if l.limit > 0 {
		_, burst := l.bucketBounds(l.limit)
		l.tokens += float64(unused)
		if l.tokens > burst {
			l.tokens = burst
		}
	}
	l.mu.Unlock()
}

type throttledReader struct {
	ctx     context.Context
	r       io.Reader
	limiter *BandwidthLimiter
}

func newThrottledReader(ctx context.Context, r io.Reader, limiter *BandwidthLimiter) io.Reader {
	if limiter == nil {
		return r
	}
	return &throttledReader{ctx: ctx, r: r, limiter: limiter}
}

func (r *throttledReader) Read(p []byte) (int, error) {
	allowed, err := r.limiter.Acquire(r.ctx, len(p))
	if err != nil {
		return 0, err
	}
	n, err := r.r.Read(p[:allowed])
	if n < allowed {
		r.limiter.Refund(allowed - n)
	}
	return n, err
}

type throttledWriter struct {
	ctx     context.Context
	w       io.Writer
	limiter *BandwidthLimiter
}

func newThrottledWriter(ctx context.Context, w io.Writer, limiter *BandwidthLimiter) io.Writer {
	if limiter == nil {
		return w
	}
	return &throttledWriter{ctx: ctx, w: w, limiter: limiter}
}

func (w *throttledWriter) Write(p []byte) (int, error) {
	written := 0
	for written < len(p) {
		allowed, err := w.limiter.Acquire(w.ctx, len(p)-written)
		if err != nil {
			return written, err
		}
		n, err := w.w.Write(p[written : written+allowed])
		written += n
		if n < allowed {
			w.limiter.Refund(allowed - n)
		}
		if err != nil {
			return written, err
		}
	}
	return written, nil
}
