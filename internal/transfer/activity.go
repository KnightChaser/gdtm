package transfer

import (
	"context"
	"io"
	"sync"
	"sync/atomic"
	"time"

	"github.com/KnightChaser/gdtm/internal/metrics"
)

// HashPhase identifies which full-file read is currently running.
type HashPhase string

const (
	PhaseFingerprint    HashPhase = "fingerprint"
	PhaseRevalidate     HashPhase = "revalidate"
	PhaseVerifyUpload   HashPhase = "verify_upload"
	PhaseVerifyDownload HashPhase = "verify_download"
)

// HashProgress reports transient local file hashing progress separately from network transfers.
type HashProgress struct {
	Phase          HashPhase `json:"phase"`
	ProcessedBytes int64     `json:"processedBytes"`
	TotalBytes     int64     `json:"totalBytes"`
	BytesPerSec    float64   `json:"bytesPerSec"`
}

// Activity is transient. Only a durable checkpoint may change a resume offset.
type Activity struct {
	InFlightBytes int64         `json:"inFlightBytes"`
	LocalBPS      float64       `json:"localBps"`
	UsefulBPS     float64       `json:"usefulBps"`
	ElapsedSec    int64         `json:"elapsedSec,omitempty"`
	Hash          *HashProgress `json:"hash,omitempty"`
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
	if !m.isCurrentActiveLocked(r) || r.ctx.Err() != nil || m.jobs[r.id].State != StateTransferring {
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
	lastUseful    int64
	lastPosition  int64
	lastChange    time.Time
	startedAt     time.Time
	latest        Activity
}

func (w *activityWindow) reset(now func() time.Time, offset int64) {
	t := now()
	*w = activityWindow{
		local:        metrics.NewSpeedEstimator(10*time.Second, now),
		useful:       metrics.NewSpeedEstimator(120*time.Second, now),
		confirmed:    offset,
		lastUseful:   offset,
		lastPosition: offset,
		lastChange:   t,
		startedAt:    t,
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
	if w.useful != nil && n != w.lastUseful {
		w.useful.Record(n)
		w.lastUseful = n
	}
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
		w.lastUseful = -1
	}
	w.lastPosition = position
	w.local.Record(position)
	if confirmed != w.lastUseful {
		w.useful.Record(confirmed)
		w.lastUseful = confirmed
	}
	w.latest = Activity{
		InFlightBytes: pending,
		LocalBPS:      w.local.BytesPerSecond(),
		UsefulBPS:     w.useful.StableRate(),
		ElapsedSec:    max(0, int64(now.Sub(w.startedAt).Seconds())),
	}
	return w.latest
}

// ActivityFor returns a sample only when it still describes the requested
// checkpoint. A list refresh cannot attach old activity to a newer ACK.
func (m *Manager) ActivityFor(id JobID, confirmed int64) Activity {
	m.mu.Lock()
	defer m.mu.Unlock()
	r := m.active[id]
	if r == nil || m.jobs[id] == nil {
		return Activity{}
	}
	state := m.jobs[id].State
	if state == StatePreparing || state == StateVerifying {
		if h := r.hash.current; h != nil && !h.finished.Load() && r.hash.latest != nil {
			cp := *r.hash.latest
			return Activity{Hash: &cp}
		}
		return Activity{}
	}
	if r.live.confirmed != confirmed || state != StateTransferring {
		return Activity{}
	}
	current := r.live.latest
	if a := r.live.current; a != nil && a.finished.Load() {
		return Activity{}
	}
	return current
}

type hashKey struct{}
type startHashFunc func(phase HashPhase, total int64) (*hashAttempt, func())

type hashAttempt struct {
	phase    HashPhase
	total    int64
	bytes    atomic.Int64
	finished atomic.Bool
}

type hashReader struct {
	io.Reader
	attempt *hashAttempt
}

func (r hashReader) Read(p []byte) (int, error) {
	n, err := r.Reader.Read(p)
	if n > 0 {
		r.attempt.bytes.Add(int64(n))
	}
	return n, err
}

func trackHashReader(ctx context.Context, phase HashPhase, total int64, r io.Reader) (io.Reader, func()) {
	start, _ := ctx.Value(hashKey{}).(startHashFunc)
	if start == nil {
		return r, func() {}
	}
	att, finish := start(phase, total)
	if att == nil {
		return r, func() {}
	}
	return hashReader{Reader: r, attempt: att}, finish
}

type hashWindow struct {
	current    *hashAttempt
	estimator  *metrics.SpeedEstimator
	lastBytes  int64
	lastChange time.Time
	latest     *HashProgress
}

func (w *hashWindow) start(now func() time.Time, phase HashPhase, total int64) *hashAttempt {
	att := &hashAttempt{phase: phase, total: total}
	*w = hashWindow{
		current:    att,
		estimator:  metrics.NewSpeedEstimator(10*time.Second, now),
		lastChange: now(),
		latest: &HashProgress{
			Phase:      phase,
			TotalBytes: total,
		},
	}
	w.estimator.Record(0)
	return att
}

func (w *hashWindow) sample(now time.Time) *HashProgress {
	att := w.current
	if att == nil || att.finished.Load() || w.estimator == nil {
		w.latest = nil
		return nil
	}
	processed := min(att.total, att.bytes.Load())
	if processed > w.lastBytes {
		w.lastChange = now
	} else if now.Sub(w.lastChange) >= stallInterval {
		w.estimator.Reset()
	}
	w.lastBytes = processed
	w.estimator.Record(processed)
	p := &HashProgress{
		Phase:          att.phase,
		ProcessedBytes: processed,
		TotalBytes:     att.total,
		BytesPerSec:    w.estimator.StableRate(),
	}
	w.latest = p
	return p
}

func (m *Manager) beginHash(r *execution, phase HashPhase, total int64) (*hashAttempt, func()) {
	if m.hashSem != nil {
		select {
		case m.hashSem <- struct{}{}:
		case <-r.ctx.Done():
			return nil, func() {}
		}
	}
	releasePermit := func() {
		if m.hashSem != nil {
			<-m.hashSem
		}
	}
	m.mu.Lock()
	j := m.jobs[r.id]
	if !m.isCurrentActiveLocked(r) || r.ctx.Err() != nil || j == nil || (j.State != StatePreparing && j.State != StateVerifying) {
		m.mu.Unlock()
		releasePermit()
		return nil, func() {}
	}
	att := r.hash.start(m.now, phase, total)
	m.scheduleLocked(r)
	m.mu.Unlock()
	var once sync.Once
	return att, func() {
		once.Do(func() {
			att.finished.Store(true)
			m.mu.Lock()
			if m.isCurrentActiveLocked(r) && r.hash.current == att {
				r.hash = hashWindow{}
			}
			m.mu.Unlock()
			releasePermit()
		})
	}
}
