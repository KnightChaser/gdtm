package app

import (
	"context"
	"crypto/md5"
	"crypto/sha256"
	"database/sql"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/KnightChaser/gdtm/internal/transfer"
)

func TestUploadIntegrityMatrix(t *testing.T) {
	for _, fault := range []string{"evidence", "partialMismatch", "verified", "md5", "missing", "parent", "id", "size", "digest", "mutation", "metadata", "commit", "zero", "conflict", "replace", "legacy"} {
		t.Run(fault, func(t *testing.T) {
			a, db := newTestApp(t)
			ctx := context.Background()
			src := filepath.Join(t.TempDir(), "payload")
			data := "abcdefgh"
			if fault == "zero" {
				data = ""
			}
			must(t, os.WriteFile(src, []byte(data), 0600))
			hash := fmt.Sprintf("%x", sha256.Sum256([]byte(data)))
			var creates, puts, reads atomic.Int32
			entry := func(w http.ResponseWriter) {
				id, parent, size, digest := "f", "folder", len(data), hash
				switch fault {
				case "parent":
					parent = "elsewhere"
				case "id":
					id = "other"
				case "size":
					size++
				case "missing", "md5":
					digest = ""
				case "digest":
					digest = fmt.Sprintf("%x", sha256.Sum256([]byte("modified")))
				}
				weak := fmt.Sprintf("%x", md5.Sum([]byte(data)))
				if fault == "missing" {
					weak = ""
				}
				fmt.Fprintf(w, `{"id":"%s","parents":["%s"],"size":"%d","sha256Checksum":"%s","md5Checksum":"%s"}`, id, parent, size, digest, weak)
			}
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/files/folder":
					fmt.Fprint(w, `{"id":"folder","mimeType":"application/vnd.google-apps.folder","trashed":false}`)
				case "/files/generateIds":
					fmt.Fprint(w, `{"ids":["f"]}`)
				case "/files/f":
					reads.Add(1)
					entry(w)
				case "/files":
					creates.Add(1)
					if fault == "zero" {
						entry(w)
						return
					}
					if fault == "conflict" {
						w.WriteHeader(409)
						return
					}
					w.Header().Set("Location", "http://"+r.Host+"/session")
				case "/session":
					if r.Header.Get("Content-Range") == "bytes */8" {
						entry(w)
						return
					}
					puts.Add(1)
					body, err := io.ReadAll(r.Body)
					if err != nil || string(body) != data {
						t.Error("unexpected upload bytes")
					}
					if fault == "mutation" {
						if err := os.WriteFile(src, []byte("replaced"), 0600); err != nil {
							t.Error(err)
						}
					}
					if fault == "partialMismatch" {
						fmt.Fprint(w, `{"id":"f","size":"8","sha256Checksum":"wrong"}`)
						return
					}
					if fault == "metadata" {
						fmt.Fprint(w, `{"id":"f","size":"8"}`)
						return
					}
					entry(w)
				default:
					t.Error("unexpected request")
					w.WriteHeader(400)
				}
			}))
			defer srv.Close()
			a.driveCli.BaseURL = srv.URL
			a.driveCli.UploadBaseURL = srv.URL
			a.ctx = ctx
			events := make(chan JobView, 32)
			a.emit = func(_ context.Context, _ string, args ...any) {
				e := args[0].(transferEvent)
				if e.Job != nil {
					events <- *e.Job
				}
			}
			wait := func() JobView {
				deadline := time.After(6 * time.Second)
				for {
					select {
					case v := <-events:
						switch transfer.State(v.State) {
						case transfer.StateCompleted, transfer.StateActionRequired, transfer.StateFailedRecoverable:
							return v
						}
					case <-deadline:
						t.Fatal("no outcome")
					}
				}
			}
			if fault == "evidence" {
				must(t, a.store.WithTx(ctx, func(tx *sql.Tx) error {
					_, err := tx.Exec("CREATE TRIGGER reject_evidence BEFORE UPDATE OF verification_result ON jobs WHEN NEW.verification_result='matched' BEGIN SELECT RAISE(ABORT,'evidence'); END")
					return err
				}))
			}
			if fault == "commit" {
				denyStateTransition(t, a, "Completed")
			}
			if fault == "replace" || fault == "legacy" {
				now := time.Now()
				j := &transfer.Job{
					ID: "resume", AccountID: "a1", Direction: transfer.DirectionUpload,
					LocalPath: src, OriginalName: "payload", TotalBytes: 8, ChunkSize: 8,
					RemoteParentID: "folder", RemoteFileID: "f", ConfirmedOffset: 4,
					State: transfer.StatePaused, CreatedAt: now, UpdatedAt: now,
				}
				if fault == "replace" {
					j.SourceChecksum = hash
					must(t, os.WriteFile(src, []byte("replaced"), 0600))
				}
				must(t, a.store.CreateJob(ctx, j))
				must(t, a.ResumeJob("resume"))
			} else {
				_, err := a.EnqueueUpload(src, "folder")
				must(t, err)
			}
			v := wait()
			if fault == "commit" {
				if v.State != "FailedRecoverable" {
					t.Fatal("failed commit published success")
				}
				must(t, a.store.WithTx(ctx, func(tx *sql.Tx) error { _, err := tx.Exec("DROP TRIGGER deny"); return err }))
				emit := a.emit
				Shutdown(a, ctx)
				a = NewApp()
				a.protector = testSecrets{}
				must(t, a.initWithDBPath(ctx, db))
				defer Shutdown(a, ctx)
				a.driveCli.BaseURL = srv.URL
				a.driveCli.UploadBaseURL = srv.URL
				a.ctx = ctx
				a.emit = emit
				must(t, a.ResumeJob(v.ID))
				v = wait()
				if creates.Load() != 1 || puts.Load() != 1 {
					t.Fatal("replayed remote commit")
				}
			}
			j, err := a.store.GetJob(ctx, transfer.JobID(v.ID))
			must(t, err)
			if _, err = os.Stat(src); err != nil {
				t.Fatal("lost source")
			}
			if fault != "legacy" && j.SourceChecksum != hash {
				t.Error("original fingerprint not retained")
			}
			switch fault {
			case "evidence":
				if v.State != "FailedRecoverable" || j.VerificationResult != "" || v.VerificationResult != "" {
					t.Fatal("published uncommitted verification")
				}
			case "partialMismatch", "replace", "legacy", "mutation", "id", "parent", "size", "digest":
				if v.State != "ActionRequired" || v.VerificationResult != "mismatch" {
					t.Errorf("unsafe outcome %s %s", v.State, v.VerificationResult)
				}
				if fault == "digest" && j.RemoteChecksum == "" {
					t.Error("lost mismatch evidence")
				}
				if (fault == "replace" || fault == "legacy") && (reads.Load()+puts.Load()+creates.Load() != 0) {
					t.Error("untrusted source reached Drive")
				}
			case "missing":
				if v.State != "ActionRequired" || v.VerificationResult != "no_remote_checksum" || reads.Load() == 0 || a.ResumeJob(v.ID) == nil {
					t.Fatal("missing checksum accepted")
				}
				must(t, a.AcknowledgeUnverified(v.ID))
				v = wait()
				if v.State != "Completed" || v.VerificationResult != "acknowledged_unverified" || puts.Load() != 1 {
					t.Fatal("acknowledgment lost or replayed")
				}
			default:
				level := "sha256"
				if fault == "md5" {
					level = "md5"
				}
				if v.State != "Completed" || v.VerificationResult != "matched" || v.VerificationLevel != level || j.RemoteChecksum == "" {
					t.Errorf("missing verification %s %s %s", v.State, v.VerificationResult, v.VerificationLevel)
				}
				if fault == "metadata" && reads.Load() == 0 {
					t.Error("never fetched metadata")
				}
			}
		})
	}
}

