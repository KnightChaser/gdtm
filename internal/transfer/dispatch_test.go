package transfer

import (
	"context"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestDispatchSpecFIFOAndExclusiveLargeJob(t *testing.T) {
	const mib = int64(1 << 20)
	var (
		mu      sync.Mutex
		started []JobID
		active  int32
		maxAct  int32
	)
	entered := make(map[JobID]chan struct{})
	release := make(map[JobID]chan struct{})
	for _, id := range []JobID{"A", "B", "C", "D", "E"} {
		entered[id] = make(chan struct{})
		release[id] = make(chan struct{})
	}

	mgr := NewManager(func(ctx context.Context, j *Job, report func(int64)) error {
		mu.Lock()
		started = append(started, j.ID)
		active++
		if active > maxAct {
			maxAct = active
		}
		mu.Unlock()
		close(entered[j.ID])
		<-release[j.ID]
		mu.Lock()
		active--
		mu.Unlock()
		return nil
	}, nil)
	defer mgr.Shutdown()
	mgr.SetConcurrency(3, 4*mib)

	jobs := []*Job{
		{ID: "A", Direction: DirectionUpload, TotalBytes: 1 * mib, ChunkSize: 4 * mib},
		{ID: "B", Direction: DirectionDownload, TotalBytes: 4 * mib, ChunkSize: 4 * mib},
		{ID: "C", Direction: DirectionUpload, TotalBytes: 5 * mib, ChunkSize: 4 * mib},
		{ID: "D", Direction: DirectionUpload, TotalBytes: 1 * mib, ChunkSize: 4 * mib},
		{ID: "E", Direction: DirectionDownload, TotalBytes: 2 * mib, ChunkSize: 4 * mib},
	}
	for _, j := range jobs {
		if err := mgr.Enqueue(j); err != nil {
			t.Fatalf("Enqueue(%s) = %v", j.ID, err)
		}
	}

	// A and B must start in parallel; C (5 MiB > 4 MiB) must NOT start yet, and D must NOT bypass C.
	<-entered["A"]
	<-entered["B"]
	select {
	case <-entered["C"]:
		t.Fatal("C started while A and B were active")
	case <-entered["D"]:
		t.Fatal("D bypassed C")
	case <-time.After(40 * time.Millisecond):
	}

	close(release["A"])
	close(release["B"])

	// Now C must start alone.
	<-entered["C"]
	select {
	case <-entered["D"]:
		t.Fatal("D started while exclusive C was active")
	case <-time.After(40 * time.Millisecond):
	}
	close(release["C"])

	// Now D and E must start in parallel.
	<-entered["D"]
	<-entered["E"]
	close(release["D"])
	close(release["E"])

	deadline := time.Now().Add(3 * time.Second)
	for {
		allDone := true
		for _, j := range jobs {
			cur, ok := mgr.GetJob(j.ID)
			if !ok || cur.State != StateCompleted {
				allDone = false
				break
			}
		}
		if allDone {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("timed out waiting for all jobs to complete")
		}
		time.Sleep(10 * time.Millisecond)
	}

	if maxAct != 2 {
		t.Fatalf("max concurrent = %d, want 2", maxAct)
	}
}

func TestDispatchLiveLimitChangesAnd64MiBThreshold(t *testing.T) {
	const mib = int64(1 << 20)
	entered := make(map[JobID]chan struct{})
	release := make(map[JobID]chan struct{})
	for _, id := range []JobID{"j1", "j2", "j3"} {
		entered[id] = make(chan struct{})
		release[id] = make(chan struct{})
	}

	mgr := NewManager(func(ctx context.Context, j *Job, _ func(int64)) error {
		close(entered[j.ID])
		<-release[j.ID]
		return nil
	}, nil)
	defer mgr.Shutdown()

	// Start with limit=2, 64 MiB threshold, 4 MiB chunks: j1 and j2 run in parallel, j3 waits.
	mgr.SetConcurrency(2, 64*mib)
	_ = mgr.Enqueue(&Job{ID: "j1", Direction: DirectionUpload, TotalBytes: 64 * mib, ChunkSize: 4 * mib})
	_ = mgr.Enqueue(&Job{ID: "j2", Direction: DirectionUpload, TotalBytes: 64 * mib, ChunkSize: 4 * mib})
	_ = mgr.Enqueue(&Job{ID: "j3", Direction: DirectionUpload, TotalBytes: 64 * mib, ChunkSize: 4 * mib})

	<-entered["j1"]
	<-entered["j2"]
	select {
	case <-entered["j3"]:
		t.Fatal("j3 started under limit=2")
	case <-time.After(30 * time.Millisecond):
	}

	// Raising limit to 3 wakes j3 immediately.
	mgr.SetConcurrency(3, 64*mib)
	<-entered["j3"]
	close(release["j1"])
	close(release["j2"])
	close(release["j3"])
}

func TestDispatchHashPermitsBoundedToTwo(t *testing.T) {
	var (
		active atomic.Int32
		maxAct atomic.Int32
	)
	entered := make(chan struct{}, 4)
	release := make(chan struct{})

	var mgr *Manager
	mgr = NewManager(func(ctx context.Context, j *Job, _ func(int64)) error {
		// Force StatePreparing so beginHash accepts the job.
		mgr.mu.Lock()
		if job := mgr.jobs[j.ID]; job != nil {
			job.State = StatePreparing
		}
		mgr.mu.Unlock()

		r, finish := trackHashReader(ctx, PhaseFingerprint, 4, strings.NewReader("abcd"))
		cur := active.Add(1)
		for {
			prev := maxAct.Load()
			if cur <= prev || maxAct.CompareAndSwap(prev, cur) {
				break
			}
		}
		entered <- struct{}{}
		<-release
		buf := make([]byte, 4)
		_, _ = r.Read(buf)
		active.Add(-1)
		finish()
		return nil
	}, nil)
	defer mgr.Shutdown()
	mgr.SetConcurrency(4, 1<<20)

	for _, id := range []JobID{"h1", "h2", "h3", "h4"} {
		_ = mgr.Enqueue(&Job{ID: id, Direction: DirectionUpload, TotalBytes: 4, ChunkSize: 4})
	}

	<-entered
	<-entered
	select {
	case <-entered:
		t.Fatal("more than 2 concurrent hash passes entered")
	case <-time.After(40 * time.Millisecond):
	}
	close(release)
	<-entered
	<-entered

	if maxAct.Load() > 2 {
		t.Fatalf("max concurrent hash passes = %d, want <= 2", maxAct.Load())
	}
}
