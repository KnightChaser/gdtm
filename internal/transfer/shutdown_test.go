package transfer

import (
	"context"
	"errors"
	"sync"
	"testing"
	"testing/synctest"
	"time"
)

func TestShutdownJoinsPublisher(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		entered, release, done := make(chan struct{}), make(chan struct{}), make(chan struct{})
		m := NewManager(func(ctx context.Context, _ *Job, _ func(int64)) error { <-ctx.Done(); return ctx.Err() }, func(s TelemetrySnapshot) {
			if s.State == StateQueued {
				close(entered)
				<-release
			}
		})
		go func() {
			if err := m.Enqueue(&Job{ID: "a"}); err != nil {
				t.Error(err)
			}
		}()
		<-entered
		go func() { m.Shutdown(); close(done) }()
		synctest.Wait()
		select {
		case <-done:
			t.Error("shutdown returned while a command publisher was blocked")
		default:
		}
		close(release)
		<-done
		if err := m.Pause(context.Background(), "a"); !errors.Is(err, ErrInvalidTransition) {
			t.Errorf("accepted command after shutdown: %v", err)
		}
	})
}

func TestSnapshotCallbackCanPauseWorker(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var m *Manager
		result := make(chan error, 1)
		m = NewManager(func(ctx context.Context, _ *Job, _ func(int64)) error { <-ctx.Done(); return ctx.Err() }, func(s TelemetrySnapshot) {
			if s.State == StateTransferring {
				ctx, cancel := context.WithTimeout(context.Background(), time.Second)
				defer cancel()
				result <- m.Pause(ctx, s.JobID)
			}
		})
		defer m.Shutdown()
		if err := m.Enqueue(&Job{ID: "a"}); err != nil {
			t.Fatal(err)
		}
		if err := <-result; err != nil {
			t.Errorf("callback blocked worker until timeout: %v", err)
		}
	})
}

func TestRemoveDuringCommit(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx := context.Background()
		committed, release, removed := make(chan struct{}), make(chan struct{}), make(chan error, 1)
		var m *Manager
		store := newMemUploadStore(&Job{ID: "a", State: StateQueued})
		m = NewPersistentManager(store, nil, func(c context.Context, j *Job, _ func(int64)) error {
			for _, state := range []State{StatePreparing, StateVerifying, StateCompleted} {
				if err := m.Transition(c, j.ID, state, "", ""); err != nil {
					t.Error(err)
				}
			}
			close(committed)
			<-release
			return nil
		}, nil)
		defer m.Shutdown()
		if err := m.Enqueue(&Job{ID: "a"}); err != nil {
			t.Fatal(err)
		}
		<-committed
		go func() { removed <- m.Remove(ctx, "a") }()
		synctest.Wait()
		if _, ok := m.GetJob("a"); !ok {
			t.Error("removed the active writer before it returned")
		}
		close(release)
		if err := <-removed; err != nil {
			t.Error(err)
		}
		synctest.Wait()
		if _, ok := m.GetJob("a"); ok {
			t.Error("job survived removal")
		}
	})
}

func TestQueuedEventsDroppedAfterRemoval(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx := context.Background()
		release := make(chan struct{})
		var log snapshotLog
		m := NewManager(func(c context.Context, _ *Job, _ func(int64)) error { <-c.Done(); return c.Err() }, func(s TelemetrySnapshot) {
			if s.JobID == "first" && s.State == StateQueued {
				<-release
			}
			log.record(s)
		})
		defer m.Shutdown()
		go func() {
			if err := m.Enqueue(&Job{ID: "first"}); err != nil {
				t.Error(err)
			}
		}()
		synctest.Wait()
		if err := m.Enqueue(&Job{ID: "removed"}); err != nil {
			t.Fatal(err)
		}
		if err := m.Remove(ctx, "removed"); err != nil {
			t.Fatal(err)
		}
		close(release)
		synctest.Wait()
		for _, event := range log.snapshot() {
			if event.JobID == "removed" {
				t.Errorf("stale %s after deletion", event.State)
			}
		}
	})
}

func TestRepeatedLifecycleCommands(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx := context.Background()
		starts := make(chan func(int64), 8)
		m := NewManager(func(c context.Context, _ *Job, progress func(int64)) error {
			starts <- progress
			<-c.Done()
			return c.Err()
		}, nil)
		defer m.Shutdown()
		if err := m.Enqueue(&Job{ID: "a", TotalBytes: 100}); err != nil {
			t.Fatal(err)
		}
		if err := m.Enqueue(&Job{ID: "a"}); !errors.Is(err, ErrInvalidTransition) {
			t.Fatal("duplicate enqueue")
		}
		for range 4 {
			old := <-starts
			if err := m.Pause(ctx, "a"); err != nil {
				t.Fatal(err)
			}
			var group sync.WaitGroup
			results := make(chan error, 2)
			for range 2 {
				group.Go(func() { results <- m.Resume(ctx, "a") })
			}
			group.Wait()
			if a, b := <-results, <-results; (a == nil) == (b == nil) || !errors.Is(errors.Join(a, b), ErrInvalidTransition) {
				t.Fatalf("duplicate resume: %v %v", a, b)
			}
			synctest.Wait()
			old(99)
			if j, _ := m.GetJob("a"); j.ConfirmedOffset != 0 {
				t.Error("old execution changed checkpoint")
			}
		}
		<-starts
		var group sync.WaitGroup
		for range 4 {
			group.Go(func() {
				if err := m.Cancel(ctx, "a"); err != nil {
					t.Error(err)
				}
			})
		}
		group.Wait()
		if err := m.Remove(ctx, "a"); err != nil {
			t.Fatal(err)
		}
		for range 3 {
			group.Go(m.Shutdown)
		}
		group.Wait()
		if _, ok := m.GetJob("a"); ok || len(starts) != 0 {
			t.Error("stale job or duplicate execution")
		}
	})
}

type stoppingStore struct {
	*memUploadStore
	saving  chan struct{}
	release chan struct{}
}

func (s *stoppingStore) UpdateJobState(ctx context.Context, id JobID, state State, category, message string) error {
	if state == StatePausing {
		close(s.saving)
		<-s.release
	}
	return s.memUploadStore.UpdateJobState(ctx, id, state, category, message)
}

// A slow SQLite pause checkpoint must not leave the transport free to
// continue sending while shutdown waits for the database.
func TestShutdownStopsTransportBeforeWrite(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		job := &Job{ID: "upload", State: StateQueued}
		store := &stoppingStore{newMemUploadStore(job), make(chan struct{}), make(chan struct{})}
		started := make(chan context.Context, 1)
		stopped := make(chan struct{})
		var m *Manager
		m = NewPersistentManager(store, nil, func(ctx context.Context, j *Job, _ func(int64)) error {
			for _, state := range []State{StatePreparing, StateTransferring} {
				if err := m.Transition(ctx, j.ID, state, "", ""); err != nil {
					return err
				}
			}
			started <- ctx
			<-ctx.Done()
			return ctx.Err()
		}, nil)
		if err := m.Enqueue(job); err != nil {
			t.Fatal(err)
		}
		ctx := <-started
		go func() { m.Shutdown(); close(stopped) }()
		<-store.saving
		if ctx.Err() == nil {
			t.Error("transport still enabled behind blocked shutdown checkpoint")
		}
		close(store.release)
		<-stopped
		if got, _ := m.GetJob(job.ID); got.State != StatePaused {
			t.Errorf("shutdown left %s", got.State)
		}
	})
}