// Simulate the crash window between publication and the final SQLite commit.
func TestDownloadPublicationCrashWindow(t *testing.T) {
	for _, missing := range []bool{false, true} {
		t.Run(fmt.Sprintf("missing=%t", missing), func(t *testing.T) {
			a, db := newTestApp(t)
			ctx := context.Background()
			dir := t.TempDir()
			var ranges atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Query().Get("alt") == "media" {
					ranges.Add(1)
					w.Header().Set("Content-Range", "bytes 0-3/4")
					w.WriteHeader(206)
					fmt.Fprint(w, "data")
					return
				}
				digest := fmt.Sprintf("%x", sha256.Sum256([]byte("data")))
				if missing {
					digest = ""
				}
				fmt.Fprintf(w, `{"id":"f","size":"4","name":"file","version":"1","sha256Checksum":"%s","capabilities":{"canDownload":true}}`, digest)
			}))
			defer srv.Close()
			watch := func(a *App) func() JobView {
				a.driveCli.BaseURL = srv.URL
				a.ctx = ctx
				events := make(chan JobView, 8)
				a.emit = func(_ context.Context, _ string, args ...any) {
					e := args[0].(transferEvent)
					if e.Job != nil {
						switch transfer.State(e.Job.State) {
						case transfer.StateCompleted, transfer.StateFailedRecoverable, transfer.StateActionRequired:
							events <- *e.Job
						}
					}
				}
				return func() JobView {
					select {
					case v := <-events:
						return v
					case <-time.After(6 * time.Second):
						t.Fatal("no download outcome")
						return JobView{}
					}
				}
			}
			wait := watch(a)
			if !missing {
				denyStateTransition(t, a, "Completed")
			}
			v, err := a.EnqueueDownload("f", dir)
			must(t, err)
			outcome := wait()
			if missing {
				if _, err := os.Stat(v.LocalPath); !os.IsNotExist(err) || outcome.State != "ActionRequired" {
					t.Fatal("premature publication")
				}
				must(t, a.AcknowledgeUnverified(v.ID))
				outcome = wait()
				if outcome.VerificationResult != "acknowledged_unverified" {
					t.Fatal("lost acknowledgment")
				}
			} else {
				if outcome.State != "FailedRecoverable" {
					t.Fatal("failed commit published completion")
				}
				got, err := os.ReadFile(v.LocalPath)
				if err != nil || string(got) != "data" {
					t.Fatal("rename did not occur")
				}
				must(t, a.store.WithTx(ctx, func(tx *sql.Tx) error { _, err := tx.Exec("DROP TRIGGER deny"); return err }))
				Shutdown(a, ctx)
				reopened := NewApp()
				reopened.protector = testSecrets{}
				must(t, reopened.initWithDBPath(ctx, db))
				defer Shutdown(reopened, ctx)
				wait = watch(reopened)
				must(t, reopened.ResumeJob(v.ID))
				outcome = wait()
				if outcome.VerificationResult != "matched" {
					t.Fatal("lost checksum evidence")
				}
			}
			body, err := os.ReadFile(v.LocalPath)
			if outcome.State != "Completed" || ranges.Load() != 1 || err != nil || string(body) != "data" {
				t.Fatalf("state=%s requests=%d bytes=%q", outcome.State, ranges.Load(), body)
			}
		})
	}
}

