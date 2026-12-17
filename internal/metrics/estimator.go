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
// of monotonically increasing positions. Regressions start a new baseline.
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
	e.samples = e.samples[:0]
	e.lastBytes = 0
	e.hasBaseline = false
}

// Record adds a byte position observation. Regressions reset the baseline.
func (e *SpeedEstimator) Record(position int64) {
	e.mu.Lock()
	defer e.mu.Unlock()

	t := e.now()
	if !e.hasBaseline || position < e.lastBytes {
		e.hasBaseline = true
		e.samples = e.samples[:0]
	}
	e.lastBytes = position

	// Ten seconds at 4 Hz plus headroom. Bound memory for faster callers too.
	const maxSamples = 48
	if len(e.samples) == maxSamples {
		copy(e.samples, e.samples[1:])
		e.samples = e.samples[:maxSamples-1]
	}
	e.samples = append(e.samples, sample{at: t, bytes: position})

	cutoff := t.Add(-e.window)
	pruneIdx := 0
	for pruneIdx < len(e.samples)-1 && e.samples[pruneIdx].at.Before(cutoff) {
		pruneIdx++
	}
	if pruneIdx > 0 {
		remaining := copy(e.samples, e.samples[pruneIdx:])
		e.samples = e.samples[:remaining]
	}
}

// BytesPerSecond returns the smoothed throughput in bytes/sec, or 0 if insufficient samples.
func (e *SpeedEstimator) BytesPerSecond() float64 {
	return e.rate(false)
}

// StableRate requires at least two observed advances over a second before
// using the rate to predict remaining time.
func (e *SpeedEstimator) StableRate() float64 {
	return e.rate(true)
}

func (e *SpeedEstimator) rate(stable bool) float64 {
	e.mu.Lock()
	defer e.mu.Unlock()

	if len(e.samples) < 2 {
		return 0
	}
	first := e.samples[0]
	last := e.samples[len(e.samples)-1]
	if e.now().Sub(last.at) >= e.window {
		return 0
	}
	if stable {
		if last.at.Sub(first.at) < time.Second {
			return 0
		}
		advances := 0
		for i := 1; i < len(e.samples); i++ {
			if e.samples[i].bytes > e.samples[i-1].bytes {
				advances++
			}
		}
		if advances < 2 {
			return 0
		}
	}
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
