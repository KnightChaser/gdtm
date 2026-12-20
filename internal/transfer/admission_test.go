package transfer

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type admissionStore struct {
	mu          sync.Mutex
	jobs        map[JobID]*Job
	transitions []State
	failState   State
	failErr     error
}

func newAdmissionStore() *admissionStore {
	return &admissionStore{jobs: make(map[JobID]*Job)}
}

func (s *admissionStore) add(j *Job) {
	s.mu.Lock()
	defer s.mu.Unlock()
	cp := *j
	s.jobs[j.ID] = &cp
}

func (s *admissionStore) GetJob(_ context.Context, id JobID) (*Job, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	j, ok := s.jobs[id]
	if !ok {
		return nil, errors.New("not found")
	}
	cp := *j
	return &cp, nil
}

func (s *admissionStore) UpdateJobState(_ context.Context, id JobID, to State, category, message string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.failErr != nil && to == s.failState {
		return s.failErr
	}
	j, ok := s.jobs[id]
	if !ok {
		return errors.New("not found")
	}
	j.State = to
	j.ErrorCategory = category
	j.SanitizedError = message
	s.transitions = append(s.transitions, to)
	return nil
}

func (s *admissionStore) countState(st State) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	n := 0
	for _, t := range s.transitions {
		if t == st {
			n++
		}
	}
	return n
}

