package transfer

import (
	"context"
	"errors"
	"slices"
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

// LifecycleStore keeps protocol checkpoints independent of scheduling.
type LifecycleStore interface {
	GetJob(context.Context, JobID) (*Job, error)
	UpdateJobState(context.Context, JobID, State, string, string) error
}

var ErrRecoveryRequired = errors.New("transfer state unavailable; recovery required")

type execution struct {
	ctx    context.Context
	cancel context.CancelFunc
	done   chan struct{}
	id     JobID
	result State
	err    error
}

// Manager serializes lifecycle decisions with dispatch. Never wait for a
// worker under mu. Each execution has its own cancellation and completion.
type Manager struct {
	mu           sync.Mutex
	jobs         map[JobID]*Job
	queue        []JobID
	active       *execution
	store        LifecycleStore
	validate     func(context.Context, string) error
	stopped      bool
	runner       RunnerFunc
	onSnapshot   func(TelemetrySnapshot)
	emitInterval time.Duration
	lastEmit     time.Time
	now          func() time.Time
	notifyCh     chan struct{}
	stopCh       chan struct{}
	wg           sync.WaitGroup
}

func NewManager(runner RunnerFunc, sink func(TelemetrySnapshot)) *Manager {
	return NewPersistentManager(nil, nil, runner, sink)
}

func NewPersistentManager(store LifecycleStore, validate func(context.Context, string) error, runner RunnerFunc, sink func(TelemetrySnapshot)) *Manager {
	m := &Manager{
		jobs:         make(map[JobID]*Job),
		store:        store,
		validate:     validate,
		runner:       runner,
		onSnapshot:   sink,
		emitInterval: 250 * time.Millisecond,
		now:          time.Now,
		notifyCh:     make(chan struct{}, 1),
		stopCh:       make(chan struct{}),
	}
	m.wg.Add(1)
	go m.workerLoop()
	return m
}

func (m *Manager) publish(j Job) {
	m.emitSnapshot(j.ID, j.State, j.ConfirmedOffset, j.TotalBytes, true)
}

func (m *Manager) Enqueue(job *Job) error {
	if job == nil || job.ID == "" {
		return errors.New("missing job ID")
	}
	j := *job
	if j.State == "" {
		j.State = StateQueued
	}
	m.mu.Lock()
	if m.stopped || m.jobs[j.ID] != nil || j.State != StateQueued {
		m.mu.Unlock()
		return ErrInvalidTransition
	}
	cp := j
	m.jobs[j.ID] = &cp
	m.queue = append(m.queue, j.ID)
	m.mu.Unlock()
	m.publish(j)
	m.signal()
	return nil
}

// Refresh offsets at command boundaries, even when progress events are throttled.
func (m *Manager) loadLocked(ctx context.Context, id JobID) (*Job, error) {
	if m.store != nil {
		j, err := m.store.GetJob(ctx, id)
		if err != nil {
			return nil, errors.Join(ErrRecoveryRequired, err)
		}
		m.jobs[id] = j
	}
	j := m.jobs[id]
	if j == nil {
		return nil, errors.New("job not found")
	}
	return j, nil
}

func (m *Manager) setLocked(ctx context.Context, j *Job, to State, category, message string) error {
	if m.store != nil {
		if err := m.store.UpdateJobState(ctx, j.ID, to, category, message); err != nil {
			return errors.Join(ErrRecoveryRequired, err)
		}
	}
	j.State, j.ErrorCategory, j.SanitizedError = to, category, message
	return nil
}

// Transition is the only worker lifecycle write path in the application.
// The runner receives the exact context created for this execution.
func (m *Manager) Transition(ctx context.Context, id JobID, to State, category, message string) error {
	m.mu.Lock()
	var event *Job
	defer func() {
		m.mu.Unlock()
		if event != nil {
			m.publish(*event)
		}
	}()
	r := m.active
	if r == nil || r.id != id || r.ctx != ctx || ctx.Err() != nil {
		return context.Canceled
	}
	if r.err != nil {
		return r.err
	}
	j := m.jobs[id]
	if j.State == StatePausing || j.State == StateCancelling {
		return context.Canceled
	}
	r.err = m.setLocked(ctx, j, to, category, message)
	if r.err == nil && to == StateTransferring {
		cp := *j
		event = &cp
	}
	return r.err
}

func (m *Manager) Resume(ctx context.Context, id JobID) error {
	m.mu.Lock()
	if m.stopped || m.active != nil && m.active.id == id {
		m.mu.Unlock()
		return ErrInvalidTransition
	}
	j, err := m.loadLocked(ctx, id)
	if err != nil {
		m.mu.Unlock()
		return err
	}
	accountAction := j.State == StateActionRequired && j.ErrorCategory == "account_mismatch" && m.validate != nil
	if j.State != StatePaused && j.State != StateFailedRecoverable && !accountAction {
		m.mu.Unlock()
		return ErrInvalidTransition
	}
	if m.validate != nil {
		if err = m.validate(ctx, j.AccountID); err != nil {
			m.mu.Unlock()
			return errors.New("sign in to the job account before resuming")
		}
	}
	if err = m.setLocked(ctx, j, StateQueued, "", ""); err != nil {
		m.mu.Unlock()
		return err
	}
	m.queue = append(m.queue, id)
	cp := *j
	m.mu.Unlock()
	m.publish(cp)
	m.signal()
	return nil
}

func (m *Manager) Pause(ctx context.Context, id JobID) error {
	return m.interrupt(ctx, id, StatePausing)
}

func (m *Manager) Cancel(ctx context.Context, id JobID) error {
	return m.interrupt(ctx, id, StateCancelling)
}

func (m *Manager) CancelAndWait(ctx context.Context, id JobID) error { return m.Cancel(ctx, id) }

func (m *Manager) interrupt(ctx context.Context, id JobID, target State) error {
	m.mu.Lock()
	j, err := m.loadLocked(ctx, id)
	if err != nil {
		m.mu.Unlock()
		return err
	}
	final := StatePaused
	if target == StateCancelling {
		final = StateCancelled
	}
	if j.State == final || target == StateCancelling && j.State == StateCompleted {
		m.mu.Unlock()
		return nil
	}
	if j.State != target {
		if !CanTransition(j.State, target) {
			m.mu.Unlock()
			return ErrInvalidTransition
		}
		if err = m.setLocked(ctx, j, target, "", ""); err != nil {
			m.mu.Unlock()
			return err
		}
	}
	r := m.active
	if r == nil || r.id != id {
		m.queue = slices.DeleteFunc(m.queue, func(q JobID) bool { return q == id })
		err = m.setLocked(ctx, j, final, "", "")
		cp := *j
		m.mu.Unlock()
		m.publish(cp)
		return err
	}
	cp := *j
	m.mu.Unlock()
	m.publish(cp)
	r.cancel()
	select {
	case <-r.done:
		if r.err != nil {
			return r.err
		}
		if r.result != final {
			return ErrInvalidTransition
		}
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (m *Manager) Remove(ctx context.Context, id JobID) error {
	if err := m.CancelAndWait(ctx, id); err != nil {
		return err
	}
	m.mu.Lock()
	delete(m.jobs, id)
	m.mu.Unlock()
	return nil
}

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

func (m *Manager) Shutdown() {
	m.mu.Lock()
	if !m.stopped {
		m.stopped = true
		close(m.stopCh)
	}
	r := m.active
	m.mu.Unlock()
	if r != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if err := m.Pause(ctx, r.id); err != nil {
			r.cancel()
		}
	}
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
				m.mu.Lock()
				if m.stopped || len(m.queue) == 0 {
					m.mu.Unlock()
					break
				}
				id := m.queue[0]
				m.queue = m.queue[1:]
				j := m.jobs[id]
				if j == nil || j.State != StateQueued {
					m.mu.Unlock()
					continue
				}
				ctx, cancel := context.WithCancel(context.Background())
				r := &execution{ctx: ctx, cancel: cancel, done: make(chan struct{}), id: id}
				m.active = r
				if m.store == nil {
					j.State = StateTransferring
				}
				cp := *j
				m.mu.Unlock()
				m.runOne(r, cp)
			}
		}
	}
}

