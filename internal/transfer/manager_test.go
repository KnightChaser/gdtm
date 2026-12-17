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
	started := make(chan struct{})
	mgr := NewManager(func(ctx context.Context, _ *Job, _ func(int64)) error {
		select {
		case <-started:
		default:
			close(started)
		}
		<-ctx.Done()
		return ctx.Err()
	}, nil)
	defer mgr.Shutdown()

	_ = mgr.Enqueue(&Job{ID: "jp", TotalBytes: 100})
	<-started

	if err := mgr.Pause(context.Background(), "jp"); err != nil {
		t.Fatalf("Pause() error = %v", err)
	}
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		j, _ := mgr.GetJob("jp")
		if j.State == StatePaused {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("job did not transition to Paused")
}