func TestPauseAllDuringAdmission(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	// 1. PauseAll, Cancel, Shutdown, and single Pause at admission boundary (before runner entry).
	for _, tc := range []struct {
		name      string
		action    func(m *Manager, id JobID) error
		wantState State
	}{
		{
			name: "PauseAll",
			action: func(m *Manager, _ JobID) error {
				return m.PauseAll(ctx, nil)
			},
			wantState: StatePaused,
		},
		{
			name: "Cancel",
			action: func(m *Manager, id JobID) error {
				return m.Cancel(ctx, id)
			},
			wantState: StateCancelled,
		},
		{
			name: "Shutdown",
			action: func(m *Manager, _ JobID) error {
				m.Shutdown()
				return nil
			},
			wantState: StatePaused,
		},
		{
			name: "SinglePause",
			action: func(m *Manager, id JobID) error {
				return m.Pause(ctx, id)
			},
			wantState: StatePaused,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			store := newAdmissionStore()
			entered := make(chan struct{})
			gate := make(chan struct{})
			var runnerCalls atomic.Int32

			m := NewPersistentManager(store, nil, func(ctx context.Context, j *Job, _ func(int64)) error {
				runnerCalls.Add(1)
				return ctx.Err()
			}, nil)
			m.onBeforeRun = func(id JobID, gen uint64) {
				close(entered)
				<-gate
			}
			defer m.Shutdown()

			job := &Job{ID: "j-admit", Direction: DirectionUpload, TotalBytes: 100, ChunkSize: 100, State: StateQueued}
			if err := m.EnqueueWithCommit(job, func() error {
				store.add(job)
				return nil
			}); err != nil {
				t.Fatalf("EnqueueWithCommit() = %v", err)
			}

			<-entered
			doneAction := make(chan error, 1)
			go func() {
				doneAction <- tc.action(m, "j-admit")
			}()
			// Wait until the control command has transitioned the job to Pausing/Cancelling
			// and cancelled the execution context before releasing onBeforeRun.
			deadline := time.Now().Add(2 * time.Second)
			for time.Now().Before(deadline) {
				m.mu.Lock()
				r := m.active["j-admit"]
				cancelled := r != nil && r.ctx.Err() != nil
				m.mu.Unlock()
				if cancelled {
					break
				}
				time.Sleep(5 * time.Millisecond)
			}
			close(gate)
			if err := <-doneAction; err != nil {
				t.Fatalf("%s() = %v", tc.name, err)
			}

			got, err := store.GetJob(ctx, "j-admit")
			if err != nil {
				t.Fatalf("GetJob() = %v", err)
			}
			if got.State != tc.wantState {
				t.Fatalf("store state = %s, want %s", got.State, tc.wantState)
			}
			if runnerCalls.Load() != 0 {
				t.Fatalf("runnerCalls = %d, want 0 when cancelled before runner entry", runnerCalls.Load())
			}
			if prepCount := store.countState(StatePreparing); prepCount != 1 {
				t.Fatalf("Preparing transitions = %d, want 1", prepCount)
			}
			m.mu.Lock()
			activeLen := len(m.active)
			memState := m.jobs["j-admit"].State
			m.mu.Unlock()
			if activeLen != 0 || memState != tc.wantState {
				t.Fatalf("activeLen=%d memState=%s, want 0 and %s", activeLen, memState, tc.wantState)
			}
		})
	}

	// 2. Resume / ResumeAll must return ErrManagerBusy while PauseAll barrier is active,
	//    and a late callback from old generation must not affect the resumed generation.
	t.Run("BarrierAndLateOldGenCallback", func(t *testing.T) {
		store := newAdmissionStore()
		var gen1Progress func(int64)
		gen1Started := make(chan struct{})
		barrierHeld := make(chan struct{})
		releaseBarrier := make(chan struct{})
		gen2Started := make(chan struct{})
		gen2Release := make(chan struct{})
		var runCount atomic.Int32

		m := NewPersistentManager(store, nil, func(ctx context.Context, j *Job, report func(int64)) error {
			n := runCount.Add(1)
			if n == 1 {
				gen1Progress = report
				close(gen1Started)
				<-ctx.Done()
				close(barrierHeld)
				<-releaseBarrier
				return ctx.Err()
			}
			report(50)
			close(gen2Started)
			<-gen2Release
			return mTransitionCompleted(ctx, store, j.ID)
		}, nil)
		defer m.Shutdown()

		job := &Job{ID: "j-gen", Direction: DirectionUpload, TotalBytes: 100, ChunkSize: 100, State: StateQueued}
		_ = m.EnqueueWithCommit(job, func() error { store.add(job); return nil })
		<-gen1Started

		pauseDone := make(chan error, 1)
		go func() {
			pauseDone <- m.PauseAll(ctx, nil)
		}()
		<-barrierHeld
		if err := m.Resume(ctx, "j-gen"); !errors.Is(err, ErrManagerBusy) {
			t.Fatalf("Resume during PauseAll barrier = %v, want ErrManagerBusy", err)
		}
		if err := m.ResumeAll(ctx, []JobID{"j-gen"}, nil); !errors.Is(err, ErrManagerBusy) {
			t.Fatalf("ResumeAll during PauseAll barrier = %v, want ErrManagerBusy", err)
		}
		close(releaseBarrier)
		if err := <-pauseDone; err != nil {
			t.Fatalf("PauseAll() = %v", err)
		}

		if err := m.Resume(ctx, "j-gen"); err != nil {
			t.Fatalf("Resume() = %v", err)
		}
		<-gen2Started
		// Late progress from gen 1 must be ignored.
		gen1Progress(99)
		m.mu.Lock()
		off := m.jobs["j-gen"].ConfirmedOffset
		m.mu.Unlock()
		if off != 50 {
			t.Fatalf("ConfirmedOffset after stale gen1 callback = %d, want 50", off)
		}
		close(gen2Release)
	})

	// 3. Failed Preparing write: no runner call, no active slot, no busy retry loop.
	t.Run("FailedPreparingWrite", func(t *testing.T) {
		store := newAdmissionStore()
		store.failState = StatePreparing
		store.failErr = errors.New("db locked")
		var runnerCalls atomic.Int32

		m := NewPersistentManager(store, nil, func(ctx context.Context, j *Job, _ func(int64)) error {
			runnerCalls.Add(1)
			return nil
		}, nil)
		defer m.Shutdown()

		job := &Job{ID: "j-fail-prep", Direction: DirectionUpload, TotalBytes: 100, ChunkSize: 100, State: StateQueued}
		_ = m.EnqueueWithCommit(job, func() error { store.add(job); return nil })

		deadline := time.Now().Add(2 * time.Second)
		for time.Now().Before(deadline) {
			m.mu.Lock()
			st := m.jobs["j-fail-prep"].State
			qLen := len(m.queue)
			aLen := len(m.active)
			m.mu.Unlock()
			if st == StateFailedRecoverable && qLen == 0 && aLen == 0 {
				break
			}
			time.Sleep(10 * time.Millisecond)
		}
		m.mu.Lock()
		st := m.jobs["j-fail-prep"].State
		qLen := len(m.queue)
		aLen := len(m.active)
		m.mu.Unlock()
		if st != StateFailedRecoverable || qLen != 0 || aLen != 0 || runnerCalls.Load() != 0 {
			t.Fatalf("unexpected state after failed Preparing: state=%s queue=%d active=%d runnerCalls=%d", st, qLen, aLen, runnerCalls.Load())
		}
	})

	// 4. Threshold boundary, capacity reduction, and queued exclusive job.
	t.Run("ThresholdCapacityReductionAndExclusive", func(t *testing.T) {
		started := make(chan JobID, 4)
		release := make(chan struct{})
		m := NewManager(func(ctx context.Context, j *Job, _ func(int64)) error {
			started <- j.ID
			<-release
			return nil
		}, nil)
		defer func() {
			close(release)
			m.Shutdown()
		}()

		m.SetConcurrency(3, 1024)
		_ = m.Enqueue(&Job{ID: "s1", TotalBytes: 1024})
		_ = m.Enqueue(&Job{ID: "s2", TotalBytes: 1024})
		_ = m.Enqueue(&Job{ID: "ex", TotalBytes: 1025})
		_ = m.Enqueue(&Job{ID: "s3", TotalBytes: 512})

		got1 := <-started
		got2 := <-started
		if (got1 != "s1" && got1 != "s2") || (got2 != "s1" && got2 != "s2") || got1 == got2 {
			t.Fatalf("expected s1 and s2 to run concurrently, got %s, %s", got1, got2)
		}
		select {
		case unexpected := <-started:
			t.Fatalf("exclusive job or follower %s started while s1/s2 active", unexpected)
		case <-time.After(30 * time.Millisecond):
		}

		// Capacity reduction while active does not abort running jobs.
		m.SetConcurrency(1, 1024)
		m.mu.Lock()
		activeCount := len(m.active)
		m.mu.Unlock()
		if activeCount != 2 {
			t.Fatalf("activeCount after capacity reduction = %d, want 2", activeCount)
		}
	})
}

func mTransitionCompleted(ctx context.Context, store *admissionStore, id JobID) error {
	return store.UpdateJobState(ctx, id, StateCompleted, "", "")
}
