package transfer

import (
	"context"
	"errors"
	"sync"
	"time"
)

// RunnerFunc executes a single transfer job and reports confirmed byte progress.
type RunnerFunc func(ctx context.Context, job *Job, onProgress func(confirmedBytes int64)) error

// TelemetrySnapshot is a coalesced job progress event published at ~4 Hz.
type TelemetrySnapshot struct {
	JobID          JobID     `json:"jobId"`
	State          State     `json:"state"`
	ConfirmedBytes int64     `json:"confirmedBytes"`
	TotalBytes     int64     `json:"totalBytes"`
	Timestamp      time.Time `json:"timestamp"`
}

// Manager coordinates a FIFO queue with a single active worker and throttled snapshots.
type Manager struct {
	mu           sync.Mutex
	jobs         map[JobID]*Job
	queue        []JobID
	activeID     JobID
	activeCancel context.CancelFunc
	activeDone   chan struct{}
	runner       RunnerFunc
	onSnapshot   func(TelemetrySnapshot)
	emitInterval time.Duration
	lastEmit     time.Time
	now          func() time.Time

	notifyCh chan struct{}
	stopCh   chan struct{}
	wg       sync.WaitGroup
}

// NewManager creates and starts a single-worker transfer Manager.
func NewManager(runner RunnerFunc, onSnapshot func(TelemetrySnapshot)) *Manager {
	m := &Manager{
		jobs:         make(map[JobID]*Job),
		runner:       runner,
		onSnapshot:   onSnapshot,
		emitInterval: 250 * time.Millisecond, // ~4 Hz
		now:          time.Now,
		notifyCh:     make(chan struct{}, 1),
		stopCh:       make(chan struct{}),
	}
	m.wg.Add(1)
	go m.workerLoop()
	return m
}

// Enqueue adds a job to the FIFO queue.
func (m *Manager) Enqueue(job *Job) error {
	if job == nil || job.ID == "" {
		return errors.New("job and job.ID must not be empty")
	}
	m.mu.Lock()
	cp := *job
	if cp.State == "" {
		cp.State = StateQueued
	}
	m.jobs[cp.ID] = &cp
	m.queue = append(m.queue, cp.ID)
	m.mu.Unlock()

	m.emitSnapshot(cp.ID, cp.State, cp.ConfirmedOffset, cp.TotalBytes, true)
	m.signal()
	return nil
}

// Pause requests pausing an active or queued job.
func (m *Manager) Pause(_ context.Context, id JobID) error {
	m.mu.Lock()
	j, ok := m.jobs[id]
	if !ok {
		m.mu.Unlock()
		return errors.New("job not found")
	}
	if IsTerminal(j.State) || j.State == StatePaused {
		m.mu.Unlock()
		return nil
	}
	if m.activeID == id && m.activeCancel != nil {
		j.State = StatePausing
		cancel := m.activeCancel
		m.mu.Unlock()
		cancel()
		m.emitSnapshot(id, StatePausing, j.ConfirmedOffset, j.TotalBytes, true)
		return nil
	}
	j.State = StatePaused
	m.mu.Unlock()
	m.emitSnapshot(id, StatePaused, j.ConfirmedOffset, j.TotalBytes, true)
	return nil
}

// Resume re-queues a Paused or FailedRecoverable job.
func (m *Manager) Resume(_ context.Context, id JobID) error {
	m.mu.Lock()
	j, ok := m.jobs[id]
	if !ok {
		m.mu.Unlock()
		return errors.New("job not found")
	}
	if j.State != StatePaused && j.State != StateFailedRecoverable && j.State != StateActionRequired {
		m.mu.Unlock()
		return ErrInvalidTransition
	}
	j.State = StateQueued
	m.queue = append(m.queue, id)
	m.mu.Unlock()

	m.emitSnapshot(id, StateQueued, j.ConfirmedOffset, j.TotalBytes, true)
	m.signal()
	return nil
}

// Cancel cancels an active, paused, or queued job.
func (m *Manager) Cancel(_ context.Context, id JobID) error {
	m.mu.Lock()
	j, ok := m.jobs[id]
	if !ok {
		m.mu.Unlock()
		return errors.New("job not found")
	}
	if IsTerminal(j.State) {
		m.mu.Unlock()
		return nil
	}
	if m.activeID == id && m.activeCancel != nil {
		j.State = StateCancelling
		cancel := m.activeCancel
		m.mu.Unlock()
		cancel()
		m.emitSnapshot(id, StateCancelling, j.ConfirmedOffset, j.TotalBytes, true)
		return nil
	}
	j.State = StateCancelled
	m.mu.Unlock()
	m.emitSnapshot(id, StateCancelled, j.ConfirmedOffset, j.TotalBytes, true)
	return nil
}

