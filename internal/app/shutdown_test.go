package app

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/KnightChaser/gdtm/internal/transfer"
)

func TestRejectedEnqueueLeavesNoJob(t *testing.T) {
	a, _ := newTestApp(t)
	a.manager.Shutdown()
	path := filepath.Join(t.TempDir(), "file")
	must(t, os.WriteFile(path, []byte("data"), 0600))
	if _, err := a.EnqueueUpload(path, "root"); err == nil {
		t.Fatal("accepted upload after stop")
	}
	jobs, err := a.store.ListJobs(context.Background())
	must(t, err)
	if len(jobs) != 0 {
		t.Fatal("rejected enqueue left a durable queued job")
	}
}

func TestShutdownAndRestartRecoverPausedJobs(t *testing.T) {
	a, path := newTestApp(t)
	ctx := context.Background()
	var puts, creates atomic.Int32
	entered, aborted := make(chan struct{}), make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/files/generateIds":
			fmt.Fprint(w, `{"ids":["file"]}`)
		case "/files":
			creates.Add(1)
			w.Header().Set("Location", "http://"+r.Host+"/session")
		case "/session":
			if r.Method != "PUT" || puts.Add(1) != 1 {
				t.Error("unexpected extra request")
				w.WriteHeader(400)
				return
			}
			if _, err := io.Copy(io.Discard, r.Body); err != nil {
				t.Error(err)
			}
			close(entered)
			select {
			case <-r.Context().Done():
				close(aborted)
			case <-time.After(8 * time.Second):
				t.Error("request still active")
			}
		default:
			t.Error("unexpected path")
			w.WriteHeader(400)
		}
	}))
	defer server.Close()
	a.driveCli.BaseURL = server.URL
	a.driveCli.UploadBaseURL = server.URL
	file := filepath.Join(t.TempDir(), "file")
	must(t, os.WriteFile(file, []byte("abcdefgh"), 0600))
	enqueue := func() string { v, err := a.EnqueueUpload(file, "root"); must(t, err); return v.ID }
	ids := []string{enqueue()}
	wait := func(ch <-chan struct{}) {
		select {
		case <-ch:
		case <-time.After(6 * time.Second):
			t.Fatal("shutdown barrier timed out")
		}
	}
	wait(entered)
	ids = append(ids, enqueue(), enqueue())
	var group sync.WaitGroup
	for range 3 {
		group.Go(func() { Shutdown(a, ctx) })
	}
	wait(aborted)
	joined := make(chan struct{})
	go func() { group.Wait(); close(joined) }()
	wait(joined)
	if puts.Load() != 1 || creates.Load() != 1 {
		t.Fatal("shutdown started another transfer")
	}
	b := NewApp()
	b.protector = testSecrets{}
	must(t, b.initWithDBPath(ctx, path))
	defer Shutdown(b, ctx)
	for _, id := range ids {
		j, err := b.store.GetJob(ctx, transfer.JobID(id))
		must(t, err)
		if j.State != transfer.StatePaused || j.ConfirmedOffset != 0 {
			t.Errorf("restart got %s/%d", j.State, j.ConfirmedOffset)
		}
	}
}

func TestRemoveDuringFinalNotification(t *testing.T) {
	a, _ := newTestApp(t)
	ctx := context.Background()
	entered, release, exited := make(chan struct{}), make(chan struct{}), make(chan struct{})
	var unblock sync.Once
	defer unblock.Do(func() { close(release) })
	a.ctx = ctx
	a.emit = func(_ context.Context, _ string, args ...any) {
		e := args[0].(transferEvent)
		if e.State == transfer.StateFailedRecoverable {
			close(entered)
			select {
			case <-release:
			case <-time.After(6 * time.Second):
				t.Error("blocked notification")
			}
			close(exited)
		}
	}
	j := seedJob(t, a, "missing", transfer.StateQueued)
	must(t, a.manager.Enqueue(j))
	select {
	case <-entered:
	case <-time.After(6 * time.Second):
		t.Fatal("missing final notification")
	}
	removed := make(chan error, 1)
	go func() { removed <- a.RemoveJob(string(j.ID)) }()
	select {
	case err := <-removed:
		must(t, err)
	case <-time.After(3 * time.Second):
		t.Fatal("remove waited for its own notification")
	}
	unblock.Do(func() { close(release) })
	<-exited
	a.manager.Shutdown()
	jobs, err := a.ListJobs()
	must(t, err)
	if _, ok := a.manager.GetJob(j.ID); ok || len(jobs) != 0 {
		t.Fatal("late notification restored deleted job")
	}
}

// Hold the app read boundary so Queued and the final checkpoint are
// pending together. A stale event must not borrow the later final state.
func TestDelayedNotificationsDropSupersededStates(t *testing.T) {
	a, _ := newTestApp(t)
	a.manager.Shutdown()
	ctx := context.Background()
	finished := make(chan struct{})
	var finals atomic.Int32
	a.ctx = ctx
	a.emit = func(_ context.Context, _ string, args ...any) {
		if args[0].(transferEvent).State == transfer.StateCompleted {
			finals.Add(1)
		}
	}
	a.manager = transfer.NewPersistentManager(a.store, nil, func(c context.Context, j *transfer.Job, _ func(int64)) error {
		defer close(finished)
		for _, state := range []transfer.State{transfer.StatePreparing, transfer.StateVerifying, transfer.StateCompleted} {
			if err := a.manager.Transition(c, j.ID, state, "", ""); err != nil {
				return err
			}
		}
		return nil
	}, a.publishTransfer)
	j := seedJob(t, a, "delayed", transfer.StateQueued)
	a.viewMu.Lock()
	err := a.manager.Enqueue(j)
	select {
	case <-finished:
	case <-time.After(4 * time.Second):
		a.viewMu.Unlock()
		t.Fatal("notification stopped worker")
	}
	a.viewMu.Unlock()
	must(t, err)
	a.manager.Shutdown()
	if got := finals.Load(); got != 1 {
		t.Errorf("published completion %d times", got)
	}
}

// A Cancelled notification can arrive before the session DELETE finishes.
// Removal must not discard the checkpoint needed to finish that cleanup.
func TestRemoveDuringRemoteSessionAbort(t *testing.T) {
	a, _ := newTestApp(t)
	ctx := context.Background()
	entered, release := make(chan struct{}), make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "DELETE" {
			t.Error("expected DELETE")
		}
		close(entered)
		select {
		case <-release:
		case <-time.After(4 * time.Second):
			t.Error("stalled DELETE")
		}
		w.WriteHeader(204)
	}))
	defer srv.Close()
	j := seedJob(t, a, "abort", transfer.StatePaused)
	must(t, a.store.SaveEncryptedSessionURI(ctx, j.ID, []byte(srv.URL), time.Now()))
	cancelled, removed := make(chan error, 1), make(chan error, 1)
	go func() { cancelled <- a.CancelJob("abort") }()
	select {
	case <-entered:
	case <-time.After(4 * time.Second):
		t.Fatal("no DELETE")
	}
	go func() { removed <- a.RemoveJob("abort") }()
	select {
	case err := <-removed:
		close(release)
		t.Errorf("removal overtook session cleanup: %v", err)
		if err := <-cancelled; err != nil {
			t.Errorf("lost cleanup checkpoint: %v", err)
		}
		return
	case <-time.After(100 * time.Millisecond):
		close(release)
	}
	must(t, <-cancelled)
	must(t, <-removed)
	if _, ok := a.manager.GetJob(j.ID); ok {
		t.Error("deleted job retained")
	}
}
