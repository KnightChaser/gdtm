package transfer

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

type pauseAllStore struct {
	mu           sync.Mutex
	jobs         map[JobID]*Job
	failGetID    JobID
	failStateID  JobID
	failState    State
	failErr      error
}

func newPauseAllStore() *pauseAllStore {
	return &pauseAllStore{jobs: make(map[JobID]*Job)}
}

func (s *pauseAllStore) add(j *Job) {
	s.mu.Lock()
	defer s.mu.Unlock()
	cp := *j
	s.jobs[j.ID] = &cp
}

func (s *pauseAllStore) GetJob(_ context.Context, id JobID) (*Job, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.failErr != nil && id == s.failGetID {
		return nil, s.failErr
	}
	j, ok := s.jobs[id]
	if !ok {
		return nil, errors.New("not found")
	}
	cp := *j
	return &cp, nil
}

func (s *pauseAllStore) UpdateJobState(_ context.Context, id JobID, to State, category, message string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.failErr != nil && id == s.failStateID && to == s.failState {
		return s.failErr
	}
	j, ok := s.jobs[id]
	if !ok {
		return errors.New("not found")
	}
	j.State = to
	j.ErrorCategory = category
	j.SanitizedError = message
	return nil
}

func TestPauseAllBatchCommitFailure(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	store := newPauseAllStore()
	activeEntered := make(chan struct{})
	releaseActive := make(chan struct{})
	var orderMu sync.Mutex
	var completedOrder []JobID

	m := NewPersistentManager(store, nil, func(ctx context.Context, j *Job, _ func(int64)) error {
		if j.ID == "a0" {
			close(activeEntered)
			<-releaseActive
		}
		orderMu.Lock()
		completedOrder = append(completedOrder, j.ID)
		orderMu.Unlock()
		return store.UpdateJobState(ctx, j.ID, StateCompleted, "", "")
	}, nil)
	defer m.Shutdown()

	for _, id := range []JobID{"a0", "q1", "q2", "q3"} {
		job := &Job{ID: id, Direction: DirectionUpload, TotalBytes: 100, ChunkSize: 100, State: StateQueued}
		if err := m.EnqueueWithCommit(job, func() error { store.add(job); return nil }); err != nil {
			t.Fatalf("EnqueueWithCommit(%s) = %v", id, err)
		}
	}
	<-activeEntered

	m.mu.Lock()
	beforeQueue := append([]JobID(nil), m.queue...)
	m.mu.Unlock()

	err := m.PauseAll(ctx, func(ids []JobID) error {
		if !slices.Equal(ids, []JobID{"q1", "q2", "q3"}) {
			t.Fatalf("batchPause ids = %v, want [q1 q2 q3]", ids)
		}
		return errors.New("injected batch rollback")
	})
	if !errors.Is(err, ErrRecoveryRequired) {
		t.Fatalf("PauseAll() = %v, want ErrRecoveryRequired", err)
	}

	m.mu.Lock()
	afterQueue := append([]JobID(nil), m.queue...)
	barrierAfter := m.barrier
	m.mu.Unlock()
	if !slices.Equal(beforeQueue, afterQueue) {
		t.Fatalf("queue order changed after rollback: before=%v after=%v", beforeQueue, afterQueue)
	}
	if barrierAfter {
		t.Fatal("barrier must be released after batchPause failure")
	}
	if !m.HasRunnable() {
		t.Fatal("HasRunnable() = false after rollback, want true")
	}

	// Release active job: q1, q2, q3 must dispatch in original order and complete.
	close(releaseActive)
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if !m.HasRunnable() {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	orderMu.Lock()
	gotOrder := append([]JobID(nil), completedOrder...)
	orderMu.Unlock()
	if !slices.Equal(gotOrder, []JobID{"a0", "q1", "q2", "q3"}) {
		t.Fatalf("completed order = %v, want [a0 q1 q2 q3]", gotOrder)
	}
}

func TestPauseAllPartialTransitionFailure(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	// 1. Fail 2nd of 3 active jobs during StatePausing transition; 1st and 3rd must still be cancelled and paused.
	t.Run("PartialActiveTransition", func(t *testing.T) {
		store := newPauseAllStore()
		store.failStateID = "j2"
		store.failState = StatePausing
		store.failErr = errors.New("db write fail on j2")

		started := make(chan JobID, 3)
		releaseJ2 := make(chan struct{})
		m := NewPersistentManager(store, nil, func(ctx context.Context, j *Job, _ func(int64)) error {
			started <- j.ID
			if j.ID == "j2" {
				<-releaseJ2
				return store.UpdateJobState(context.Background(), j.ID, StateCompleted, "", "")
			}
			<-ctx.Done()
			return ctx.Err()
		}, nil)
		defer func() {
			select {
			case <-releaseJ2:
			default:
				close(releaseJ2)
			}
			m.Shutdown()
		}()

		m.SetConcurrency(3, 1<<20)
		for _, id := range []JobID{"j1", "j2", "j3"} {
			job := &Job{ID: id, Direction: DirectionUpload, TotalBytes: 100, ChunkSize: 100, State: StateQueued}
			_ = m.EnqueueWithCommit(job, func() error { store.add(job); return nil })
		}
		for i := 0; i < 3; i++ {
			<-started
		}

		err := m.PauseAll(ctx, nil)
		if err == nil || !strings.Contains(err.Error(), "j2") {
			t.Fatalf("PauseAll() = %v, want error referencing j2", err)
		}

		for _, id := range []JobID{"j1", "j3"} {
			j, gerr := store.GetJob(ctx, id)
			if gerr != nil || j.State != StatePaused {
				t.Fatalf("job %s state = %v (err=%v), want Paused", id, j, gerr)
			}
		}
		close(releaseJ2)
		deadline := time.Now().Add(2 * time.Second)
		for time.Now().Before(deadline) {
			j2, _ := store.GetJob(ctx, "j2")
			if j2.State == StateCompleted {
				break
			}
			time.Sleep(10 * time.Millisecond)
		}
		j2, _ := store.GetJob(ctx, "j2")
		if j2.State != StateCompleted {
			t.Fatalf("j2 state = %s, want Completed", j2.State)
		}
	})

	// 2. Failed GetJob on one active job still cancels and pauses the other active job.
	t.Run("FailedGetJobOnOneActive", func(t *testing.T) {
		store := newPauseAllStore()
		started := make(chan JobID, 2)
		releaseJ1 := make(chan struct{})
		m := NewPersistentManager(store, nil, func(ctx context.Context, j *Job, _ func(int64)) error {
			started <- j.ID
			if j.ID == "j1" {
				<-releaseJ1
				return store.UpdateJobState(context.Background(), j.ID, StateCompleted, "", "")
			}
			<-ctx.Done()
			return ctx.Err()
		}, nil)
		defer func() {
			select {
			case <-releaseJ1:
			default:
				close(releaseJ1)
			}
			m.Shutdown()
		}()

		m.SetConcurrency(2, 1<<20)
		for _, id := range []JobID{"j1", "j2"} {
			job := &Job{ID: id, Direction: DirectionUpload, TotalBytes: 100, ChunkSize: 100, State: StateQueued}
			_ = m.EnqueueWithCommit(job, func() error { store.add(job); return nil })
		}
		<-started
		<-started

		store.mu.Lock()
		store.failGetID = "j1"
		store.failErr = errors.New("read failed")
		store.mu.Unlock()

		err := m.PauseAll(ctx, nil)
		if err == nil || !strings.Contains(err.Error(), "j1") {
			t.Fatalf("PauseAll() = %v, want error referencing j1", err)
		}
		store.mu.Lock()
		store.failGetID = ""
		store.failErr = nil
		store.mu.Unlock()
		if j2, _ := store.GetJob(ctx, "j2"); j2.State != StatePaused {
			t.Fatalf("j2 state = %s, want Paused", j2.State)
		}
		close(releaseJ1)
	})

	// 3. Cancelled caller returns promptly while owned drainer keeps barrier until worker exits.
	t.Run("CancelledCallerHandsOffBarrier", func(t *testing.T) {
		store := newPauseAllStore()
		started := make(chan struct{})
		cancelled := make(chan struct{})
		releaseWorker := make(chan struct{})
		m := NewPersistentManager(store, nil, func(ctx context.Context, j *Job, _ func(int64)) error {
			close(started)
			<-ctx.Done()
			close(cancelled)
			<-releaseWorker
			return ctx.Err()
		}, nil)
		defer m.Shutdown()

		job := &Job{ID: "j-slow", Direction: DirectionUpload, TotalBytes: 100, ChunkSize: 100, State: StateQueued}
		_ = m.EnqueueWithCommit(job, func() error { store.add(job); return nil })
		<-started

		callerCtx, callerCancel := context.WithCancel(ctx)
		pauseDone := make(chan error, 1)
		go func() {
			pauseDone <- m.PauseAll(callerCtx, nil)
		}()
		<-cancelled

		// Overlapping PauseAll while draining must return ErrManagerBusy.
		if err := m.PauseAll(ctx, nil); !errors.Is(err, ErrManagerBusy) {
			t.Fatalf("overlapping PauseAll = %v, want ErrManagerBusy", err)
		}

		callerCancel()
		if err := <-pauseDone; !errors.Is(err, context.Canceled) {
			t.Fatalf("PauseAll(cancelled caller) = %v, want context.Canceled", err)
		}

		// Barrier must remain active until worker actually drains.
		if err := m.Resume(ctx, "j-slow"); !errors.Is(err, ErrManagerBusy) {
			t.Fatalf("Resume while background drainer active = %v, want ErrManagerBusy", err)
		}
		close(releaseWorker)

		deadline := time.Now().Add(2 * time.Second)
		for time.Now().Before(deadline) {
			m.mu.Lock()
			b := m.barrier
			m.mu.Unlock()
			if !b {
				break
			}
			time.Sleep(10 * time.Millisecond)
		}
		m.mu.Lock()
		b := m.barrier
		m.mu.Unlock()
		if b {
			t.Fatal("barrier was not released after background drainer finished")
		}
	})
}

func TestPauseAllConcurrentShutdown(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	for trial := 0; trial < 10; trial++ {
		store := newPauseAllStore()
		started := make(chan struct{})
		cancelled := make(chan struct{})
		releaseWorker := make(chan struct{})

		m := NewPersistentManager(store, nil, func(ctx context.Context, j *Job, _ func(int64)) error {
			close(started)
			<-ctx.Done()
			close(cancelled)
			<-releaseWorker
			return ctx.Err()
		}, nil)

		job := &Job{ID: "j-shut", Direction: DirectionUpload, TotalBytes: 100, ChunkSize: 100, State: StateQueued}
		if err := m.EnqueueWithCommit(job, func() error { store.add(job); return nil }); err != nil {
			t.Fatalf("EnqueueWithCommit() = %v", err)
		}
		<-started

		callerCtx, callerCancel := context.WithCancel(ctx)
		pauseDone := make(chan error, 1)
		go func() {
			pauseDone <- m.PauseAll(callerCtx, nil)
		}()
		<-cancelled

		// Race caller cancellation + handoff directly against Shutdown().
		shutdownDone := make(chan struct{})
		go func() {
			m.Shutdown()
			close(shutdownDone)
		}()
		callerCancel()
		if err := <-pauseDone; !errors.Is(err, context.Canceled) {
			close(releaseWorker)
			<-shutdownDone
			t.Fatalf("trial %d: PauseAll() = %v, want context.Canceled", trial, err)
		}

		// Shutdown must NOT return prematurely while the worker is still blocked.
		select {
		case <-shutdownDone:
			close(releaseWorker)
			t.Fatalf("trial %d: Shutdown returned before blocked worker and handoff finished", trial)
		case <-time.After(15 * time.Millisecond):
		}

		close(releaseWorker)
		select {
		case <-shutdownDone:
		case <-time.After(3 * time.Second):
			t.Fatalf("trial %d: Shutdown hung waiting for handoff drainer", trial)
		}

		m.mu.Lock()
		stuckBarrier := m.barrier
		m.mu.Unlock()
		if stuckBarrier {
			t.Fatalf("trial %d: barrier remained stuck true after Shutdown", trial)
		}
	}
}
