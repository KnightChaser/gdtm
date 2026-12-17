package transfer

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestManagerExclusivityOrderAndThrottling(t *testing.T) {
	var activeCount int32
	var maxActive int32
	var order []JobID
	var orderMu sync.Mutex
	var snapCount int32

	mgr := NewManager(func(_ context.Context, job *Job, onProgress func(int64)) error {
		cur := atomic.AddInt32(&activeCount, 1)
		if cur > atomic.LoadInt32(&maxActive) {
			atomic.StoreInt32(&maxActive, cur)
		}
		orderMu.Lock()
		order = append(order, job.ID)
		orderMu.Unlock()

		for i := int64(1); i <= 20; i++ {
			onProgress(i * 5)
		}
		atomic.AddInt32(&activeCount, -1)
		return nil
	}, func(TelemetrySnapshot) {
		atomic.AddInt32(&snapCount, 1)
	})
	defer mgr.Shutdown()

	_ = mgr.Enqueue(&Job{ID: "j1", TotalBytes: 100})
	_ = mgr.Enqueue(&Job{ID: "j2", TotalBytes: 100})

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		j1, _ := mgr.GetJob("j1")
		j2, _ := mgr.GetJob("j2")
		if j1.State == StateCompleted && j2.State == StateCompleted {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}

	if maxActive != 1 {
		t.Fatalf("maxActive = %d, want 1", maxActive)
	}
	if len(order) != 2 || order[0] != "j1" || order[1] != "j2" {
		t.Fatalf("execution order = %v, want [j1 j2]", order)
	}
	// 20 progress callbacks per job should be throttled well below 40.
	if snaps := atomic.LoadInt32(&snapCount); snaps >= 20 {
		t.Fatalf("expected throttled snapshots < 20, got %d", snaps)
	}
}

func TestManagerPauseAndResume(t *testing.T) {
	started := make(chan int, 3)
	finished := make(chan State, 3)
	calls := 0
	mgr := NewManager(func(ctx context.Context, job *Job, _ func(int64)) error {
		calls++
		started <- calls
		if calls == 1 {
			<-ctx.Done()
			return ctx.Err()
		}
		return nil
	}, func(s TelemetrySnapshot) {
		if s.State == StatePaused || IsTerminal(s.State) || s.State == StateFailedRecoverable {
			finished <- s.State
		}
	})
	defer mgr.Shutdown()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	wait := func(run int, want State) {
		select {
		case got := <-started:
			if got != run {
				t.Fatalf("run %d, want %d", got, run)
			}
		case <-ctx.Done():
			t.Fatalf("run %d never started", run)
		}
		if run == 1 {
			if err := mgr.Pause(ctx, "jp"); err != nil {
				t.Fatal(err)
			}
		}
		select {
		case got := <-finished:
			if got != want {
				t.Fatalf("run %d ended %s, want %s", run, got, want)
			}
		case <-ctx.Done():
			t.Fatalf("run %d never finished", run)
		}
	}
	if err := mgr.Enqueue(&Job{ID: "jp", TotalBytes: 100}); err != nil {
		t.Fatal(err)
	}
	wait(1, StatePaused)
	if err := mgr.Resume(ctx, "jp"); err != nil {
		t.Fatal(err)
	}
	wait(2, StateCompleted)
}

func TestManagerRejectsStaleProgress(t *testing.T) {
	starts := make(chan func(int64), 2)
	m := NewManager(func(ctx context.Context, _ *Job, report func(int64)) error {
		starts <- report
		<-ctx.Done()
		return ctx.Err()
	}, nil)
	defer m.Shutdown()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	next := func() func(int64) {
		select {
		case report := <-starts:
			return report
		case <-ctx.Done():
			t.Fatal("worker did not start")
			return nil
		}
	}
	if err := m.Enqueue(&Job{ID: "run", TotalBytes: 100}); err != nil {
		t.Fatal(err)
	}
	old := next()
	if err := m.Pause(ctx, "run"); err != nil {
		t.Fatal(err)
	}
	if err := m.Resume(ctx, "run"); err != nil {
		t.Fatal(err)
	}
	current := next()
	current(50)
	old(99)
	if j, _ := m.GetJob("run"); j.ConfirmedOffset != 50 {
		t.Fatalf("stale callback changed checkpoint to %d", j.ConfirmedOffset)
	}
	if err := m.Cancel(ctx, "run"); err != nil {
		t.Fatal(err)
	}
}
