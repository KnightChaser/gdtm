package transfer

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sort"
	"sync"
	"time"
)

// RunnerFunc executes a single transfer job and reports confirmed byte progress.
type RunnerFunc func(ctx context.Context, job *Job, onProgress func(confirmedBytes int64)) error

// TelemetrySnapshot is a coalesced job progress event published at ~4 Hz.
type TelemetrySnapshot struct {
	Activity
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

// ErrJobNotFound is returned when a requested job ID does not exist in storage or memory.
var ErrJobNotFound = errors.New("record not found")

// ErrManagerBusy is returned when an enqueue races a PauseAll barrier.
var ErrManagerBusy = errors.New("transfer queue is busy pausing; retry shortly")

type execution struct {
	live     activityWindow
	hash     hashWindow
	ctx      context.Context
	cancel   context.CancelFunc
	done      chan struct{}
	id         JobID
	gen        uint64
	exclusive  bool
	finalizing bool
	sizeBytes  int64
	result    State
	lastEmit time.Time
	timer    *time.Timer
	err      error
}

// QueueDrainSummary is a frozen snapshot of a single busy queue generation
// emitted once when all runnable work and open batch producers have drained.
type QueueDrainSummary struct {
	Generation      uint64
	Completed       int
	Failed          int
	Paused          int
	Cancelled       int
	AdmissionFailed int
}

// AllSucceeded reports whether at least one job completed in this generation
// and no jobs in the generation failed, paused, were cancelled, or failed batch admission.
func (s QueueDrainSummary) AllSucceeded() bool {
	return s.Completed > 0 && s.Failed == 0 && s.Paused == 0 && s.Cancelled == 0 && s.AdmissionFailed == 0
}

type deliveryItem struct {
	snap  *TelemetrySnapshot
	drain *QueueDrainSummary
}

// Manager serializes lifecycle decisions with dispatch. Never wait for a
// worker under mu. Each execution has its own cancellation and completion.
type Manager struct {
	mu           sync.Mutex
	jobs         map[JobID]*Job
	queue        []JobID
	active       map[JobID]*execution
	nextGen      uint64
	store        LifecycleStore
	validate     func(context.Context, string) error
	stopped          bool
	barrier          bool
	maxConcurrent    int
	parallelMaxBytes int64
	hashSem          chan struct{}
	runner           RunnerFunc
	onSnapshot     func(TelemetrySnapshot)
	onTerminal     func(Job)
	onQueueDrain   func(QueueDrainSummary)
	emitInterval   time.Duration
	deliveries     []deliveryItem
	delivering     bool
	queueGen                 uint64
	queueBusy                bool
	batchProducers           int
	pendingAdmissionFailures int
	genSummary               QueueDrainSummary
	timers         sync.WaitGroup
	workers      sync.WaitGroup
	publishers   sync.WaitGroup
	shutdown     sync.Once
	now          func() time.Time
	notifyCh     chan struct{}
	stopCh       chan struct{}
	wg           sync.WaitGroup
	onBeforeRun  func(id JobID, gen uint64)
	admissionErr error
}

// AdmissionError returns the last storage error that halted automatic dispatch, if any.
func (m *Manager) AdmissionError() error {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.admissionErr
}

func NewManager(runner RunnerFunc, sink func(TelemetrySnapshot)) *Manager {
	return NewPersistentManager(nil, nil, runner, sink)
}

func NewPersistentManager(store LifecycleStore, validate func(context.Context, string) error, runner RunnerFunc, sink func(TelemetrySnapshot)) *Manager {
	m := &Manager{
		jobs:             make(map[JobID]*Job),
		active:           make(map[JobID]*execution),
		maxConcurrent:    1,
		parallelMaxBytes: 4 << 20,
		hashSem:          make(chan struct{}, 2),
		store:            store,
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

func (m *Manager) Enqueue(job *Job) error {
	return m.EnqueueWithCommit(job, nil)
}

// EnqueueWithCommit admits the job and commits its initial checkpoint under
// the dispatch lock. Shutdown cannot strand a rejected job in the database.
func (m *Manager) EnqueueWithCommit(job *Job, commit func() error) error {
	if job == nil || job.ID == "" {
		return errors.New("missing job ID")
	}
	j := *job
	if j.State == "" {
		j.State = StateQueued
	}
	m.mu.Lock()
	if m.barrier {
		m.mu.Unlock()
		return ErrManagerBusy
	}
	if m.stopped || m.jobs[j.ID] != nil || j.State != StateQueued {
		m.mu.Unlock()
		return ErrInvalidTransition
	}
	if commit != nil {
		if err := commit(); err != nil {
			m.mu.Unlock()
			return err
		}
	}
	cp := j
	m.jobs[j.ID] = &cp
	m.ensureBusyLocked()
	m.queue = append(m.queue, j.ID)
	m.snapshotLocked(&cp)
	m.unlockAndDeliver()
	m.signal()
	return nil
}

// Refresh offsets at command boundaries, even when progress events are throttled.
func (m *Manager) loadLocked(ctx context.Context, id JobID) (*Job, error) {
	if m.store != nil {
		j, err := m.store.GetJob(ctx, id)
		if err != nil {
			if errors.Is(err, ErrJobNotFound) {
				return nil, ErrJobNotFound
			}
			return nil, errors.Join(ErrRecoveryRequired, err)
		}
		m.jobs[id] = j
	}
	j := m.jobs[id]
	if j == nil {
		return nil, ErrJobNotFound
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

// SetOnTerminal registers a lifecycle callback invoked outside Manager.mu
// whenever a job commits a terminal state (Completed or Cancelled) after any writer has stopped.
func (m *Manager) SetOnTerminal(fn func(Job)) {
	m.mu.Lock()
	m.onTerminal = fn
	m.mu.Unlock()
}

// SetOnQueueDrain registers a callback invoked outside Manager.mu in FIFO order
// once per busy queue generation when all runnable work and batch producers drain.
func (m *Manager) SetOnQueueDrain(fn func(QueueDrainSummary)) {
	m.mu.Lock()
	m.onQueueDrain = fn
	m.mu.Unlock()
}

// BeginBatchProducer keeps the current queue generation open until the returned
// release function is called, preventing premature drain notifications during
// gaps between batch item enqueues.
func (m *Manager) BeginBatchProducer() func() {
	m.mu.Lock()
	m.batchProducers++
	m.mu.Unlock()
	var once sync.Once
	return func() {
		once.Do(func() {
			m.mu.Lock()
			if m.batchProducers > 0 {
				m.batchProducers--
			}
			if m.batchProducers == 0 && !m.queueBusy {
				// All-rejected batch must never attach its failures to a future generation.
				m.pendingAdmissionFailures = 0
			}
			m.maybeFinishGenerationLocked()
			m.unlockAndDeliver()
		})
	}
}

// ActiveBatchProducers returns the number of currently open batch producers.
func (m *Manager) ActiveBatchProducers() int {
	m.mu.Lock()
	n := m.batchProducers
	m.mu.Unlock()
	return n
}

// RecordBatchAdmissionFailure records count rejected items within an open batch producer
// so a partially admitted batch never emits an unqualified all-transfers-completed notice.
func (m *Manager) RecordBatchAdmissionFailure(count int) {
	if count <= 0 {
		return
	}
	m.mu.Lock()
	if m.queueBusy {
		m.genSummary.AdmissionFailed += count
	} else if m.batchProducers > 0 {
		m.pendingAdmissionFailures += count
	}
	m.mu.Unlock()
}

func (m *Manager) ensureBusyLocked() {
	if !m.queueBusy {
		m.queueGen++
		m.queueBusy = true
		m.genSummary = QueueDrainSummary{
			Generation:      m.queueGen,
			AdmissionFailed: m.pendingAdmissionFailures,
		}
		m.pendingAdmissionFailures = 0
	}
}

func (m *Manager) recordOutcomeLocked(state State) {
	if !m.queueBusy {
		return
	}
	switch state {
	case StateCompleted:
		m.genSummary.Completed++
	case StatePaused:
		m.genSummary.Paused++
	case StateCancelled:
		m.genSummary.Cancelled++
	default:
		m.genSummary.Failed++
	}
}

func (m *Manager) maybeFinishGenerationLocked() {
	if !m.queueBusy || m.stopped {
		return
	}
	if len(m.active) > 0 || len(m.queue) > 0 || m.batchProducers > 0 {
		return
	}
	summary := m.genSummary
	m.queueBusy = false
	m.genSummary = QueueDrainSummary{}
	if m.onQueueDrain != nil {
		m.deliveries = append(m.deliveries, deliveryItem{drain: &summary})
	}
}

// SetConcurrency updates the combined small-file concurrency limit and threshold.
func (m *Manager) SetConcurrency(maxFiles int, maxParallelBytes int64) {
	if maxFiles < 1 {
		maxFiles = 1
	} else if maxFiles > 16 {
		maxFiles = 16
	}
	if maxParallelBytes < 0 {
		maxParallelBytes = 0
	}
	m.mu.Lock()
	m.maxConcurrent = maxFiles
	m.parallelMaxBytes = maxParallelBytes
	m.mu.Unlock()
	m.signal()
}

func (m *Manager) isCurrentActiveLocked(r *execution) bool {
	if r == nil {
		return false
	}
	cur := m.active[r.id]
	return cur != nil && cur == r && cur.gen == r.gen
}

// BeginFinalization marks the cancellation cutoff for id. Before this cutoff,
// Pause/Cancel/Shutdown abort before publication; after it, finalization completes
// and commits through a manager-owned bounded context.
func (m *Manager) BeginFinalization(ctx context.Context, id JobID) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	r := m.active[id]
	if m.stopped || r == nil || r.ctx != ctx || ctx.Err() != nil {
		return context.Canceled
	}
	if r.err != nil {
		return r.err
	}
	j := m.jobs[id]
	if j == nil || j.State == StatePausing || j.State == StateCancelling {
		return context.Canceled
	}
	r.finalizing = true
	return nil
}

// CompleteFinalization persists StateCompleted using a bounded context owned by Manager
// so a concurrent Shutdown or late Cancel cannot turn a published file into Cancelled.
func (m *Manager) CompleteFinalization(id JobID) error {
	m.mu.Lock()
	defer m.unlockAndDeliver()
	r := m.active[id]
	if r == nil || !r.finalizing {
		return ErrInvalidTransition
	}
	j := m.jobs[id]
	if j == nil {
		return ErrJobNotFound
	}
	finCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := m.setLocked(finCtx, j, StateCompleted, "", ""); err != nil {
		r.err = errors.Join(ErrRecoveryRequired, err)
		return r.err
	}
	m.stopTimerLocked(r)
	return nil
}

// AbortFinalization persists a post-cutoff ActionRequired or failure outcome using a
// manager-owned bounded context so a finalization conflict is durably recorded even if
// the worker context was concurrently cancelled after BeginFinalization.
func (m *Manager) AbortFinalization(id JobID, to State, category, message string) error {
	m.mu.Lock()
	defer m.unlockAndDeliver()
	r := m.active[id]
	if r == nil || !r.finalizing {
		return ErrInvalidTransition
	}
	j := m.jobs[id]
	if j == nil {
		return ErrJobNotFound
	}
	finCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := m.setLocked(finCtx, j, to, category, message); err != nil {
		r.err = errors.Join(ErrRecoveryRequired, err)
		return r.err
	}
	m.stopTimerLocked(r)
	return nil
}

// Transition is the only worker lifecycle write path in the application.
// The runner receives the exact context created for this execution.
func (m *Manager) Transition(ctx context.Context, id JobID, to State, category, message string) error {
	m.mu.Lock()
	defer m.unlockAndDeliver()
	r := m.active[id]
	if m.stopped || r == nil || r.ctx != ctx || ctx.Err() != nil {
		return context.Canceled
	}
	if r.err != nil {
		return r.err
	}
	j := m.jobs[id]
	if j.State == StatePausing || j.State == StateCancelling {
		return context.Canceled
	}
	if to == StatePreparing && j.State == StatePreparing && category == "" && message == "" {
		return nil
	}
	r.err = m.setLocked(ctx, j, to, category, message)
	// Final outcomes are published after runOne has joined the writer and
	// reloaded its durable offset. Intermediate states flush immediately.
	if r.err == nil {
		if to == StatePreparing || to == StateTransferring || to == StateVerifying || to == StateRetryWaiting {
			m.snapshotLocked(j)
		} else {
			m.stopTimerLocked(r)
		}
	}
	return r.err
}

func (m *Manager) Resume(ctx context.Context, id JobID) error {
	return m.enqueueExisting(ctx, id, "")
}

func (m *Manager) RestartExpiredUpload(ctx context.Context, id JobID) error {
	return m.enqueueExisting(ctx, id, restartApproved)
}

func (m *Manager) AcknowledgeUnverified(ctx context.Context, id JobID) error {
	return m.enqueueExisting(ctx, id, acceptUnverified)
}

// ActionFlags describes which lifecycle commands are valid for a job's current state.
type ActionFlags struct {
	Pause            bool
	Resume           bool
	Retry            bool
	Restart          bool
	AcceptUnverified bool
}

// AllowedActions computes valid lifecycle commands for j as the single source of truth.
func AllowedActions(j *Job, hasValidator bool) ActionFlags {
	if j == nil {
		return ActionFlags{}
	}
	pause := j.State == StateQueued || j.State == StatePreparing || j.State == StateTransferring || j.State == StateRetryWaiting || j.State == StateVerifying
	retry := false
	if j.State == StateActionRequired && hasValidator {
		switch j.ErrorCategory {
		case CategoryAccountMismatch, CategoryAuthRequired, CategoryPermission, CategoryQuota:
			retry = true
		}
	}
	resume := j.State == StatePaused || j.State == StateFailedRecoverable || retry
	restart := (j.Direction == DirectionUpload && j.State == StateActionRequired && j.ErrorCategory == CategorySessionExpired) ||
		(j.Direction == DirectionDownload && j.State == StateActionRequired && j.ErrorCategory == "local_corrupt")
	accept := j.State == StateActionRequired && j.ErrorCategory == CategoryChecksumMissing &&
		j.VerificationResult == "no_remote_checksum" && j.SourceChecksum != "" && j.ConfirmedOffset == j.TotalBytes
	return ActionFlags{
		Pause:            pause,
		Resume:           resume,
		Retry:            retry,
		Restart:          restart,
		AcceptUnverified: accept,
	}
}

func (m *Manager) enqueueExisting(ctx context.Context, id JobID, category string) error {
	m.mu.Lock()
	if m.barrier {
		m.mu.Unlock()
		return ErrManagerBusy
	}
	if m.stopped || m.active[id] != nil {
		m.mu.Unlock()
		return ErrInvalidTransition
	}
	j, err := m.loadLocked(ctx, id)
	if err != nil {
		m.mu.Unlock()
		return err
	}
	flags := AllowedActions(j, m.validate != nil)
	allowed := flags.Resume
	if category == restartApproved {
		allowed = flags.Restart
	} else if category == acceptUnverified {
		allowed = flags.AcceptUnverified
	}
	if !allowed {
		m.mu.Unlock()
		return ErrInvalidTransition
	}
	if m.validate != nil {
		if err = m.validate(ctx, j.AccountID); err != nil {
			m.mu.Unlock()
			return errors.New("sign in to the job account before resuming")
		}
	}
	if err = m.setLocked(ctx, j, StateQueued, category, ""); err != nil {
		m.mu.Unlock()
		return err
	}
	m.ensureBusyLocked()
	m.queue = append(m.queue, id)
	m.snapshotLocked(j)
	m.unlockAndDeliver()
	m.signal()
	return nil
}

func (m *Manager) Pause(ctx context.Context, id JobID) error {
	return m.interrupt(ctx, id, StatePausing)
}

func (m *Manager) Cancel(ctx context.Context, id JobID) error {
	return m.interrupt(ctx, id, StateCancelling)
}

func (m *Manager) interrupt(ctx context.Context, id JobID, target State) error {
	m.mu.Lock()
	if m.stopped {
		m.mu.Unlock()
		return ErrInvalidTransition
	}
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
	r := m.active[id]
	if r != nil && r.finalizing {
		// Past cancellation cutoff: let finalization finish and report the committed outcome.
		m.mu.Unlock()
		select {
		case <-r.done:
			if r.err != nil {
				return r.err
			}
			if target == StateCancelling && r.result == StateCompleted {
				return nil
			}
			if r.result != final {
				return ErrInvalidTransition
			}
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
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
	if r == nil {
		wasQueued := slices.Contains(m.queue, id)
		m.queue = slices.DeleteFunc(m.queue, func(q JobID) bool { return q == id })
		err = m.setLocked(ctx, j, final, "", "")
		if err == nil && wasQueued {
			m.recordOutcomeLocked(final)
			m.maybeFinishGenerationLocked()
		}
		m.snapshotLocked(j)
		termFn := m.onTerminal
		cp := *j
		m.unlockAndDeliver()
		if err == nil && IsTerminal(final) && termFn != nil {
			termFn(cp)
		}
		return err
	}
	m.snapshotLocked(j)
	m.unlockAndDeliver()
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
	return m.RemoveWithCommit(ctx, id, nil)
}

// A completed checkpoint can precede the runner's return. Join that run
// before deleting its state, without waiting for the notification sink.
func (m *Manager) RemoveWithCommit(ctx context.Context, id JobID, commit func() error) error {
	if err := m.Cancel(ctx, id); err != nil {
		return err
	}
	m.mu.Lock()
	if r := m.active[id]; r != nil {
		m.mu.Unlock()
		select {
		case <-r.done:
		case <-ctx.Done():
			return ctx.Err()
		}
		m.mu.Lock()
	}
	defer m.mu.Unlock()
	j := m.jobs[id]
	if m.stopped || j == nil || !IsTerminal(j.State) {
		return ErrInvalidTransition
	}
	if commit != nil {
		if err := commit(); err != nil {
			return err
		}
	}
	delete(m.jobs, id)
	m.deliveries = slices.DeleteFunc(m.deliveries, func(d deliveryItem) bool { return d.snap != nil && d.snap.JobID == id })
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

// HasRunnable reports whether any job is currently active or queued.
func (m *Manager) HasRunnable() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.active) > 0 || len(m.queue) > 0
}

// MoveJob reorders a Queued or Paused job by delta (-1 up, +1 down) within its own state group.
// Active/in-flight and terminal/error jobs are never reordered.
func (m *Manager) MoveJob(
	ctx context.Context,
	id JobID,
	delta int,
	listPaused func() ([]JobID, error),
	swapOrder func(a, b JobID) error,
) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.barrier {
		return ErrManagerBusy
	}
	if m.stopped {
		return ErrInvalidTransition
	}
	if delta == 0 {
		return nil
	}
	if m.active[id] != nil {
		return ErrInvalidTransition
	}
	j, err := m.loadLocked(ctx, id)
	if err != nil {
		return err
	}
	step := 1
	if delta < 0 {
		step = -1
	}
	switch j.State {
	case StateQueued:
		idx := slices.Index(m.queue, id)
		if idx == -1 {
			return ErrInvalidTransition
		}
		targetIdx := idx + step
		if targetIdx < 0 || targetIdx >= len(m.queue) {
			return nil
		}
		otherID := m.queue[targetIdx]
		if m.active[otherID] != nil {
			return ErrInvalidTransition
		}
		other := m.jobs[otherID]
		if other == nil || other.State != StateQueued {
			return ErrInvalidTransition
		}
		if swapOrder != nil {
			if err := swapOrder(id, otherID); err != nil {
				return errors.Join(ErrRecoveryRequired, err)
			}
		}
		m.queue[idx], m.queue[targetIdx] = m.queue[targetIdx], m.queue[idx]
		return nil
	case StatePaused:
		if listPaused == nil {
			return ErrInvalidTransition
		}
		pausedIDs, err := listPaused()
		if err != nil {
			return errors.Join(ErrRecoveryRequired, err)
		}
		idx := slices.Index(pausedIDs, id)
		if idx == -1 {
			return ErrInvalidTransition
		}
		targetIdx := idx + step
		if targetIdx < 0 || targetIdx >= len(pausedIDs) {
			return nil
		}
		otherID := pausedIDs[targetIdx]
		if m.active[otherID] != nil {
			return ErrInvalidTransition
		}
		other, err := m.loadLocked(ctx, otherID)
		if err != nil || other.State != StatePaused {
			return ErrInvalidTransition
		}
		if swapOrder != nil {
			if err := swapOrder(id, otherID); err != nil {
				return errors.Join(ErrRecoveryRequired, err)
			}
		}
		return nil
	default:
		return ErrInvalidTransition
	}
}

// PauseAll pauses all queued jobs in a single batch and cancels active workers cleanly.
func (m *Manager) PauseAll(ctx context.Context, batchPause func([]JobID) error) error {
	m.mu.Lock()
	if m.barrier {
		m.mu.Unlock()
		return ErrManagerBusy
	}
	if m.stopped {
		m.mu.Unlock()
		return ErrInvalidTransition
	}
	m.barrier = true
	// Register PauseAll's lifetime under m.mu before releasing the lock so Shutdown()
	// can never race m.timers.Add(1) with m.timers.Wait() during caller-cancel handoff.
	m.timers.Add(1)
	releaseBarrier := func() {
		m.mu.Lock()
		m.barrier = false
		m.mu.Unlock()
		m.signal()
	}
	handedOff := false
	defer func() {
		if !handedOff {
			releaseBarrier()
			m.timers.Done()
		}
	}()

	queuedSet := make(map[JobID]bool, len(m.queue))
	queuedIDs := make([]JobID, 0, len(m.queue))
	for _, qid := range m.queue {
		if !queuedSet[qid] && m.active[qid] == nil {
			queuedSet[qid] = true
			queuedIDs = append(queuedIDs, qid)
		}
	}
	for id, j := range m.jobs {
		if j.State == StateQueued && m.active[id] == nil && !queuedSet[id] {
			queuedSet[id] = true
			queuedIDs = append(queuedIDs, id)
		}
	}
	// Commit queued changes BEFORE removing any entries from m.queue so a batch rollback
	// preserves the exact original runnable order.
	if len(queuedIDs) > 0 && batchPause != nil {
		if err := batchPause(queuedIDs); err != nil {
			m.mu.Unlock()
			return errors.Join(ErrRecoveryRequired, err)
		}
	}
	if len(queuedSet) > 0 {
		m.queue = slices.DeleteFunc(m.queue, func(qid JobID) bool { return queuedSet[qid] })
	}
	for _, id := range queuedIDs {
		if j, ok := m.jobs[id]; ok {
			j.State = StatePaused
			j.ErrorCategory = ""
			j.SanitizedError = ""
			m.recordOutcomeLocked(StatePaused)
			m.snapshotLocked(j)
		}
	}

	activeIDs := make([]JobID, 0, len(m.active))
	for id := range m.active {
		activeIDs = append(activeIDs, id)
	}
	sort.Slice(activeIDs, func(i, j int) bool { return activeIDs[i] < activeIDs[j] })

	var (
		errs       []error
		cancelRuns []*execution
		joinRuns   []*execution
	)
	for _, id := range activeIDs {
		r := m.active[id]
		if r == nil {
			continue
		}
		if r.finalizing {
			// Past cancellation cutoff: join without converting to Pausing.
			joinRuns = append(joinRuns, r)
			continue
		}
		j, err := m.loadLocked(ctx, id)
		if err != nil {
			errs = append(errs, fmt.Errorf("job %s: %w", id, err))
			continue
		}
		switch j.State {
		case StateCancelling, StateCompleted, StateCancelled, StateFailedRecoverable, StateActionRequired:
			// Never convert a concurrent Cancelling or Completed outcome into Paused;
			// still join the in-flight execution so the barrier closes coherently.
			joinRuns = append(joinRuns, r)
		case StatePausing:
			m.snapshotLocked(j)
			cancelRuns = append(cancelRuns, r)
			joinRuns = append(joinRuns, r)
		default:
			if CanTransition(j.State, StatePausing) {
				if err := m.setLocked(ctx, j, StatePausing, "", ""); err != nil {
					errs = append(errs, fmt.Errorf("job %s: %w", id, err))
					continue
				}
				m.snapshotLocked(j)
				cancelRuns = append(cancelRuns, r)
				joinRuns = append(joinRuns, r)
			}
		}
	}
	m.maybeFinishGenerationLocked()
	m.unlockAndDeliver()

	// Cancel every marked execution BEFORE joining any, so no Pausing job can be stranded.
	for _, r := range cancelRuns {
		r.cancel()
	}

	for i, r := range joinRuns {
		select {
		case <-r.done:
			if r.err != nil {
				errs = append(errs, fmt.Errorf("job %s: %w", r.id, r.err))
			}
		case <-ctx.Done():
			errs = append(errs, ctx.Err())
			remaining := append([]*execution(nil), joinRuns[i:]...)
			handedOff = true
			go func() {
				defer m.timers.Done()
				for _, rem := range remaining {
					<-rem.done
				}
				releaseBarrier()
			}()
			return errors.Join(errs...)
		}
	}
	return errors.Join(errs...)
}

// ResumeAll transitions paused jobs back to Queued in a single batch and wakes the worker.
func (m *Manager) ResumeAll(ctx context.Context, pausedIDs []JobID, batchResume func([]JobID) error) error {
	m.mu.Lock()
	if m.barrier {
		m.mu.Unlock()
		return ErrManagerBusy
	}
	if m.stopped {
		m.mu.Unlock()
		return ErrInvalidTransition
	}
	validIDs := make([]JobID, 0, len(pausedIDs))
	validJobs := make([]*Job, 0, len(pausedIDs))
	validatedAccts := make(map[string]bool)
	for _, id := range pausedIDs {
		j, err := m.loadLocked(ctx, id)
		if err != nil || j.State != StatePaused {
			continue
		}
		if m.validate != nil && !validatedAccts[j.AccountID] {
			if err := m.validate(ctx, j.AccountID); err != nil {
				m.mu.Unlock()
				return err
			}
			validatedAccts[j.AccountID] = true
		}
		validIDs = append(validIDs, id)
		validJobs = append(validJobs, j)
	}
	if len(validIDs) == 0 {
		m.mu.Unlock()
		return nil
	}
	if batchResume != nil {
		if err := batchResume(validIDs); err != nil {
			m.mu.Unlock()
			return errors.Join(ErrRecoveryRequired, err)
		}
	}
	if len(validJobs) > 0 {
		m.ensureBusyLocked()
	}
	for _, j := range validJobs {
		j.State = StateQueued
		j.ErrorCategory = ""
		j.SanitizedError = ""
		m.jobs[j.ID] = j
		m.queue = append(m.queue, j.ID)
		m.snapshotLocked(j)
	}
	m.signal()
	m.unlockAndDeliver()
	return nil
}

// CancelBatch cancels multiple non-running jobs in one transaction. Requires no active/queued jobs.
// Stale Completed or already-Cancelled IDs are skipped so Completed is never overwritten.
func (m *Manager) CancelBatch(ctx context.Context, ids []JobID, commit func([]JobID) error) error {
	m.mu.Lock()
	if m.barrier {
		m.mu.Unlock()
		return ErrManagerBusy
	}
	if m.stopped {
		m.mu.Unlock()
		return ErrInvalidTransition
	}
	if len(m.active) > 0 || len(m.queue) > 0 {
		m.mu.Unlock()
		return errors.New("pause all active transfers before bulk cancel")
	}
	eligible := make([]JobID, 0, len(ids))
	eligibleJobs := make([]*Job, 0, len(ids))
	for _, id := range ids {
		j, err := m.loadLocked(ctx, id)
		if err != nil {
			if errors.Is(err, ErrJobNotFound) {
				continue
			}
			m.mu.Unlock()
			return err
		}
		if j.State == StateCompleted || j.State == StateCancelled {
			continue
		}
		eligible = append(eligible, id)
		eligibleJobs = append(eligibleJobs, j)
	}
	if len(eligible) == 0 {
		m.mu.Unlock()
		return nil
	}
	if commit != nil {
		if err := commit(eligible); err != nil {
			m.mu.Unlock()
			return errors.Join(ErrRecoveryRequired, err)
		}
	}
	var cancelledCopies []Job
	termFn := m.onTerminal
	for _, j := range eligibleJobs {
		j.State = StateCancelled
		j.ErrorCategory = ""
		j.SanitizedError = ""
		m.snapshotLocked(j)
		if termFn != nil {
			cancelledCopies = append(cancelledCopies, *j)
		}
	}
	m.unlockAndDeliver()
	if termFn != nil {
		for _, cp := range cancelledCopies {
			termFn(cp)
		}
	}
	return nil
}

// RemoveBatch removes multiple non-running jobs in one transaction. Requires no active/queued jobs.
// Missing/stale IDs are skipped; any real storage lookup error aborts the entire batch without evicting memory.
func (m *Manager) RemoveBatch(ctx context.Context, ids []JobID, commit func([]JobID) error) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.barrier {
		return ErrManagerBusy
	}
	if m.stopped {
		return ErrInvalidTransition
	}
	if len(m.active) > 0 || len(m.queue) > 0 {
		return errors.New("pause all active transfers before bulk remove")
	}
	existing := make([]JobID, 0, len(ids))
	for _, id := range ids {
		if _, err := m.loadLocked(ctx, id); err != nil {
			if errors.Is(err, ErrJobNotFound) {
				continue
			}
			return err
		}
		existing = append(existing, id)
	}
	if len(existing) == 0 {
		return nil
	}
	if commit != nil {
		if err := commit(existing); err != nil {
			return errors.Join(ErrRecoveryRequired, err)
		}
	}
	delSet := make(map[JobID]bool, len(existing))
	for _, id := range existing {
		delSet[id] = true
		delete(m.jobs, id)
	}
	m.deliveries = slices.DeleteFunc(m.deliveries, func(d deliveryItem) bool { return d.snap != nil && delSet[d.snap.JobID] })
	return nil
}

func (m *Manager) Shutdown() {
	m.shutdown.Do(func() {
		m.mu.Lock()
		m.stopped = true
		m.queueBusy = false
		m.pendingAdmissionFailures = 0
		m.genSummary = QueueDrainSummary{}
		close(m.stopCh)
		m.queue = nil
		for id, r := range m.active {
			if r.finalizing {
				// Past cancellation cutoff: let bounded finalization commit before workers.Wait() finishes.
				continue
			}
			// Stop transport first. The runner cannot finalize until we release
			// mu, so cancellation and a slow checkpoint cannot reorder states.
			r.cancel()
			j := m.jobs[id]
			if j != nil && CanTransition(j.State, StatePausing) {
				ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
				if err := m.setLocked(ctx, j, StatePausing, "", ""); err != nil {
					r.err = err
				} else {
					m.snapshotLocked(j)
				}
				cancel()
			}
		}
		m.unlockAndDeliver()
		// Each group can produce work for the next one, never the reverse
		// once admission is closed.
		m.wg.Wait()
		m.workers.Wait()
		m.timers.Wait()
		m.publishers.Wait()
	})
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
				if m.stopped || m.barrier || len(m.queue) == 0 {
					m.mu.Unlock()
					break
				}
				incompatible := false
				for _, ar := range m.active {
					if ar.exclusive || ar.sizeBytes > m.parallelMaxBytes {
						incompatible = true
						break
					}
				}
				if incompatible {
					m.mu.Unlock()
					break
				}
				id := m.queue[0]
				j := m.jobs[id]
				if j == nil || j.State != StateQueued || m.active[id] != nil || j.TotalBytes < 0 {
					m.queue = m.queue[1:]
					m.maybeFinishGenerationLocked()
					m.unlockAndDeliver()
					continue
				}
				isSmall := m.maxConcurrent > 1 && j.TotalBytes <= m.parallelMaxBytes
				if !isSmall {
					if len(m.active) > 0 {
						m.mu.Unlock()
						break
					}
				} else if len(m.active) >= m.maxConcurrent {
					m.mu.Unlock()
					break
				}
				if m.store != nil {
					admitCtx, admitCancel := context.WithTimeout(context.Background(), 5*time.Second)
					admitErr := m.setLocked(admitCtx, j, StatePreparing, j.ErrorCategory, "")
					if admitErr != nil {
						recErr := m.setLocked(admitCtx, j, StateFailedRecoverable, CategoryRecoveryRequired, ErrRecoveryRequired.Error())
						admitCancel()
						if recErr == nil {
							// One-shot admission failure durably recorded as FailedRecoverable.
							m.queue = m.queue[1:]
							m.admissionErr = nil
							m.recordOutcomeLocked(StateFailedRecoverable)
							m.snapshotLocked(j)
							m.maybeFinishGenerationLocked()
							m.unlockAndDeliver()
							continue
						}
						// Persistent storage failure: preserve queue order and halt automatic redispatch without spinning.
						m.admissionErr = errors.Join(ErrRecoveryRequired, admitErr, recErr)
						m.mu.Unlock()
						break
					}
					admitCancel()
					m.admissionErr = nil
				} else {
					j.State = StateTransferring
				}
				m.queue = m.queue[1:]
				ctx, cancel := context.WithCancel(context.Background())
				m.nextGen++
				r := &execution{
					ctx:       ctx,
					cancel:    cancel,
					done:      make(chan struct{}),
					id:        id,
					gen:       m.nextGen,
					exclusive: !isSmall,
					sizeBytes: j.TotalBytes,
				}
				start := startAttempt(func(offset, length int64) *attempt {
					return m.beginAttempt(r, offset, length)
				})
				startHash := startHashFunc(func(phase HashPhase, total int64) (*hashAttempt, func()) {
					return m.beginHash(r, phase, total)
				})
				r.ctx = context.WithValue(context.WithValue(ctx, activityKey{}, start), hashKey{}, startHash)
				m.active[id] = r
				m.snapshotLocked(j)
				cp := *j
				m.workers.Add(1)
				m.unlockAndDeliver()
				go m.runOne(r, cp)
			}
		}
	}
}