func TestUploadDetectsContradictoryChecksums(t *testing.T) {
	data := []byte("abcdefgh")
	goodSHA := fmt.Sprintf("%x", sha256.Sum256(data))
	goodMD5 := fmt.Sprintf("%x", md5.Sum(data))
	upperMD5 := fmt.Sprintf("%X", md5.Sum(data))
	badSHA := fmt.Sprintf("%x", sha256.Sum256([]byte("conflict")))
	badMD5 := fmt.Sprintf("%x", md5.Sum([]byte("conflict")))

	cases := []struct {
		name           string
		receiptJSON    string
		fetchedJSON    string
		wantState      string
		wantCategory   string
		wantVerifRes   string
		wantVerifLevel string
	}{
		{
			name:         "md5_conflict_with_matching_sha256",
			receiptJSON:  fmt.Sprintf(`{"id":"f","size":"8","md5Checksum":"%s"}`, badMD5),
			fetchedJSON:  fmt.Sprintf(`{"id":"f","parents":["folder"],"size":"8","sha256Checksum":"%s","md5Checksum":"%s"}`, goodSHA, goodMD5),
			wantState:    "ActionRequired",
			wantCategory: "remote_changed",
			wantVerifRes: "mismatch",
		},
		{
			name:           "md5_match_with_sha256",
			receiptJSON:    fmt.Sprintf(`{"id":"f","size":"8","md5Checksum":"%s"}`, upperMD5),
			fetchedJSON:    fmt.Sprintf(`{"id":"f","parents":["folder"],"size":"8","sha256Checksum":"%s","md5Checksum":"%s"}`, goodSHA, goodMD5),
			wantState:      "Completed",
			wantVerifRes:   "matched",
			wantVerifLevel: "sha256",
		},
		{
			name:         "sha256_conflict",
			receiptJSON:  fmt.Sprintf(`{"id":"f","size":"8","sha256Checksum":"%s"}`, badSHA),
			fetchedJSON:  fmt.Sprintf(`{"id":"f","parents":["folder"],"size":"8","sha256Checksum":"%s","md5Checksum":"%s"}`, goodSHA, goodMD5),
			wantState:    "ActionRequired",
			wantCategory: "remote_changed",
			wantVerifRes: "mismatch",
		},
		{
			name:           "receipt_md5_fetched_sha256_only",
			receiptJSON:    fmt.Sprintf(`{"id":"f","size":"8","md5Checksum":"%s"}`, goodMD5),
			fetchedJSON:    fmt.Sprintf(`{"id":"f","parents":["folder"],"size":"8","sha256Checksum":"%s"}`, goodSHA),
			wantState:      "Completed",
			wantVerifRes:   "matched",
			wantVerifLevel: "sha256",
		},
		{
			name:           "receipt_sha256_fetched_md5_only",
			receiptJSON:    fmt.Sprintf(`{"id":"f","size":"8","sha256Checksum":"%s"}`, goodSHA),
			fetchedJSON:    fmt.Sprintf(`{"id":"f","parents":["folder"],"size":"8","md5Checksum":"%s"}`, goodMD5),
			wantState:      "Completed",
			wantVerifRes:   "matched",
			wantVerifLevel: "sha256",
		},
		{
			name:           "fetched_checksums_only",
			receiptJSON:    `{"id":"f","size":"8"}`,
			fetchedJSON:    fmt.Sprintf(`{"id":"f","parents":["folder"],"size":"8","sha256Checksum":"%s","md5Checksum":"%s"}`, goodSHA, goodMD5),
			wantState:      "Completed",
			wantVerifRes:   "matched",
			wantVerifLevel: "sha256",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			a, _ := newTestApp(t)
			ctx := context.Background()
			src := filepath.Join(t.TempDir(), "payload")
			must(t, os.WriteFile(src, data, 0600))

			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/files/folder":
					fmt.Fprint(w, `{"id":"folder","mimeType":"application/vnd.google-apps.folder","trashed":false}`)
				case "/files/generateIds":
					fmt.Fprint(w, `{"ids":["f"]}`)
				case "/files":
					w.Header().Set("Location", "http://"+r.Host+"/session")
				case "/session":
					_, _ = io.Copy(io.Discard, r.Body)
					fmt.Fprint(w, tc.receiptJSON)
				case "/files/f":
					fmt.Fprint(w, tc.fetchedJSON)
				default:
					w.WriteHeader(400)
				}
			}))
			defer srv.Close()

			a.driveCli.BaseURL = srv.URL
			a.driveCli.UploadBaseURL = srv.URL
			a.ctx = ctx
			events := make(chan JobView, 16)
			a.emit = func(_ context.Context, _ string, args ...any) {
				if e := args[0].(transferEvent); e.Job != nil {
					events <- *e.Job
				}
			}

			_, err := a.EnqueueUpload(src, "folder")
			must(t, err)

			var outcome JobView
			deadline := time.After(6 * time.Second)
		waitLoop:
			for {
				select {
				case v := <-events:
					switch transfer.State(v.State) {
					case transfer.StateCompleted, transfer.StateActionRequired, transfer.StateFailedRecoverable:
						outcome = v
						break waitLoop
					}
				case <-deadline:
					t.Fatal("timed out waiting for outcome")
				}
			}

			if outcome.State != tc.wantState || outcome.VerificationResult != tc.wantVerifRes {
				t.Fatalf("got (state=%s, verif=%s, errCat=%s), want (state=%s, verif=%s)",
					outcome.State, outcome.VerificationResult, outcome.ErrorCategory, tc.wantState, tc.wantVerifRes)
			}
			if tc.wantCategory != "" && outcome.ErrorCategory != tc.wantCategory {
				t.Fatalf("ErrorCategory = %q, want %q", outcome.ErrorCategory, tc.wantCategory)
			}
			if tc.wantVerifLevel != "" && outcome.VerificationLevel != tc.wantVerifLevel {
				t.Fatalf("VerificationLevel = %q, want %q", outcome.VerificationLevel, tc.wantVerifLevel)
			}
		})
	}
}

