//go:build r01

package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/rand"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/KnightChaser/gdtm/internal/checkpoint"
	"github.com/KnightChaser/gdtm/internal/transfer"
)

const chunk = 4 << 20

type testSecrets struct{}

func (testSecrets) Protect(b []byte) ([]byte, error)   { return bytes.Clone(b), nil }
func (testSecrets) Unprotect(b []byte) ([]byte, error) { return bytes.Clone(b), nil }

func TestR01Pause(t *testing.T) {
	for _, restart := range []bool{false, true} {
		for _, keep := range []int{0, 1 << 20} {
			t.Run(fmt.Sprintf("restart=%t/keep=%d", restart, keep), func(t *testing.T) { exerciseUpload(t, restart, keep, false, false) })
		}
	}
}
func TestR01ConfirmedProgress(t *testing.T) { exerciseUpload(t, false, 0, true, false) }
func TestR01SinglePUT(t *testing.T)         { exerciseUpload(t, false, 0, false, true) }

func exerciseUpload(t *testing.T, restart bool, keep int, progress, single bool) {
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
	pause := !progress && !single
	// Serialize the simulated session, including the partial request.
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		cr := r.Header.Get("Content-Range")
		status := 0
		defer func() { t.Logf("server j1 %s %s status=%d durable=%d (0=no reply)", r.Method, cr, status, len(remote)) }()
		reject := func() { status = 400; w.WriteHeader(status); t.Error("invalid request or noncontiguous range") }
		switch r.Method {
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
			if pause {
				remote = append(remote, part[:keep]...)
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
		fmt.Fprintf(w, `{"id":"f1","size":"%d","sha256Checksum":"%x"}`, total, sha256.Sum256(remote))
	}))
	defer server.Close()
	events := make(chan transfer.TelemetrySnapshot, 64)
	var run atomic.Int32
	open := func() *App {
		a := NewApp()
		a.protector = testSecrets{}
		check(a.InitWithDBPath(ctx, path))
		a.manager.Shutdown()
		a.prefs.ChunkSizeBytes = chunk
		a.driveCli.BaseURL = server.URL
		a.driveCli.UploadBaseURL = server.URL
		a.manager = transfer.NewManager(func(c context.Context, j *transfer.Job, report func(int64)) error {
			active.Add(1)
			defer active.Add(-1)
			if run.Add(1) == 1 && pause {
				context.AfterFunc(c, func() { close(cancelled) })
			}
			err := a.runJob(c, j, report)
			if err != nil {
				t.Logf("runner j1 run=%d cancelled=%t invalidTransition=%t", run.Load(), errors.Is(err, context.Canceled), errors.Is(err, transfer.ErrInvalidTransition))
			}
			return err
		}, func(s transfer.TelemetrySnapshot) {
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
			a.shutdown(ctx)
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
	if pause {
		check(a.PauseJob(v.ID))
		observe(transfer.StatePaused, chunk)
		wait(exited)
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
			a.shutdown(ctx)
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