func (m *Manager) runOne(r *execution, job Job) {
	defer m.workers.Done()
	if m.onBeforeRun != nil {
		m.onBeforeRun(r.id, r.gen)
	}
	err := r.ctx.Err()
	if err == nil {
		err = m.runner(r.ctx, &job, func(n int64) { m.progress(r, n) })
	}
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
			if r.finalizing {
				if failure := m.setLocked(ctx, j, StateFailedRecoverable, CategoryRecoveryRequired, ErrRecoveryRequired.Error()); failure != nil {
					r.err = failure
				}
			} else {
				r.err = m.setLocked(ctx, j, StatePaused, "", "")
			}
		case StateCancelling:
			if r.finalizing {
				if failure := m.setLocked(ctx, j, StateFailedRecoverable, CategoryRecoveryRequired, ErrRecoveryRequired.Error()); failure != nil {
					r.err = failure
				}
			} else {
				r.err = m.setLocked(ctx, j, StateCancelled, "", "")
			}
		case StateCompleted, StateCancelled, StateFailedRecoverable, StateActionRequired:
		// Preserve the engine's committed outcome and sanitized reason.
		default:
			if m.store == nil && err == nil {
				j.State = StateCompleted
				j.ConfirmedOffset = j.TotalBytes
			} else {
				category, message := CategoryTransferError, "transfer failed"
				if r.err != nil || err == nil || errors.Is(err, ErrRecoveryRequired) {
					category, message = CategoryRecoveryRequired, ErrRecoveryRequired.Error()
				}
				if failure := m.setLocked(ctx, j, StateFailedRecoverable, category, message); failure != nil {
					r.err = failure
				}
			}
		}
	}
	m.snapshotLocked(j)
	r.result = j.State
	if m.active[r.id] == r {
		delete(m.active, r.id)
	}
	outcome := j.State
	if readErr != nil {
		outcome = StateFailedRecoverable
	}
	m.recordOutcomeLocked(outcome)
	m.maybeFinishGenerationLocked()
	close(r.done)
	termFn := m.onTerminal
	var termCopy Job
	notifyTerm := j != nil && IsTerminal(j.State) && termFn != nil
	if notifyTerm {
		termCopy = *j
	}
	m.unlockAndDeliver()
	if notifyTerm {
		termFn(termCopy)
	}
	m.signal()
}
