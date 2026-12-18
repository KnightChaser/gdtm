package app

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/KnightChaser/gdtm/internal/transfer"
)

func TestStartupRecoveryAndRejectedTransactions(t *testing.T) {
	for _, reject := range []bool{false, true} {
		a, path := newTestApp(t)
		seedJob(t, a, "q", transfer.StateQueued)
		seedJob(t, a, "c", transfer.StateCancelling)
		seedJob(t, a, "done", transfer.StateCancelled)
		if reject {
			denyStateTransition(t, a, "Paused")
		}
		b := NewApp()
		err := b.initWithDBPath(context.Background(), path)
		if err == nil {
			defer Shutdown(b, context.Background())
		}
		if reject {
			if !errors.Is(err, transfer.ErrRecoveryRequired) || b.manager != nil {
				t.Error("startup accepted failed recovery")
			}
			continue
		}
		must(t, err)
		for id, want := range map[string]transfer.State{"q": transfer.StatePaused, "c": transfer.StateCancelled, "done": transfer.StateCancelled} {
			j, e := b.store.GetJob(context.Background(), transfer.JobID(id))
			must(t, e)
			if j.State != want {
				t.Errorf("%s got %s want %s", id, j.State, want)
			}
		}
	}
}

func TestAccountMismatchAndExpiredSessionResume(t *testing.T) {
	a, _ := newTestApp(t)
	ctx := context.Background()
	j := seedJob(t, a, "account", transfer.StateQueued)
	must(t, a.store.SaveSecret(ctx, "oauth_account", []byte(`{"ID":"other"}`)))
	must(t, a.manager.Enqueue(j))
	deadline := time.Now().Add(4 * time.Second)
	for {
		m, _ := a.manager.GetJob(j.ID)
		if m.State == transfer.StateActionRequired || m.State == transfer.StateFailedRecoverable {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("runner timeout")
		}
		time.Sleep(time.Millisecond)
	}
	assertJob(t, a, "account", transfer.StateActionRequired)
	if a.ResumeJob("account") == nil {
		t.Error("wrong account resumed")
	}
	seedJob(t, a, "expired", transfer.StatePreparing)
	must(t, a.store.UpdateJobState(ctx, "expired", transfer.StateActionRequired, "session_expired", "expired"))
	must(t, a.store.SaveSecret(ctx, "oauth_account", []byte(`{"ID":"a1"}`)))
	if !errors.Is(a.ResumeJob("expired"), transfer.ErrInvalidTransition) {
		t.Error("expired session resumed")
	}
	must(t, a.ResumeJob("account"))
	deadline = time.Now().Add(4 * time.Second)
	for {
		m, _ := a.manager.GetJob(j.ID)
		if m.State == transfer.StateFailedRecoverable {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("missing file did not produce recoverable failure")
		}
		time.Sleep(time.Millisecond)
	}
	assertJob(t, a, "account", transfer.StateFailedRecoverable)
}

func TestDownloadLifecyclePauseCancelShutdown(t *testing.T) {
	for _, action := range []string{"pause", "cancel", "reject", "shutdown"} {
		t.Run(action, func(t *testing.T) {
			a, _ := newTestApp(t)
			held := make(chan struct{})
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Query().Get("alt") != "media" {
					io.WriteString(w, `{"id":"f1","name":"file.bin","size":"1024","capabilities":{"canDownload":true}}`)
					return
				}
				close(held)
				select {
				case <-r.Context().Done():
				case <-time.After(6 * time.Second):
					t.Error("HTTP cancellation timeout")
				}
			}))
			defer srv.Close()
			a.driveCli.BaseURL = srv.URL
			v, err := a.EnqueueDownload("f1", t.TempDir())
			must(t, err)
			select {
			case <-held:
			case <-time.After(4 * time.Second):
				t.Fatal("download timeout")
			}
			q := seedJob(t, a, "queued", transfer.StateQueued)
			must(t, a.manager.Enqueue(q))
			must(t, a.PauseJob("queued"))
			must(t, a.PauseJob("queued"))
			assertJob(t, a, "queued", transfer.StatePaused)
			if action == "reject" {
				denyStateTransition(t, a, "Queued")
				if !errors.Is(a.ResumeJob("queued"), transfer.ErrRecoveryRequired) {
					t.Error("resumed despite DB rejection")
				}
				assertJob(t, a, "queued", transfer.StatePaused)
			} else {
				must(t, a.ResumeJob("queued"))
				if !errors.Is(a.ResumeJob("queued"), transfer.ErrInvalidTransition) {
					t.Error("duplicate resume not rejected explicitly")
				}
				must(t, a.PauseJob("queued"))
			}
			switch action {
			case "cancel":
				must(t, a.CancelJob(v.ID))
				must(t, a.CancelJob(v.ID))
				assertJob(t, a, v.ID, transfer.StateCancelled)
			case "shutdown":
				a.manager.Shutdown()
				assertJob(t, a, v.ID, transfer.StatePaused)
				db, e := a.store.GetJob(context.Background(), transfer.JobID(v.ID))
				must(t, e)
				if db.State != transfer.StatePaused {
					t.Errorf("shutdown left %s", db.State)
				}
			case "reject":
				if a.PauseJob(v.ID) == nil {
					assertJob(t, a, v.ID, transfer.StatePaused)
				} else {
					t.Error("unrelated trigger blocked pause")
				}
			default:
				must(t, a.PauseJob(v.ID))
				assertJob(t, a, v.ID, transfer.StatePaused)
			}
		})
	}
}