// CancelAndWait cancels the job (if present in memory) and waits for any active worker to exit.
func (m *Manager) CancelAndWait(ctx context.Context, id JobID) error {
	m.mu.Lock()
	var doneCh chan struct{}
	if m.activeID == id && m.activeCancel != nil {
		if j, ok := m.jobs[id]; ok {
			j.State = StateCancelling
		}
		cancel := m.activeCancel
		doneCh = m.activeDone
		m.mu.Unlock()
		cancel()
		if doneCh != nil {
			select {
			case <-doneCh:
			case <-ctx.Done():
				return ctx.Err()
			}
		}
		return nil
	}
	if j, ok := m.jobs[id]; ok && !IsTerminal(j.State) {
		j.State = StateCancelled
	}
	m.mu.Unlock()
	return nil
}

// Remove deletes a job from the in-memory queue/map after cancelling it if active.
func (m *Manager) Remove(ctx context.Context, id JobID) error {
	if err := m.CancelAndWait(ctx, id); err != nil {
		return err
	}
	m.mu.Lock()
	delete(m.jobs, id)
	m.mu.Unlock()
	return nil
}

// GetJob returns a copy of the job state.
func (m *Manager) GetJob(id JobID) (*Job, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	j, ok := m.jobs[id]
	if !ok {
		return nil, false
	}
	cp := *j
	return &cp, true
}

// Shutdown cancels any active job and waits for the worker goroutine to exit.
func (m *Manager) Shutdown() {
	close(m.stopCh)
	m.mu.Lock()
	if m.activeCancel != nil {
		m.activeCancel()
	}
	m.mu.Unlock()
	m.wg.Wait()
}

func (m *Manager) signal() {
	select {
	case m.notifyCh <- struct{}{}:
	default:
	}
}

func (m *Manager) workerLoop() {
	defer m.wg.Done()
	for {
		select {
		case <-m.stopCh:
			return
		case <-m.notifyCh:
			for {
				job := m.dequeueNext()
				if job == nil {
					break
				}
				m.runOne(job)
			}
		}
	}
}

func (m *Manager) dequeueNext() *Job {
	m.mu.Lock()
	defer m.mu.Unlock()
	for len(m.queue) > 0 {
		id := m.queue[0]
		m.queue = m.queue[1:]
		j, ok := m.jobs[id]
		if !ok || j.State != StateQueued {
			continue
		}
		j.State = StateTransferring
		cp := *j
		return &cp
	}
	return nil
}

func (m *Manager) runOne(job *Job) {
	ctx, cancel := context.WithCancel(context.Background())
	doneCh := make(chan struct{})
	m.mu.Lock()
	m.activeID = job.ID
	m.activeCancel = cancel
	m.activeDone = doneCh
	m.mu.Unlock()

	m.emitSnapshot(job.ID, StateTransferring, job.ConfirmedOffset, job.TotalBytes, true)

	err := m.runner(ctx, job, func(confirmed int64) {
		m.mu.Lock()
		if cur, ok := m.jobs[job.ID]; ok {
			cur.ConfirmedOffset = confirmed
		}
		m.mu.Unlock()
		m.emitSnapshot(job.ID, StateTransferring, confirmed, job.TotalBytes, false)
	})

	cancel()
	m.mu.Lock()
	m.activeID = ""
	m.activeCancel = nil
	m.activeDone = nil
	close(doneCh)
	if cur, ok := m.jobs[job.ID]; ok {
		switch {
		case cur.State == StatePausing:
			cur.State = StatePaused
		case cur.State == StateCancelling:
			cur.State = StateCancelled
		case err != nil:
			cur.State = StateFailedRecoverable
			cur.SanitizedError = err.Error()
		default:
			cur.State = StateCompleted
			cur.ConfirmedOffset = cur.TotalBytes
		}
		finalState := cur.State
		finalOff := cur.ConfirmedOffset
		total := cur.TotalBytes
		m.mu.Unlock()
		m.emitSnapshot(job.ID, finalState, finalOff, total, true)
		return
	}
	m.mu.Unlock()
}

func (m *Manager) emitSnapshot(id JobID, state State, confirmed, total int64, force bool) {
	if m.onSnapshot == nil {
		return
	}
	now := m.now()
	m.mu.Lock()
	if !force && now.Sub(m.lastEmit) < m.emitInterval {
		m.mu.Unlock()
		return
	}
	m.lastEmit = now
	m.mu.Unlock()

	m.onSnapshot(TelemetrySnapshot{
		JobID:          id,
		State:          state,
		ConfirmedBytes: confirmed,
		TotalBytes:     total,
		Timestamp:      now,
	})
}
