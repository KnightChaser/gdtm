package app

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/KnightChaser/gdtm/internal/transfer"
)

type queueNotice struct {
	summary   transfer.QueueDrainSummary
	title     string
	playSound bool
}

func newQueueCompletionHarness(t *testing.T, runner transfer.RunnerFunc, onEmit func(eventName string, data ...any)) (*App, func() []queueNotice, func()) {
	t.Helper()
	ctx := context.Background()
	a := NewApp()
	a.ctx = ctx
	a.emit = func(_ context.Context, eventName string, data ...any) {
		if onEmit != nil {
			onEmit(eventName, data...)
		}
	}
	if err := a.initWithDBPath(ctx, filepath.Join(t.TempDir(), "queue_completion.db")); err != nil {
		t.Fatalf("initWithDBPath() error = %v", err)
	}
	a.manager.Shutdown()
	a.manager = transfer.NewPersistentManager(a.store, nil, runner, a.publishTransfer)
	a.manager.SetOnTerminal(a.handleJobTerminal)
	a.manager.SetOnQueueDrain(a.handleQueueDrain)
	a.manager.SetConcurrency(4, 4<<20)

	var (
		mu      sync.Mutex
		notices []queueNotice
	)
	a.onQueueDrain = func(summary transfer.QueueDrainSummary, title string, playSound bool) {
		mu.Lock()
		notices = append(notices, queueNotice{summary: summary, title: title, playSound: playSound})
		mu.Unlock()
	}

	getNotices := func() []queueNotice {
		mu.Lock()
		defer mu.Unlock()
		out := make([]queueNotice, len(notices))
		copy(out, notices)
		return out
	}
	cleanup := func() {
		Shutdown(a, ctx)
	}
	return a, getNotices, cleanup
}

func enqueueSmallTestJob(t *testing.T, a *App, id transfer.JobID) {
	t.Helper()
	now := time.Now().UTC()
	job := &transfer.Job{
		ID:           id,
		Direction:    transfer.DirectionUpload,
		AccountID:    "acct-1",
		OriginalName: fmt.Sprintf("%s.bin", id),
		TotalBytes:   128,
		ChunkSize:    128,
		State:        transfer.StateQueued,
		CreatedAt:    now,
		UpdatedAt:    now,
	}
	if err := a.manager.EnqueueWithCommit(job, func() error {
		return a.store.CreateJob(context.Background(), job)
	}); err != nil {
		t.Fatalf("EnqueueWithCommit(%s) error = %v", id, err)
	}
}

func waitUntil(t *testing.T, timeout time.Duration, desc string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", desc)
}

func completeTestJob(ctx context.Context, a *App, id transfer.JobID) error {
	if err := a.manager.Transition(ctx, id, transfer.StateTransferring, "", ""); err != nil {
		return err
	}
	if err := a.manager.Transition(ctx, id, transfer.StateVerifying, "", ""); err != nil {
		return err
	}
	return a.manager.Transition(ctx, id, transfer.StateCompleted, "", "")
}

