package app

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

// Exercise the production manager and replace only the Wails transport.
func TestSnapshotPayloadIncludesVersionedJobView(t *testing.T) {
	a, _ := newTestApp(t)
	a.ctx = context.Background()
	payloads := make(chan []byte, 16)
	a.emit = func(_ context.Context, name string, args ...any) {
		if name != "transfer:snapshot" || len(args) != 1 {
			t.Error("unexpected Wails event")
			return
		}
		raw, err := json.Marshal(args[0])
		if err != nil {
			t.Error("event encoding failed")
			return
		}
		payloads <- raw
	}
	a.prefs.ChunkSizeBytes = 4
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("alt") != "media" {
			fmt.Fprint(w, `{"id":"f","name":"file.bin","size":"8","capabilities":{"canDownload":true}}`)
			return
		}
		if r.Header.Get("Range") == "bytes=0-3" {
			w.Header().Set("Content-Range", "bytes 0-3/8")
			w.WriteHeader(206)
			w.Write([]byte("abcd"))
			return
		}
		select {
		case <-r.Context().Done():
		case <-time.After(6 * time.Second):
			t.Error("download not interrupted")
		}
	}))
	a.driveCli.BaseURL = server.URL
	t.Cleanup(server.Close)
	v, err := a.EnqueueDownload("f", t.TempDir())
	must(t, err)
	defer func() {
		if err := a.CancelJob(v.ID); err != nil {
			t.Error("cleanup failed")
		}
	}()
	var last uint64
	var sawPausing bool
	deadline := time.After(4 * time.Second)
	for {
		select {
		case raw := <-payloads:
			var event struct {
				JobID string `json:"jobId"`
				State string `json:"state"`
				Job   struct {
					ID             string  `json:"id"`
					Revision       uint64  `json:"revision"`
					State          string  `json:"state"`
					ConfirmedBytes string  `json:"confirmedBytes"`
					CheckpointText string  `json:"checkpointText"`
					PercentValue   float64 `json:"percentValue"`
				} `json:"job"`
			}
			must(t, json.Unmarshal(raw, &event))
			j := event.Job
			if event.JobID != v.ID || j.ID != v.ID || j.Revision <= last || j.State != event.State {
				t.Fatal("missing or stale versioned JobView")
			}
			last = j.Revision
			if j.ConfirmedBytes == "0" && j.CheckpointText != "—" {
				t.Fatal("checkpoint before commit")
			}
			if j.State == "Transferring" && j.ConfirmedBytes == "4" {
				if j.PercentValue != 50 || j.CheckpointText == "—" || j.CheckpointText == "" {
					t.Fatal("missing committed metrics")
				}
				must(t, a.PauseJob(v.ID))
			}
			if j.State == "Pausing" {
				sawPausing = true
			}
			if j.State == "Paused" {
				if !sawPausing {
					t.Fatal("missing pause acknowledgement sequence")
				}
				list, err := a.ListJobs()
				must(t, err)
				if len(list) != 1 || list[0].Revision <= last || list[0].State != j.State {
					t.Fatal("list revision does not follow snapshot")
				}
				if j.ConfirmedBytes != "4" {
					t.Fatal("lost checkpoint")
				}
				return
			}
		case <-deadline:
			t.Fatal("missing progress or pause event")
		}
	}
}