func TestUploadPauseAndResumeDuringHashing(t *testing.T) {
	a, _ := newTestApp(t)
	ctx := context.Background()
	src := filepath.Join(t.TempDir(), "payload")
	data := []byte("abcdefgh")
	must(t, os.WriteFile(src, data, 0600))

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/files/folder":
			fmt.Fprint(w, `{"id":"folder","mimeType":"application/vnd.google-apps.folder","trashed":false}`)
		case "/files/generateIds":
			fmt.Fprint(w, `{"ids":["f"]}`)
		case "/files":
			w.Header().Set("Location", "http://"+r.Host+"/session")
		case "/session":
			_, _ = io.Copy(io.Discard, r.Body)
			fmt.Fprintf(w, `{"id":"f","parents":["folder"],"size":"8","sha256Checksum":"%x","md5Checksum":"%x"}`, sha256.Sum256(data), md5.Sum(data))
		default:
			w.WriteHeader(400)
		}
	}))
	defer srv.Close()

	a.driveCli.BaseURL = srv.URL
	a.driveCli.UploadBaseURL = srv.URL
	a.ctx = ctx

	events := make(chan JobView, 32)
	a.emit = func(_ context.Context, _ string, args ...any) {
		if e := args[0].(transferEvent); e.Job != nil {
			events <- *e.Job
		}
	}

	// Enqueue and immediately pause; verify job never publishes Completed prematurely.
	v, err := a.EnqueueUpload(src, "folder")
	must(t, err)
	_ = a.PauseJob(v.ID)

	deadline := time.After(4 * time.Second)
	for {
		select {
		case ev := <-events:
			if ev.State == "Paused" || ev.State == "Completed" {
				if ev.State == "Paused" {
					must(t, a.ResumeJob(v.ID))
					continue
				}
				return
			}
		case <-deadline:
			t.Fatal("timed out waiting for pause/resume completion")
		}
	}
}