func TestParallelCompletionNotifiesOnce(t *testing.T) {
	t.Run("FourParallelBlockedSink", func(t *testing.T) {
		sinkEntered := make(chan struct{})
		unblockSink := make(chan struct{})
		var enterOnce sync.Once
		var completedSnaps atomic.Int32
		var finishedRunners atomic.Int32

		var a *App
		runner := func(ctx context.Context, job *transfer.Job, _ func(int64)) error {
			defer finishedRunners.Add(1)
			return completeTestJob(ctx, a, job.ID)
		}

		var getNotices func() []queueNotice
		var cleanup func()
		a, getNotices, cleanup = newQueueCompletionHarness(t, runner, func(eventName string, data ...any) {
			enterOnce.Do(func() {
				close(sinkEntered)
				<-unblockSink
			})
			if eventName == "transfer:snapshot" && len(data) == 1 {
				if ev, ok := data[0].(transferEvent); ok && ev.Job != nil && ev.Job.State == string(transfer.StateCompleted) {
					completedSnaps.Add(1)
				}
			}
		})
		defer cleanup()

		prefs := a.GetPreferences()
		prefs.NotifyOnQueueComplete = true
		prefs.PlaySoundOnQueueComplete = true
		if err := a.SavePreferences(prefs); err != nil {
			t.Fatalf("SavePreferences(sound on) = %v", err)
		}

		for i := 1; i <= 4; i++ {
			enqueueSmallTestJob(t, a, transfer.JobID(fmt.Sprintf("p4-%d", i)))
		}

		select {
		case <-sinkEntered:
		case <-time.After(5 * time.Second):
			t.Fatal("sink never entered")
		}

		waitUntil(t, 5*time.Second, "all 4 runners to finish while sink blocked", func() bool {
			return finishedRunners.Load() == 4 && !a.manager.HasRunnable()
		})

		if got := len(getNotices()); got != 0 {
			t.Fatalf("notices while sink blocked = %d, want 0", got)
		}

		close(unblockSink)
		waitUntil(t, 5*time.Second, "all 4 completed snapshots and single drain notice", func() bool {
			return completedSnaps.Load() == 4 && len(getNotices()) == 1
		})
		// Shutdown flushes all pending publishers cleanly so any spurious extra notice would be caught.
		Shutdown(a, context.Background())

		notices := getNotices()
		if len(notices) != 1 {
			t.Fatalf("notices = %d, want 1", len(notices))
		}
		want := transfer.QueueDrainSummary{Generation: 1, Completed: 4}
		if notices[0].summary != want {
			t.Fatalf("summary = %+v, want %+v", notices[0].summary, want)
		}
		if !notices[0].playSound {
			t.Fatal("playSound = false, want true")
		}
		if stats := a.GetLifetimeStats(); stats.TotalFiles != 4 {
			t.Fatalf("TotalFiles = %d, want 4", stats.TotalFiles)
		}
	})

	t.Run("OneFailureSuppressesNotification", func(t *testing.T) {
		var a *App
		var finished atomic.Int32
		runner := func(ctx context.Context, job *transfer.Job, _ func(int64)) error {
			defer finished.Add(1)
			if err := a.manager.Transition(ctx, job.ID, transfer.StateTransferring, "", ""); err != nil {
				return err
			}
			if job.ID == "fail-2" {
				return errors.New("simulated failure")
			}
			if err := a.manager.Transition(ctx, job.ID, transfer.StateVerifying, "", ""); err != nil {
				return err
			}
			return a.manager.Transition(ctx, job.ID, transfer.StateCompleted, "", "")
		}

		var getNotices func() []queueNotice
		var cleanup func()
		a, getNotices, cleanup = newQueueCompletionHarness(t, runner, nil)
		defer cleanup()

		for i := 1; i <= 4; i++ {
			enqueueSmallTestJob(t, a, transfer.JobID(fmt.Sprintf("fail-%d", i)))
		}
		waitUntil(t, 5*time.Second, "all 4 jobs to finish", func() bool {
			return finished.Load() == 4 && !a.manager.HasRunnable()
		})
		Shutdown(a, context.Background())

		if notices := getNotices(); len(notices) != 0 {
			t.Fatalf("notices with 1 failure = %d (%+v), want 0", len(notices), notices)
		}
	})

	t.Run("PauseAllSuppressesNotification", func(t *testing.T) {
		var a *App
		started := make(chan transfer.JobID, 4)
		runner := func(ctx context.Context, job *transfer.Job, _ func(int64)) error {
			if err := a.manager.Transition(ctx, job.ID, transfer.StateTransferring, "", ""); err != nil {
				return err
			}
			started <- job.ID
			<-ctx.Done()
			return ctx.Err()
		}

		var getNotices func() []queueNotice
		var cleanup func()
		a, getNotices, cleanup = newQueueCompletionHarness(t, runner, nil)
		defer cleanup()

		for i := 1; i <= 4; i++ {
			enqueueSmallTestJob(t, a, transfer.JobID(fmt.Sprintf("pause-%d", i)))
		}
		select {
		case <-started:
		case <-time.After(5 * time.Second):
			t.Fatal("no job started before PauseAll")
		}

		if err := a.PauseAllJobs(); err != nil {
			t.Fatalf("PauseAllJobs() error = %v", err)
		}
		Shutdown(a, context.Background())

		if notices := getNotices(); len(notices) != 0 {
			t.Fatalf("notices after PauseAll = %d (%+v), want 0", len(notices), notices)
		}
	})

	t.Run("ProducerGapSingleNotification", func(t *testing.T) {
		var a *App
		var finished atomic.Int32
		runner := func(ctx context.Context, job *transfer.Job, _ func(int64)) error {
			defer finished.Add(1)
			return completeTestJob(ctx, a, job.ID)
		}

		var getNotices func() []queueNotice
		var cleanup func()
		a, getNotices, cleanup = newQueueCompletionHarness(t, runner, nil)
		defer cleanup()

		endProducer := a.manager.BeginBatchProducer()
		enqueueSmallTestJob(t, a, "gap-1")
		waitUntil(t, 5*time.Second, "gap-1 to finish while producer still open", func() bool {
			return finished.Load() == 1 && !a.manager.HasRunnable()
		})
		if got := len(getNotices()); got != 0 {
			t.Fatalf("notices during producer gap = %d, want 0", got)
		}

		enqueueSmallTestJob(t, a, "gap-2")
		endProducer()

		waitUntil(t, 5*time.Second, "gap-2 to finish", func() bool {
			return finished.Load() == 2 && !a.manager.HasRunnable()
		})
		Shutdown(a, context.Background())

		notices := getNotices()
		if len(notices) != 1 {
			t.Fatalf("notices across producer gap = %d (%+v), want 1", len(notices), notices)
		}
		want := transfer.QueueDrainSummary{Generation: 1, Completed: 2}
		if notices[0].summary != want {
			t.Fatalf("summary = %+v, want %+v", notices[0].summary, want)
		}
	})

	t.Run("DisabledSoundAndDisabledNotify", func(t *testing.T) {
		var a *App
		var finished atomic.Int32
		runner := func(ctx context.Context, job *transfer.Job, _ func(int64)) error {
			defer finished.Add(1)
			return completeTestJob(ctx, a, job.ID)
		}

		var getNotices func() []queueNotice
		var cleanup func()
		a, getNotices, cleanup = newQueueCompletionHarness(t, runner, nil)
		defer cleanup()

		prefs := a.GetPreferences()
		prefs.NotifyOnQueueComplete = true
		prefs.PlaySoundOnQueueComplete = false
		if err := a.SavePreferences(prefs); err != nil {
			t.Fatalf("SavePreferences(sound off) = %v", err)
		}

		enqueueSmallTestJob(t, a, "snd-1")
		enqueueSmallTestJob(t, a, "snd-2")
		waitUntil(t, 5*time.Second, "first batch notice with sound off", func() bool {
			return len(getNotices()) == 1
		})
		if notices := getNotices(); notices[0].playSound {
			t.Fatal("playSound = true when PlaySoundOnQueueComplete is false")
		}

		prefs.NotifyOnQueueComplete = false
		if err := a.SavePreferences(prefs); err != nil {
			t.Fatalf("SavePreferences(notify off) = %v", err)
		}
		enqueueSmallTestJob(t, a, "snd-3")
		waitUntil(t, 5*time.Second, "snd-3 to finish", func() bool {
			return finished.Load() == 3 && !a.manager.HasRunnable()
		})
		Shutdown(a, context.Background())

		if notices := getNotices(); len(notices) != 1 {
			t.Fatalf("notices after disabling notify = %d, want 1", len(notices))
		}
	})

	t.Run("DuplicateSnapshotsIdempotent", func(t *testing.T) {
		var a *App
		runner := func(ctx context.Context, job *transfer.Job, _ func(int64)) error {
			return completeTestJob(ctx, a, job.ID)
		}

		var getNotices func() []queueNotice
		var cleanup func()
		a, getNotices, cleanup = newQueueCompletionHarness(t, runner, nil)
		defer cleanup()

		enqueueSmallTestJob(t, a, "dup-1")
		enqueueSmallTestJob(t, a, "dup-2")
		waitUntil(t, 5*time.Second, "initial drain notice", func() bool {
			return len(getNotices()) == 1
		})

		// Replay duplicate Completed snapshots and duplicate generation drain.
		a.publishTransfer(transfer.TelemetrySnapshot{JobID: "dup-1", State: transfer.StateCompleted})
		a.publishTransfer(transfer.TelemetrySnapshot{JobID: "dup-2", State: transfer.StateCompleted})
		a.handleQueueDrain(getNotices()[0].summary)
		Shutdown(a, context.Background())

		if notices := getNotices(); len(notices) != 1 {
			t.Fatalf("notices after duplicate snapshots = %d, want 1", len(notices))
		}
		if stats := a.GetLifetimeStats(); stats.TotalFiles != 2 {
			t.Fatalf("TotalFiles = %d, want 2", stats.TotalFiles)
		}
	})

	t.Run("NewBatchStartedBeforeOldNotificationArrives", func(t *testing.T) {
		sinkEntered := make(chan struct{})
		unblockSink := make(chan struct{})
		var enterOnce sync.Once
		var batch1Done atomic.Int32
		var batch2Done atomic.Int32

		var a *App
		runner := func(ctx context.Context, job *transfer.Job, _ func(int64)) error {
			if err := a.manager.Transition(ctx, job.ID, transfer.StateTransferring, "", ""); err != nil {
				return err
			}
			if job.ID == "b2-fail" {
				defer batch2Done.Add(1)
				return errors.New("batch 2 failure")
			}
			defer batch1Done.Add(1)
			if err := a.manager.Transition(ctx, job.ID, transfer.StateVerifying, "", ""); err != nil {
				return err
			}
			return a.manager.Transition(ctx, job.ID, transfer.StateCompleted, "", "")
		}

		var getNotices func() []queueNotice
		var cleanup func()
		a, getNotices, cleanup = newQueueCompletionHarness(t, runner, func(_ string, _ ...any) {
			enterOnce.Do(func() {
				close(sinkEntered)
				<-unblockSink
			})
		})
		defer cleanup()

		// Batch 1 (generation 1): 2 jobs complete while the sink is blocked.
		enqueueSmallTestJob(t, a, "b1-1")
		enqueueSmallTestJob(t, a, "b1-2")
		select {
		case <-sinkEntered:
		case <-time.After(5 * time.Second):
			t.Fatal("sink never entered")
		}
		waitUntil(t, 5*time.Second, "batch 1 to drain while sink blocked", func() bool {
			return batch1Done.Load() == 2 && !a.manager.HasRunnable()
		})

		// Start Batch 2 (generation 2, failing) BEFORE Batch 1's notification is delivered.
		enqueueSmallTestJob(t, a, "b2-fail")
		waitUntil(t, 5*time.Second, "batch 2 to finish failing while sink still blocked", func() bool {
			return batch2Done.Load() == 1 && !a.manager.HasRunnable()
		})

		// Unblock sink and drain everything.
		close(unblockSink)
		Shutdown(a, context.Background())

		notices := getNotices()
		if len(notices) != 1 {
			t.Fatalf("notices = %d (%+v), want 1 (gen 1 only)", len(notices), notices)
		}
		want := transfer.QueueDrainSummary{Generation: 1, Completed: 2}
		if notices[0].summary != want {
			t.Fatalf("summary = %+v, want %+v", notices[0].summary, want)
		}
	})
}

