package app

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/rand"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/KnightChaser/gdtm/internal/checkpoint"
	"github.com/KnightChaser/gdtm/internal/transfer"
)

const chunk = 4 << 20

type testSecrets struct{}

func (testSecrets) Protect(b []byte) ([]byte, error) { return bytes.Clone(b), nil }

func (testSecrets) Unprotect(b []byte) ([]byte, error) { return bytes.Clone(b), nil }

func TestUploadConfirmedProgress(t *testing.T) { exerciseUpload(t, false, 0, true, false) }

func TestUploadProbeRollback(t *testing.T) { exerciseUpload(t, false, -(1 << 20), false, false) }

func TestUploadPauseAndResume(t *testing.T) {
	for _, restart := range []bool{false, true} {
		for _, keep := range []int{0, 1 << 20} {
			t.Run(fmt.Sprintf("restart=%t/keep=%d", restart, keep), func(t *testing.T) { exerciseUpload(t, restart, keep, false, false) })
		}
	}
}

func exerciseUpload(t *testing.T, restart bool, keep int, progress, single bool) {
	runUploadCase(t, restart, keep, progress, single, "")
}

func TestUploadCancel(t *testing.T) { runUploadCase(t, false, 0, false, false, "cancel") }

func TestUploadCancelBeforeCommit(t *testing.T) { runUploadCase(t, false, 0, false, true, "before") }

func TestUploadCheckpointRefusal(t *testing.T) { runUploadCase(t, false, 0, false, true, "checkpoint") }

func TestUploadCommitWinsOverCancel(t *testing.T) { runUploadCase(t, false, 0, false, false, "committed") }

func TestUploadRejectedPause(t *testing.T) { runUploadCase(t, false, 0, false, false, "reject") }

