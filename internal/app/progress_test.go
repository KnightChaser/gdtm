package app

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
	"time"

	"github.com/KnightChaser/gdtm/internal/transfer"
)

func TestDownloadConfirmedProgressCallbacks(t *testing.T) {
	for _, reject := range []bool{false, true} {
		t.Run(fmt.Sprintf("reject=%t", reject), func(t *testing.T) {
			a, _ := newTestApp(t)
			data := []byte("abcdefgh")
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Query().Get("alt") != "media" {
					fmt.Fprintf(w, `{"id":"f1","name":"payload.bin","size":"8","sha256Checksum":"%x","capabilities":{"canDownload":true}}`, sha256.Sum256(data))
					return
				}
				var start, end int
				if _, err := fmt.Sscanf(r.Header.Get("Range"), "bytes=%d-%d", &start, &end); err != nil || (start != 0 && start != 4) || end != start+3 {
					t.Error("invalid range")
					w.WriteHeader(400)
					return
				}
				w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/8", start, end))
				w.WriteHeader(206)
				w.Write(data[start : end+1])
			}))
			defer srv.Close()
			a.driveCli.BaseURL = srv.URL
			a.prefs.ChunkSizeBytes = 4
			ctx := context.Background()
			if reject {
				must(t, a.store.WithTx(ctx, func(tx *sql.Tx) error {
					_, err := tx.Exec("CREATE TRIGGER fail_last BEFORE UPDATE OF confirmed_offset ON jobs WHEN NEW.confirmed_offset=8 BEGIN SELECT RAISE(ABORT,'offset'); END")
					return err
				}))
			}
			a.manager.Shutdown()
			var got []int64
			events := make(chan transfer.TelemetrySnapshot, 16)
			a.manager = transfer.NewPersistentManager(a.store, a.authSvc.ValidateAccount, func(c context.Context, j *transfer.Job, report func(int64)) error {
				return a.runJob(c, j, func(n int64) {
					db, err := a.store.GetJob(ctx, j.ID)
					if err != nil || db.ConfirmedOffset != n || db.CheckpointAt == nil {
						t.Error("callback before durable download checkpoint")
					}
					got = append(got, n)
					report(n)
				})
			}, func(s transfer.TelemetrySnapshot) { events <- s })
			v, err := a.EnqueueDownload("f1", t.TempDir())
			must(t, err)
			want := []int64{4, 8}
			state := transfer.StateCompleted
			if reject {
				want = []int64{4}
				state = transfer.StateFailedRecoverable
			}
			deadline := time.After(5 * time.Second)
			verifying := false
			for {
				select {
				case s := <-events:
					if s.State == transfer.StateVerifying && s.ConfirmedBytes == 8 {
						verifying = true
					}
					if reject && s.ConfirmedBytes > 4 {
						t.Error("failed download checkpoint published")
					}
					if transfer.IsTerminal(s.State) || s.State == transfer.StateFailedRecoverable || s.State == transfer.StateActionRequired {
						if s.State != state || s.ConfirmedBytes != want[len(want)-1] || !slices.Equal(got, want) || verifying == reject {
							t.Errorf("callbacks=%v want=%v verifying=%t terminal=%s/%d", got, want, verifying, s.State, s.ConfirmedBytes)
						}
						assertJob(t, a, v.ID, state)
						return
					}
				case <-deadline:
					t.Fatal("missing terminal snapshot")
				}
			}
		})
	}
}
