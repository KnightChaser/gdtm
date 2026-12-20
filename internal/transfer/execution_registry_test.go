package transfer

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestExecutionRegistryRejectsStaleGenerationCallbacks(t *testing.T) {
	ctx := context.Background()
	var (
		mu          sync.Mutex
		gen1Ctx     context.Context
		gen1Report  func(int64)
		gen2Done    = make(chan struct{})
		runCount    atomic.Int32
		gen1Entered = make(chan struct{})
		gen1Release = make(chan struct{})
	)

	var mgr *Manager
	mgr = NewManager(func(rctx context.Context, j *Job, report func(int64)) error {
		n := runCount.Add(1)
		if n == 1 {
			mu.Lock()
			gen1Ctx = rctx
			gen1Report = report
			mu.Unlock()
			close(gen1Entered)
			<-rctx.Done()
			<-gen1Release
			return rctx.Err()
		}
		// Generation 2: report progress 50 and hold until verified.
		report(50)
		// Inject stale generation 1 callbacks while generation 2 is active.
		mu.Lock()
		oldCtx := gen1Ctx
		oldReport := gen1Report
		mu.Unlock()
		if err := mgr.Transition(oldCtx, j.ID, StateFailedRecoverable, "stale", "should be ignored"); err == nil {
			t.Errorf("stale Transition() = nil, want error")
		}
		oldReport(10) // must not overwrite generation 2's ConfirmedOffset=50
		if att := beginAttempt(oldCtx, 0, 10); att != nil {
			t.Errorf("stale beginAttempt() = %v, want nil", att)
		}
		if _, finish := trackHashReader(oldCtx, PhaseFingerprint, 10, nil); finish == nil {
			t.Errorf("expected non-nil finish")
		}
		close(gen2Done)
		return nil
	}, nil)
	defer mgr.Shutdown()

	if err := mgr.Enqueue(&Job{ID: "j-gen", Direction: DirectionUpload, TotalBytes: 100, ChunkSize: 100}); err != nil {
		t.Fatalf("Enqueue() = %v", err)
	}
	<-gen1Entered

	pauseDone := make(chan error, 1)
	go func() {
		pauseDone <- mgr.Pause(ctx, "j-gen")
	}()
	// Wait briefly for cancel to propagate, then release gen1.
	time.Sleep(20 * time.Millisecond)
	close(gen1Release)
	if err := <-pauseDone; err != nil {
		t.Fatalf("Pause() = %v", err)
	}

	if err := mgr.Resume(ctx, "j-gen"); err != nil {
		t.Fatalf("Resume() = %v", err)
	}
	<-gen2Done

	deadline := time.Now().Add(3 * time.Second)
	for {
		j, ok := mgr.GetJob("j-gen")
		if ok && j.State == StateCompleted {
			if j.ConfirmedOffset != 100 {
				t.Fatalf("ConfirmedOffset = %d, want 100", j.ConfirmedOffset)
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for j-gen completion; job=%+v", j)
		}
		time.Sleep(10 * time.Millisecond)
	}
}
