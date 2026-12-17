package app

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/KnightChaser/gdtm/internal/transfer"
)

func TestR05CompletionRequiresTerminalState(t *testing.T) {
	a := NewApp()
	for _, total := range []int64{0, 1, 300 << 30, 1 << 60} {
		for _, precision := range []int{0, 2, 6} {
			a.prefs.PercentPrecision = precision
			for _, n := range []int64{max(0, total-1), total} {
				j := &transfer.Job{TotalBytes: total, ChunkSize: chunk, ConfirmedOffset: n, State: transfer.StateVerifying}
				v := a.toJobView(j)
				if v.PercentValue >= 100 || v.PercentValue < 0 || strings.HasPrefix(v.PercentText, "100") {
					t.Errorf("before completion total=%d confirmed=%d: %v %s", total, n, v.PercentValue, v.PercentText)
				}
				if n == total {
					j.State = transfer.StateCompleted
					if a.toJobView(j).PercentValue != 100 {
						t.Error("terminal percentage missing")
					}
				}
			}
		}
	}
}

// Hold the response open after the first file write. No durable checkpoint
// exists until the remaining body arrives and the file has been synced.
func TestR05DownloadActivity(t *testing.T) {
	a, _ := appR02(t)
	a.ctx = context.Background()
	type view struct {
		State          string
		ConfirmedBytes string
		InFlightBytes  int64
		ActivityText   string
		CheckpointText string
		ETAText        string
	}
	events := make(chan view, 32)
	a.emit = func(_ context.Context, _ string, args ...any) {
		raw, err := json.Marshal(args[0])
		var event struct{ Job view }
		if err != nil || json.Unmarshal(raw, &event) != nil {
			t.Error("invalid event")
			return
		}
		events <- event.Job
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("alt") != "media" {
			fmt.Fprint(w, `{"id":"f","name":"short.bin","size":"17","capabilities":{"canDownload":true}}`)
			return
		}
		w.Header().Set("Content-Range", "bytes 0-16/17")
		w.WriteHeader(http.StatusPartialContent)
		fmt.Fprint(w, "partial")
		w.(http.Flusher).Flush()
		select {
		case <-r.Context().Done():
		case <-time.After(6 * time.Second):
			t.Error("download cancellation timeout")
		}
	}))
	t.Cleanup(server.Close)
	a.driveCli.BaseURL = server.URL
	v, err := a.EnqueueDownload("f", t.TempDir())
	mustR02(t, err)
	defer func() { mustR02(t, a.CancelJob(v.ID)) }()
	deadline := time.After(3 * time.Second)
	paused := false
	for {
		select {
		case e := <-events:
			if e.ConfirmedBytes != "0" || e.CheckpointText != "—" || e.ETAText != "—" {
				t.Fatal("premature checkpoint or ETA")
			}
			if e.State == "Transferring" && e.InFlightBytes == 7 && !paused {
				if e.ActivityText != "7 B" {
					t.Error("incorrect local write display")
				}
				list, err := a.ListJobs()
				mustR02(t, err)
				raw, err := json.Marshal(list[0])
				mustR02(t, err)
				var item view
				mustR02(t, json.Unmarshal(raw, &item))
				if item.InFlightBytes != 7 {
					t.Error("list lost live activity")
				}
				paused = true
				mustR02(t, a.PauseJob(v.ID))
			}
			if e.State == "Paused" {
				if !paused || e.InFlightBytes != 0 {
					t.Error("pause failed to reset activity")
				}
				return
			}
		case <-deadline:
			t.Fatal("missing seven-byte write before the download checkpoint")
		}
	}
}
