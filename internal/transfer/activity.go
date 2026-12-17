package transfer

import (
	"context"
	"io"
	"sync/atomic"
	"time"

	"github.com/KnightChaser/gdtm/internal/metrics"
)

// Activity is transient. Only a durable checkpoint may change a resume offset.
type Activity struct {
	InFlightBytes int64   `json:"inFlightBytes"`
	LocalBPS      float64 `json:"localBps"`
	UsefulBPS     float64 `json:"usefulBps"`
}

// A fresh counter belongs to exactly one payload request. A late transport
// read can only change that old counter, never its successor or the store.
type attempt struct {
	start, length int64
	bytes         atomic.Int64
	finished      atomic.Bool
}

type bodyReader struct {
	io.Reader
	attempt *attempt
}

func (r bodyReader) Read(p []byte) (int, error) {
	n, err := r.Reader.Read(p)
	r.attempt.bytes.Add(int64(n))
	return n, err
}

type fileWriter struct {
	io.Writer
	attempt *attempt
}

func (w fileWriter) Write(p []byte) (int, error) {
	n, err := w.Writer.Write(p)
	w.attempt.bytes.Add(int64(n))
	return n, err
}

// Payload instrumentation is scoped to the runner context. Standalone
// engines and metadata/probe requests need no manager or sampling goroutine.
type activityKey struct{}
type startAttempt func(offset, length int64) *attempt

func beginAttempt(ctx context.Context, offset, length int64) *attempt {
	start, _ := ctx.Value(activityKey{}).(startAttempt)
	if start == nil {
		return nil
	}
	return start(offset, length)
}

func (m *Manager) beginAttempt(r *execution, offset, length int64) *attempt {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.active != r || r.ctx.Err() != nil || m.jobs[r.id].State != StateTransferring {
		return nil
	}
	a := &attempt{start: offset, length: length}
	live := &r.live
	if live.current != nil || live.local == nil || live.confirmed != offset {
		// Retry without a checkpoint, a fresh run, or a corrected position.
		live.reset(m.now, offset)
	}
	live.current = a
	m.scheduleLocked(r)
	return a
}

const stallInterval = time.Second

// All fields except the transport counters are protected by Manager.mu.
type activityWindow struct {
	current       *attempt
	local, useful *metrics.SpeedEstimator
	confirmed     int64
	lastPosition  int64
	lastChange    time.Time
	latest        Activity
}

func (w *activityWindow) reset(now func() time.Time, offset int64) {
	*w = activityWindow{
		local:        metrics.NewSpeedEstimator(10*time.Second, now),
		useful:       metrics.NewSpeedEstimator(10*time.Second, now),
		confirmed:    offset,
		lastPosition: offset,
		lastChange:   now(),
	}
	w.local.Record(offset)
	w.useful.Record(offset)
}

func (w *activityWindow) commit(n int64) {
	a := w.current
	if a == nil || n != a.start+a.length {
		// Probes and partial ACKs establish a new baseline, not throughput.
		*w = activityWindow{}
		return
	}
	w.current = nil
	w.confirmed = n
	w.latest.InFlightBytes = 0
}

func (w *activityWindow) sample(now time.Time, confirmed int64) Activity {
	if w.local == nil || w.confirmed != confirmed {
		return Activity{}
	}
	// Transport completion can race the sampling timer before the checkpoint
	// is committed. Retire the whole reading together. Do not feed a temporary
	// zero or a speculative ACK into either rate window.
	var pending int64
	if a := w.current; a != nil {
		if a.finished.Load() {
			w.latest = Activity{}
			return w.latest
		}
		pending = min(a.length, a.bytes.Load())
	}
	position := confirmed + pending
	if position > w.lastPosition {
		w.lastChange = now
	} else if now.Sub(w.lastChange) >= stallInterval {
		w.local.Reset()
		w.useful.Reset()
	}
	w.lastPosition = position
	w.local.Record(position)
	w.useful.Record(confirmed)
	w.latest = Activity{
		InFlightBytes: pending,
		LocalBPS:      w.local.BytesPerSecond(),
		UsefulBPS:     w.useful.StableRate(),
	}
	return w.latest
}

// ActivityFor returns a sample only when it still describes the requested
// checkpoint. A list refresh cannot attach old activity to a newer ACK.
func (m *Manager) ActivityFor(id JobID, confirmed int64) Activity {
	m.mu.Lock()
	defer m.mu.Unlock()
	r := m.active
	if r == nil || r.id != id || r.live.confirmed != confirmed || m.jobs[id].State != StateTransferring {
		return Activity{}
	}
	current := r.live.latest
	if a := r.live.current; a != nil && a.finished.Load() {
		return Activity{}
	}
	return current
}
