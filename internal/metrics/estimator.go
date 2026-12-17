package metrics

import (
	"math"
	"sync"
	"time"
)

type sample struct {
	at    time.Time
	bytes int64
}

// SpeedEstimator computes smoothed throughput (bytes/sec) over a rolling window
// of unique confirmed bytes, ignoring regressions and NaN/Inf.
type SpeedEstimator struct {
	mu          sync.Mutex
	window      time.Duration
	now         func() time.Time
	samples     []sample
	lastBytes   int64
	hasBaseline bool
}

// NewSpeedEstimator creates a rolling-window speed estimator (default 10s).
func NewSpeedEstimator(window time.Duration, now func() time.Time) *SpeedEstimator {
	if window <= 0 {
		window = 10 * time.Second
	}
	if now == nil {
		now = time.Now
	}
	return &SpeedEstimator{
		window: window,
		now:    now,
	}
}

// Reset clears all samples (call on resume or retry so prior progress does not spike speed).
func (e *SpeedEstimator) Reset() {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.samples = nil
	e.lastBytes = 0
	e.hasBaseline = false
}

// Record adds a confirmed byte offset observation. Regressions are ignored.
func (e *SpeedEstimator) Record(confirmedBytes int64) {
	e.mu.Lock()
	defer e.mu.Unlock()

	t := e.now()
	if !e.hasBaseline {
		e.hasBaseline = true
		e.lastBytes = confirmedBytes
		e.samples = []sample{{at: t, bytes: confirmedBytes}}
		return
	}
	if confirmedBytes < e.lastBytes {
		// Server offset regressed; reset window to avoid negative speed.
		e.lastBytes = confirmedBytes
		e.samples = []sample{{at: t, bytes: confirmedBytes}}
		return
	}
	e.lastBytes = confirmedBytes
	e.samples = append(e.samples, sample{at: t, bytes: confirmedBytes})

	cutoff := t.Add(-e.window)
	pruneIdx := 0
	for pruneIdx < len(e.samples)-1 && e.samples[pruneIdx].at.Before(cutoff) {
		pruneIdx++
	}
	if pruneIdx > 0 {
		e.samples = e.samples[pruneIdx:]
	}
}

// BytesPerSecond returns the smoothed throughput in bytes/sec, or 0 if insufficient samples.
func (e *SpeedEstimator) BytesPerSecond() float64 {
	e.mu.Lock()
	defer e.mu.Unlock()

	if len(e.samples) < 2 {
		return 0
	}
	first := e.samples[0]
	last := e.samples[len(e.samples)-1]
	dt := last.at.Sub(first.at).Seconds()
	if dt <= 0 {
		return 0
	}
	delta := last.bytes - first.bytes
	if delta <= 0 {
		return 0
	}
	bps := float64(delta) / dt
	if math.IsNaN(bps) || math.IsInf(bps, 0) || bps < 0 {
		return 0
	}
	return bps
}