func TestPartialBatchAdmissionSuppressesFalseSuccess(t *testing.T) {
	ctx := context.Background()

	runMixed := func(t *testing.T, order []string, wantErrs int) {
		t.Helper()
		var a *App
		var finished atomic.Int32
		runner := func(rctx context.Context, job *transfer.Job, _ func(int64)) error {
			defer finished.Add(1)
			return completeTestJob(rctx, a, job.ID)
		}
		var getNotices func() []queueNotice
		var cleanup func()
		a, getNotices, cleanup = newQueueCompletionHarness(t, runner, nil)
		defer cleanup()
		publishSyntheticAccount(t, a, "principal-A", "tok-A")

		res, err := a.EnqueueUploadBatch(order, "root")
		if err != nil {
			t.Fatalf("EnqueueUploadBatch() = %v", err)
		}
		if len(res.Jobs) != 1 || len(res.Errors) != wantErrs {
			t.Fatalf("batch result = (jobs=%d, errs=%d), want (1, %d)", len(res.Jobs), len(res.Errors), wantErrs)
		}
		waitUntil(t, 5*time.Second, "admitted job to complete", func() bool {
			return finished.Load() == 1 && !a.manager.HasRunnable()
		})
		Shutdown(a, ctx)

		if notices := getNotices(); len(notices) != 0 {
			t.Fatalf("mixed batch emitted false success notice: %+v", notices)
		}
		if stats := a.GetLifetimeStats(); stats.TotalFiles != 1 {
			t.Fatalf("TotalFiles = %d, want 1 (completed job stats preserved)", stats.TotalFiles)
		}
	}

	t.Run("ValidThenMissing", func(t *testing.T) {
		dir := t.TempDir()
		valid := filepath.Join(dir, "valid.bin")
		if err := os.WriteFile(valid, []byte("ok"), 0o600); err != nil {
			t.Fatal(err)
		}
		missing := filepath.Join(dir, "missing.bin")
		runMixed(t, []string{valid, missing}, 1)
	})

	t.Run("MissingThenValid", func(t *testing.T) {
		dir := t.TempDir()
		valid := filepath.Join(dir, "valid.bin")
		if err := os.WriteFile(valid, []byte("ok"), 0o600); err != nil {
			t.Fatal(err)
		}
		missing := filepath.Join(dir, "missing.bin")
		runMixed(t, []string{missing, valid}, 1)
	})

	t.Run("AllRejectedDoesNotPoisonLaterSuccessfulBatch", func(t *testing.T) {
		dir := t.TempDir()
		valid := filepath.Join(dir, "clean.bin")
		if err := os.WriteFile(valid, []byte("ok"), 0o600); err != nil {
			t.Fatal(err)
		}
		missing1 := filepath.Join(dir, "m1.bin")
		missing2 := filepath.Join(dir, "m2.bin")

		var a *App
		var finished atomic.Int32
		runner := func(rctx context.Context, job *transfer.Job, _ func(int64)) error {
			defer finished.Add(1)
			return completeTestJob(rctx, a, job.ID)
		}
		var getNotices func() []queueNotice
		var cleanup func()
		a, getNotices, cleanup = newQueueCompletionHarness(t, runner, nil)
		defer cleanup()
		publishSyntheticAccount(t, a, "principal-A", "tok-A")

		prefs := a.GetPreferences()
		prefs.NotifyOnQueueComplete = true
		prefs.PlaySoundOnQueueComplete = false
		if err := a.SavePreferences(prefs); err != nil {
			t.Fatal(err)
		}

		// Batch 1: all rejected.
		r1, err := a.EnqueueUploadBatch([]string{missing1, missing2}, "root")
		if err != nil || len(r1.Jobs) != 0 || len(r1.Errors) != 2 {
			t.Fatalf("all-rejected batch = (%+v, %v), want 0 jobs and 2 errors", r1, err)
		}
		if len(getNotices()) != 0 {
			t.Fatalf("all-rejected batch emitted notice: %+v", getNotices())
		}

		// Batch 2: clean batch must succeed and emit 1 notice with playSound=false.
		r2, err := a.EnqueueUploadBatch([]string{valid}, "root")
		if err != nil || len(r2.Jobs) != 1 || len(r2.Errors) != 0 {
			t.Fatalf("later clean batch = (%+v, %v), want 1 job and 0 errors", r2, err)
		}
		waitUntil(t, 5*time.Second, "later clean batch to finish", func() bool {
			return finished.Load() == 1 && len(getNotices()) == 1
		})
		Shutdown(a, ctx)

		notices := getNotices()
		if len(notices) != 1 {
			t.Fatalf("notices = %d, want 1", len(notices))
		}
		want := transfer.QueueDrainSummary{Generation: 1, Completed: 1}
		if notices[0].summary != want || notices[0].playSound {
			t.Fatalf("notice = %+v, want summary=%+v playSound=false", notices[0], want)
		}
	})

	t.Run("OverlappingBatchesAndDelayedSink", func(t *testing.T) {
		dir := t.TempDir()
		f1 := filepath.Join(dir, "f1.bin")
		f2 := filepath.Join(dir, "f2.bin")
		f3 := filepath.Join(dir, "f3.bin")
		for _, p := range []string{f1, f2, f3} {
			if err := os.WriteFile(p, []byte("ok"), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		missing := filepath.Join(dir, "absent.bin")

		sinkEntered := make(chan struct{})
		unblockSink := make(chan struct{})
		var enterOnce sync.Once
		var finished atomic.Int32

		var a *App
		runner := func(rctx context.Context, job *transfer.Job, _ func(int64)) error {
			defer finished.Add(1)
			return completeTestJob(rctx, a, job.ID)
		}
		var getNotices func() []queueNotice
		var cleanup func()
		a, getNotices, cleanup = newQueueCompletionHarness(t, runner, func(_ string, _ ...any) {
			enterOnce.Do(func() {
				close(sinkEntered)
				<-unblockSink
			})
		})
		defer cleanup()
		publishSyntheticAccount(t, a, "principal-A", "tok-A")

		// Hold producer open across overlapping mixed batch + second batch.
		endOuter := a.manager.BeginBatchProducer()
		if _, err := a.EnqueueUploadBatch([]string{f1, missing}, "root"); err != nil {
			t.Fatal(err)
		}
		if _, err := a.EnqueueUploadBatch([]string{f2}, "root"); err != nil {
			t.Fatal(err)
		}
		endOuter()

		<-sinkEntered
		waitUntil(t, 5*time.Second, "overlapping mixed generation to drain", func() bool {
			return finished.Load() == 2 && !a.manager.HasRunnable()
		})

		// Start a later clean batch (gen 2) while sink is still delayed.
		if _, err := a.EnqueueUploadBatch([]string{f3}, "root"); err != nil {
			t.Fatal(err)
		}
		waitUntil(t, 5*time.Second, "gen 2 to drain", func() bool {
			return finished.Load() == 3 && !a.manager.HasRunnable()
		})

		close(unblockSink)
		Shutdown(a, ctx)

		notices := getNotices()
		if len(notices) != 1 {
			t.Fatalf("notices = %d (%+v), want 1 (gen 2 only)", len(notices), notices)
		}
		want := transfer.QueueDrainSummary{Generation: 2, Completed: 1}
		if notices[0].summary != want {
			t.Fatalf("summary = %+v, want %+v", notices[0].summary, want)
		}
	})
}
