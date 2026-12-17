package app

import (
	"context"
	"database/sql"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"

	"github.com/KnightChaser/gdtm/internal/transfer"
)

func mustR02(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatalf("unexpected %T", err)
	}
}

func appR02(t *testing.T) (*App, string) {
	path := filepath.Join(t.TempDir(), "jobs.db")
	a := NewApp()
	a.protector = testSecrets{}
	ctx := context.Background()
	mustR02(t, a.InitWithDBPath(ctx, path))
	t.Cleanup(func() { Shutdown(a, ctx) })
	mustR02(t, a.store.SaveSecret(ctx, "oauth_account", []byte(`{"ID":"a1"}`)))
	mustR02(t, a.store.SaveSecret(ctx, "oauth_token", []byte(`{"access_token":"fixture"}`)))
	return a, path
}

func assertJob(t *testing.T, a *App, id string, want transfer.State) {
	t.Helper()
	j, ok := a.manager.GetJob(transfer.JobID(id))
	db, err := a.store.GetJob(context.Background(), transfer.JobID(id))
	mustR02(t, err)
	list, err := a.ListJobs()
	mustR02(t, err)
	var state string
	for _, v := range list {
		if v.ID == id {
			state = v.State
		}
	}
	if !ok || j.State != want || db.State != want || state != string(want) || j.ConfirmedOffset != db.ConfirmedOffset {
		var mem transfer.State
		if ok {
			mem = j.State
		}
		t.Errorf("memory=%s db=%s list=%s want %s", mem, db.State, state, want)
	}
}

func seedR02(t *testing.T, a *App, id string, state transfer.State) *transfer.Job {
	now := time.Now()
	j := &transfer.Job{ID: transfer.JobID(id), Direction: transfer.DirectionUpload, AccountID: "a1", LocalPath: filepath.Join(t.TempDir(), "missing"), OriginalName: "file", TotalBytes: 1024, ChunkSize: chunk, State: state, CreatedAt: now, UpdatedAt: now}
	mustR02(t, a.store.CreateJob(context.Background(), j))
	return j
}

func denyR02(t *testing.T, a *App, state string) {
	mustR02(t, a.store.WithTx(context.Background(), func(tx *sql.Tx) error {
		_, err := tx.Exec("CREATE TRIGGER deny BEFORE UPDATE OF state ON jobs WHEN NEW.state='" + state + "' BEGIN SELECT RAISE(ABORT,'rejected'); END")
		return err
	}))
}

func TestR02Recovery(t *testing.T) {
	for _, reject := range []bool{false, true} {
		a, path := appR02(t)
		seedR02(t, a, "q", transfer.StateQueued)
		seedR02(t, a, "c", transfer.StateCancelling)
		seedR02(t, a, "done", transfer.StateCancelled)
		if reject {
			denyR02(t, a, "Paused")
		}
		b := NewApp()
		err := b.InitWithDBPath(context.Background(), path)
		if err == nil {
			defer Shutdown(b, context.Background())
		}
		if reject {
			if !errors.Is(err, transfer.ErrRecoveryRequired) || b.manager != nil {
				t.Error("startup accepted failed recovery")
			}
			continue
		}
		mustR02(t, err)
		for id, want := range map[string]transfer.State{"q": transfer.StatePaused, "c": transfer.StateCancelled, "done": transfer.StateCancelled} {
			j, e := b.store.GetJob(context.Background(), transfer.JobID(id))
			mustR02(t, e)
			if j.State != want {
				t.Errorf("%s got %s want %s", id, j.State, want)
			}
		}
	}
}

func TestR02AccountAndExpiry(t *testing.T) {
	a, _ := appR02(t)
	ctx := context.Background()
	j := seedR02(t, a, "account", transfer.StateQueued)
	mustR02(t, a.store.SaveSecret(ctx, "oauth_account", []byte(`{"ID":"other"}`)))
	mustR02(t, a.manager.Enqueue(j))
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
	seedR02(t, a, "expired", transfer.StatePreparing)
	mustR02(t, a.store.UpdateJobState(ctx, "expired", transfer.StateActionRequired, "session_expired", "expired"))
	mustR02(t, a.store.SaveSecret(ctx, "oauth_account", []byte(`{"ID":"a1"}`)))
	if !errors.Is(a.ResumeJob("expired"), transfer.ErrInvalidTransition) {
		t.Error("expired session resumed")
	}
	mustR02(t, a.ResumeJob("account"))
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

func TestR02Download(t *testing.T) {
	for _, action := range []string{"pause", "cancel", "reject", "shutdown"} {
		t.Run(action, func(t *testing.T) {
			a, _ := appR02(t)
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
			mustR02(t, err)
			select {
			case <-held:
			case <-time.After(4 * time.Second):
				t.Fatal("download timeout")
			}
			q := seedR02(t, a, "queued", transfer.StateQueued)
			mustR02(t, a.manager.Enqueue(q))
			mustR02(t, a.PauseJob("queued"))
			mustR02(t, a.PauseJob("queued"))
			assertJob(t, a, "queued", transfer.StatePaused)
			if action == "reject" {
				denyR02(t, a, "Queued")
				if !errors.Is(a.ResumeJob("queued"), transfer.ErrRecoveryRequired) {
					t.Error("resumed despite DB rejection")
				}
				assertJob(t, a, "queued", transfer.StatePaused)
			} else {
				mustR02(t, a.ResumeJob("queued"))
				if !errors.Is(a.ResumeJob("queued"), transfer.ErrInvalidTransition) {
					t.Error("duplicate resume not rejected explicitly")
				}
				mustR02(t, a.PauseJob("queued"))
			}
			switch action {
			case "cancel":
				mustR02(t, a.CancelJob(v.ID))
				mustR02(t, a.CancelJob(v.ID))
				assertJob(t, a, v.ID, transfer.StateCancelled)
			case "shutdown":
				a.manager.Shutdown()
				assertJob(t, a, v.ID, transfer.StatePaused)
				db, e := a.store.GetJob(context.Background(), transfer.JobID(v.ID))
				mustR02(t, e)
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
				mustR02(t, a.PauseJob(v.ID))
				assertJob(t, a, v.ID, transfer.StatePaused)
			}
		})
	}
}
