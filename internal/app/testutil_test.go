package app

import (
	"context"
	"database/sql"
	"path/filepath"
	"testing"
	"time"

	"github.com/KnightChaser/gdtm/internal/transfer"
)

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatalf("unexpected %T", err)
	}
}

func newTestApp(t *testing.T) (*App, string) {
	path := filepath.Join(t.TempDir(), "jobs.db")
	a := NewApp()
	a.protector = testSecrets{}
	ctx := context.Background()
	must(t, a.initWithDBPath(ctx, path))
	t.Cleanup(func() { Shutdown(a, ctx) })
	must(t, a.store.SaveSecret(ctx, "oauth_account", []byte(`{"ID":"a1"}`)))
	must(t, a.store.SaveSecret(ctx, "oauth_token", []byte(`{"access_token":"fixture"}`)))
	return a, path
}

func assertJob(t *testing.T, a *App, id string, want transfer.State) {
	t.Helper()
	j, ok := a.manager.GetJob(transfer.JobID(id))
	db, err := a.store.GetJob(context.Background(), transfer.JobID(id))
	must(t, err)
	list, err := a.ListJobs()
	must(t, err)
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

func seedJob(t *testing.T, a *App, id string, state transfer.State) *transfer.Job {
	now := time.Now()
	j := &transfer.Job{ID: transfer.JobID(id), Direction: transfer.DirectionUpload, AccountID: "a1", LocalPath: filepath.Join(t.TempDir(), "missing"), OriginalName: "file", TotalBytes: 1024, ChunkSize: chunk, State: state, CreatedAt: now, UpdatedAt: now}
	must(t, a.store.CreateJob(context.Background(), j))
	return j
}

func denyStateTransition(t *testing.T, a *App, state string) {
	must(t, a.store.WithTx(context.Background(), func(tx *sql.Tx) error {
		_, err := tx.Exec("CREATE TRIGGER deny BEFORE UPDATE OF state ON jobs WHEN NEW.state='" + state + "' BEGIN SELECT RAISE(ABORT,'rejected'); END")
		return err
	}))
}