func runUploadCase(t *testing.T, restart bool, keep int, progress, single bool, action string) {
	ctx := context.Background()
	dir := t.TempDir()
	path := filepath.Join(dir, "jobs.db")
	src := filepath.Join(dir, "data")
	total := 10<<20 + 17
	if single {
		total = chunk
	}
	data := make([]byte, total)
	rand.New(rand.NewSource(17)).Read(data)
	check := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatalf("unexpected %T", err)
		}
	}
	check(os.WriteFile(src, data, 0600))
	held, release, exited := make(chan struct{}), make(chan struct{}), make(chan struct{})
	cancelled := make(chan struct{})
	var active atomic.Int32
	var resumed atomic.Bool
	var mu sync.Mutex
	var remote []byte
	var puts, creates, probes int
	pause := !progress && !single && action != "committed"
	committed, finish := make(chan struct{}), make(chan struct{})
	var deletes int
	// Serialize the simulated session, including the partial request.
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		cr := r.Header.Get("Content-Range")
		status := 0
		defer func() { t.Logf("server j1 %s %s status=%d durable=%d (0=no reply)", r.Method, cr, status, len(remote)) }()
		reject := func() { status = 400; w.WriteHeader(status); t.Error("invalid request or noncontiguous range") }
		switch r.Method {
		case "DELETE":
			deletes++
			if (action != "cancel" && action != "before") || r.URL.Path != "/session" {
				reject()
				return
			}
			status = 204
			w.WriteHeader(status)
			return
		case "GET":
			if r.URL.Path != "/files/generateIds" {
				reject()
				return
			}
			status = 200
			io.WriteString(w, `{"ids":["f1"]}`)
			return
		case "POST":
			var meta struct{ ID string }
			creates++
			if r.URL.Path != "/files" || json.NewDecoder(r.Body).Decode(&meta) != nil || meta.ID != "f1" || creates != 1 {
				reject()
				return
			}
			w.Header().Set("Location", "http://"+r.Host+"/session")
			status = 200
			w.WriteHeader(status)
			return
		case "PUT":
			if r.URL.Path != "/session" {
				reject()
				return
			}
		default:
			reject()
			return
		}
		ack := func() {
			status = 308
			w.Header().Set("Range", fmt.Sprintf("bytes=0-%d", len(remote)-1))
			w.WriteHeader(status)
		}
		if cr == fmt.Sprintf("bytes */%d", total) {
			probes++
			n, err := io.Copy(io.Discard, r.Body)
			if err != nil || n != 0 || !resumed.Load() || puts != 2 || probes != 1 || len(remote) != chunk+keep {
				reject()
				return
			}
			ack()
			return
		}
		puts++
		start := len(remote)
		end := min(start+chunk, total)
		if cr != fmt.Sprintf("bytes %d-%d/%d", start, end-1, total) || (pause && puts > 2 && (!resumed.Load() || probes != 1)) {
			reject()
			return
		}
		if puts == 2 || single {
			part := make([]byte, 1<<20)
			if _, err := io.ReadFull(r.Body, part); err != nil {
				reject()
				return
			}
			if pause || action == "before" {
				if keep < 0 {
					// Simulate server rollback before the resume probe.
					remote = remote[:chunk+keep]
				} else {
					remote = append(remote, part[:keep]...)
				}
				close(held)
				defer close(exited)
				select {
				case <-cancelled:
				case <-time.After(8 * time.Second):
					t.Error("worker cancellation timeout")
				}
				return
			}
			remote = append(remote, part...)
			close(held)
			select {
			case <-release:
			case <-time.After(8 * time.Second):
				t.Error("ACK gate timeout")
				return
			}
		}
		tail, err := io.ReadAll(r.Body)
		remote = append(remote, tail...)
		if err != nil || len(remote) != end || !bytes.Equal(remote[start:], data[start:end]) {
			reject()
			return
		}
		if end < total {
			ack()
			return
		}
		status = 200
		fmt.Fprintf(w, `{"id":"f1","parents":["root"],"size":"%d","sha256Checksum":"%x"}`, total, sha256.Sum256(remote))
	}))
	defer server.Close()
	events := make(chan transfer.TelemetrySnapshot, 64)
	var run atomic.Int32
	var callbacks []int64
	// Registered before shutdown so the worker is joined before inspection.
	defer func() {
		want := []int64{chunk}
		switch {
		case action == "checkpoint" || action == "before":
			want = nil
		case action == "cancel" || action == "reject":
		case pause:
			want = append(want, int64(chunk+keep), int64(2*chunk+keep), int64(total))
		case single:
			want = []int64{int64(total)}
		default:
			want = append(want, 2*chunk, int64(total))
		}
		if !slices.Equal(callbacks, want) {
			t.Errorf("upload callbacks=%v want=%v", callbacks, want)
		}
	}()
	open := func() *App {
		a := NewApp()
		a.protector = testSecrets{}
		check(a.initWithDBPath(ctx, path))
		a.manager.Shutdown()
		a.prefs.ChunkSizeBytes = chunk
		a.driveCli.BaseURL = server.URL
		a.driveCli.UploadBaseURL = server.URL
		a.manager = transfer.NewPersistentManager(a.store, a.authSvc.ValidateAccount, func(c context.Context, j *transfer.Job, report func(int64)) error {
			active.Add(1)
			defer active.Add(-1)
			if run.Add(1) == 1 && (pause || action == "before") {
				context.AfterFunc(c, func() { close(cancelled) })
			}
			err := a.runJob(c, j, func(n int64) {
				db, err := a.store.GetJob(ctx, j.ID)
				if err != nil || db.ConfirmedOffset != n || db.CheckpointAt == nil {
					t.Error("callback before durable upload checkpoint")
				}
				callbacks = append(callbacks, n)
				report(n)
			})
			if action == "committed" && err == nil {
				close(committed)
				select {
				case <-finish:
				case <-c.Done():
				case <-time.After(6 * time.Second):
					t.Error("commit timeout")
				}
			}
			if err != nil {
				t.Logf("runner j1 run=%d cancelled=%t invalidTransition=%t", run.Load(), errors.Is(err, context.Canceled), errors.Is(err, transfer.ErrInvalidTransition))
			}
			return err
		}, func(s transfer.TelemetrySnapshot) {
			if action == "checkpoint" && s.ConfirmedBytes != 0 {
				t.Error("failed checkpoint published")
			}
			if pause && run.Load() == 2 && s.State == transfer.StateTransferring && s.ConfirmedBytes == chunk && keep != 0 {
				t.Error("transferring with stale pre-probe offset")
			}
			if s.State != transfer.StateTransferring && s.Activity != (transfer.Activity{}) {
				t.Error("activity leaked across a state transition")
			}
			if s.State == transfer.StateTransferring && run.Load() == 2 && s.ConfirmedBytes == int64(chunk+keep) && s.UsefulBPS != 0 {
				t.Error("probe correction contributed to useful throughput")
			}
			seq := run.Load()
			if s.State == transfer.StateQueued || (s.State == transfer.StateTransferring && active.Load() == 0) {
				seq++
			}
			t.Logf("app j1 run=%d %s confirmed=%d", seq, s.State, s.ConfirmedBytes)
			events <- s
		})
		return a
	}
	a := open()
	defer func() {
		if a != nil {
			Shutdown(a, ctx)
		}
	}()
	check(a.store.SaveSecret(ctx, "oauth_account", []byte(`{"ID":"a1"}`)))
	check(a.store.SaveSecret(ctx, "oauth_token", []byte(`{"access_token":"fixture"}`)))
	v, err := a.EnqueueUpload(src, "root")
	check(err)
	id := transfer.JobID(v.ID)
	wait := func(ch chan struct{}) {
		select {
		case <-ch:
		case <-time.After(10 * time.Second):
			t.Fatal("HTTP barrier timeout")
		}
	}
	observe := func(want transfer.State, offset int64) {
		timer := time.NewTimer(5 * time.Second)
		defer timer.Stop()
		for {
			select {
			case s := <-events:
				if s.JobID != id {
					t.Fatal("unexpected job")
				}
				if single && want == transfer.StateTransferring {
					if s.ConfirmedBytes != 0 {
						t.Error("premature confirmation")
					}
					if s.State == want && s.ConfirmedBytes == 0 {
						// Require measurable activity, not a duplicate state notification.
						raw, err := json.Marshal(s)
						check(err)
						var activity struct{ InFlightBytes int64 }
						check(json.Unmarshal(raw, &activity))
						if activity.InFlightBytes > 0 && activity.InFlightBytes <= chunk {
							return
						}
						continue
					}
				}
				if s.State == want && s.ConfirmedBytes == offset {
					return
				}
				if transfer.IsTerminal(s.State) || s.State == transfer.StateFailedRecoverable || s.State == transfer.StatePaused {
					t.Errorf("got %s/%d want %s/%d", s.State, s.ConfirmedBytes, want, offset)
					return
				}
			case <-timer.C:
				if single && want == transfer.StateTransferring {
					t.Error("missing positive pre-ACK in-flight activity")
					return
				}
				t.Errorf("missing %s/%d", want, offset)
				return
			}
		}
	}
	inspect := func(state transfer.State, n int) {
		views, err := a.ListJobs()
		check(err)
		if len(views) != 1 || views[0].ID != v.ID {
			t.Fatal("unexpected job list")
		}
		db, err := checkpoint.Open(ctx, path)
		check(err)
		j, err := db.GetJob(ctx, id)
		check(db.Close())
		check(err)
		t.Logf("read j1 run=%d list=%s/%s db=%s/%d", run.Load(), views[0].State, views[0].ConfirmedBytes, j.State, j.ConfirmedOffset)
		if j.State != state || j.ConfirmedOffset != int64(n) || j.RemoteFileID != "f1" || views[0].State != string(state) || views[0].ConfirmedBytes != fmt.Sprint(n) {
			t.Errorf("expected ListJobs and SQLite %s/%d for f1", state, n)
		}
	}
	wait(held)
	switch action {
	case "checkpoint":
		must(t, a.store.WithTx(ctx, func(tx *sql.Tx) error {
			_, err := tx.Exec("CREATE TRIGGER fail_offset BEFORE UPDATE OF confirmed_offset ON jobs BEGIN SELECT RAISE(ABORT,'offset'); END")
			return err
		}))
		close(release)
		observe(transfer.StateFailedRecoverable, 0)
		inspect(transfer.StateFailedRecoverable, 0)
		j, _ := a.manager.GetJob(id)
		if j.ErrorCategory != "recovery_required" {
			t.Error("missing recovery indication")
		}
		return
	case "before":
		check(a.CancelJob(v.ID))
		wait(exited)
		observe(transfer.StateCancelled, 0)
		assertJob(t, a, v.ID, transfer.StateCancelled)
		return
	case "committed":
		close(release)
		wait(committed)
		done := make(chan error, 1)
		go func() { done <- a.CancelJob(v.ID) }()
		select {
		case err := <-done:
			check(err)
		case <-time.After(2 * time.Second):
			t.Fatal("cancel blocked after commit")
		}
		close(finish)
		observe(transfer.StateCompleted, int64(total))
		assertJob(t, a, v.ID, transfer.StateCompleted)
		return
	case "reject":
		denyStateTransition(t, a, "Paused")
		if !errors.Is(a.PauseJob(v.ID), transfer.ErrRecoveryRequired) {
			t.Error("accepted failed pause commit")
		}
		wait(exited)
		if j, _ := a.manager.GetJob(id); j.State == transfer.StatePaused {
			t.Error("published uncommitted pause")
		}
		return
	case "cancel":
		check(a.CancelJob(v.ID))
		check(a.CancelJob(v.ID))
		wait(exited)
		observe(transfer.StateCancelled, chunk)
		inspect(transfer.StateCancelled, chunk)
		assertJob(t, a, v.ID, transfer.StateCancelled)
		mu.Lock()
		defer mu.Unlock()
		if deletes != 1 || puts != 2 || active.Load() != 0 {
			t.Error("expected one abort and quiescent writer")
		}
		return
	}
	if pause {
		check(a.PauseJob(v.ID))
		observe(transfer.StatePaused, chunk)
		wait(exited)
		assertJob(t, a, v.ID, transfer.StatePaused)
		if active.Load() != 0 {
			t.Fatal("writer still active")
		}
		mu.Lock()
		if puts != 2 || probes != 0 {
			t.Error("unexpected request before resume")
		}
		mu.Unlock()
		inspect(transfer.StatePaused, chunk)
		if restart {
			Shutdown(a, ctx)
			a = nil
			a = open()
			inspect(transfer.StatePaused, chunk)
		}
		resumed.Store(true)
		check(a.ResumeJob(v.ID))
	} else {
		if single {
			inspect(transfer.StateTransferring, 0)
			observe(transfer.StateTransferring, 0)
		} else {
			inspect(transfer.StateTransferring, chunk)
			observe(transfer.StateTransferring, chunk)
		}
		close(release)
	}
	observe(transfer.StateCompleted, int64(total))
	inspect(transfer.StateCompleted, total)
	mu.Lock()
	defer mu.Unlock()
	if pause && probes != 1 {
		t.Errorf("probes=%d want 1", probes)
	}
	if creates != 1 || !bytes.Equal(remote, data) || sha256.Sum256(remote) != sha256.Sum256(data) || (single && puts != 1) {
		t.Errorf("creates=%d payload PUTs=%d reconstructed=%d want=%d with matching SHA-256", creates, puts, len(remote), total)
	}
}

func TestUploadReportsActivityBeforeSingleChunkAcknowledgement(t *testing.T) {
	exerciseUpload(t, false, 0, false, true)
}