func (m *Manager) runOne(r *execution, job Job) {
	if m.store == nil {
		m.publish(job)
	}
	err := m.runner(r.ctx, &job, func(n int64) {
		m.mu.Lock()
		j := m.jobs[r.id]
		if m.active != r || j == nil || j.State != StateTransferring {
			m.mu.Unlock()
			return
		}
		j.ConfirmedOffset = n
		m.mu.Unlock()
		m.emitSnapshot(r.id, StateTransferring, n, job.TotalBytes, false)
	})
	r.cancel()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	m.mu.Lock()
	j, readErr := m.loadLocked(ctx, r.id)
	if readErr != nil {
		r.err = readErr
		j = m.jobs[r.id]
	} else {
		switch j.State {
		case StatePausing:
			r.err = m.setLocked(ctx, j, StatePaused, "", "")
		case StateCancelling:
			r.err = m.setLocked(ctx, j, StateCancelled, "", "")
		case StateCompleted, StateCancelled, StateFailedRecoverable, StateActionRequired:
		// Preserve the engine's committed outcome and sanitized reason.
		default:
			if m.store == nil && err == nil {
				j.State = StateCompleted
				j.ConfirmedOffset = j.TotalBytes
			} else {
				category, message := "transfer_error", "transfer failed"
				if r.err != nil || err == nil || errors.Is(err, ErrRecoveryRequired) {
					category, message = "recovery_required", ErrRecoveryRequired.Error()
				}
				if failure := m.setLocked(ctx, j, StateFailedRecoverable, category, message); failure != nil {
					r.err = failure
				}
			}
		}
	}
	cp := *j
	r.result = cp.State
	m.active = nil
	close(r.done)
	m.mu.Unlock()
	m.publish(cp)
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
