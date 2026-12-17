package app

import (
	"context"
	"crypto/sha256"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/KnightChaser/gdtm/internal/checkpoint"
	"github.com/KnightChaser/gdtm/internal/transfer"
)

// Fail the destination after a real partial write. Keep HTTP validation,
// checkpoint handling, truncation and the next attempt on their normal paths.
type fullDisk struct{ dst io.Writer }

func (w fullDisk) Write(p []byte) (int, error) {
	n, err := w.dst.Write(p[:min(2, len(p))])
	if err != nil {
		return n, err
	}
	return n, &os.PathError{Op: "write", Path: "private-marker", Err: syscall.ENOSPC}
}

type diskFault struct {
	transfer.DownloadDriveClient
	fired atomic.Bool
}

func (d *diskFault) DownloadRange(ctx context.Context, id string, start, end, total int64, dst io.Writer) (int64, error) {
	if d.fired.CompareAndSwap(false, true) {
		dst = fullDisk{dst}
	}
	return d.DownloadDriveClient.DownloadRange(ctx, id, start, end, total, dst)
}

const downloadData = "abcdEFGH"

func serveDownload(t *testing.T, fault, partPath string, requests *atomic.Int32) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/files/f" || r.Method != "GET" {
			t.Error("unexpected request")
			w.WriteHeader(400)
			return
		}
		if r.URL.Query().Get("alt") != "media" {
			version := "1"
			if fault == "version" && requests.Load() > 0 {
				version = "2"
			}
			fmt.Fprintf(w, `{"id":"f","version":"%s","size":"8","sha256Checksum":"%x","capabilities":{"canDownload":true}}`, version, sha256.Sum256([]byte(downloadData)))
			return
		}
		attempt := requests.Add(1)
		prefix, err := os.ReadFile(partPath)
		if err != nil || string(prefix) != "abcd" {
			t.Error("uncommitted tail visible at request")
		}
		if r.Header.Get("Range") != "bytes=4-7" || r.Header.Get("Accept-Encoding") != "identity" {
			t.Error("wrong range or encoding")
		}
		status, header, body := 206, "bytes 4-7/8", downloadData[4:]
		switch fault {
		case "ignored":
			status, header, body = 200, "", downloadData
		case "malformed":
			header = "bytes 3-6/8"
		case "signed":
			header = "bytes +4-7/8"
		case "duplicate":
			w.Header().Add("Content-Range", header)
			header = "bytes 0-3/8"
		case "overlong", "chunked-extra":
			body += "!"
		case "short":
			if attempt == 1 {
				body = "EF"
			}
		case "416":
			status, header, body = 416, "bytes */8", ""
		}
		t.Logf("server d1 GET bytes=4-7 attempt=%d status=%d body=%d", attempt, status, len(body))
		if header != "" {
			w.Header().Add("Content-Range", header)
		}
		w.WriteHeader(status)
		if fault == "chunked-extra" {
			w.(http.Flusher).Flush()
		}
		if _, err := io.WriteString(w, body); err != nil {
			t.Error(err)
		}
	}))

}

// Compare each terminal event with ListJobs and an independently opened database.
func resumeDownload(t *testing.T, a *App, path string) func() *transfer.Job {
	t.Helper()
	ctx := context.Background()
	outcome := make(chan JobView, 4)
	a.ctx = ctx
	a.emit = func(_ context.Context, _ string, args ...any) {
		e := args[0].(transferEvent)
		if e.Job != nil && (e.State == transfer.StateActionRequired || e.State == transfer.StateFailedRecoverable || e.State == transfer.StateCompleted) {
			outcome <- *e.Job
		}
	}
	return func() *transfer.Job {
		mustR02(t, a.ResumeJob("d1"))
		select {
		case v := <-outcome:
			db, err := checkpoint.Open(ctx, path)
			mustR02(t, err)
			saved, err := db.GetJob(ctx, "d1")
			mustR02(t, db.Close())
			mustR02(t, err)
			views, err := a.ListJobs()
			mustR02(t, err)
			if len(views) != 1 || views[0].State != v.State || v.State != string(saved.State) || v.ConfirmedBytes != fmt.Sprint(saved.ConfirmedOffset) || views[0].ConfirmedBytes != v.ConfirmedBytes {
				t.Fatal("event, list and SQLite disagree")
			}
			t.Logf("app d1 state=%s durable=%d retries=%d category=%s", saved.State, saved.ConfirmedOffset, saved.RetryCount, saved.ErrorCategory)
			return saved
		case <-time.After(12 * time.Second):
			t.Fatal("no terminal event")
			return nil
		}
	}

}

func TestR09DownloadMatrix(t *testing.T) {
	cases := []string{
		"ignored", "malformed", "signed", "duplicate", "overlong", "chunked-extra",
		"short", "416", "disk-full", "tail", "version",
	}
	for _, fault := range cases {
		t.Run(fault, func(t *testing.T) {
			ctx := context.Background()
			a, path := appR02(t)
			target := filepath.Join(t.TempDir(), "result")
			now := time.Now()
			j := &transfer.Job{
				ID: "d1", Direction: transfer.DirectionDownload, State: transfer.StatePaused, AccountID: "a1",
				LocalPath: target, PartPath: target + ".part", RemoteFileID: "f", RemoteVersion: "1",
				TotalBytes: 8, ConfirmedOffset: 4, ChunkSize: 4, CreatedAt: now, UpdatedAt: now,
			}
			mustR02(t, a.store.CreateJob(ctx, j))
			mustR02(t, os.WriteFile(j.PartPath, []byte("abcdCRASH"), 0600))
			var requests atomic.Int32
			server := serveDownload(t, fault, j.PartPath, &requests)
			defer server.Close()
			a.driveCli.BaseURL = server.URL
			if fault == "disk-full" {
				a.downloadClient = &diskFault{DownloadDriveClient: a.driveCli}
			}
			run := resumeDownload(t, a, path)
			saved := run()
			if fault != "tail" && fault != "short" {
				if _, err := os.Stat(target); !os.IsNotExist(err) {
					t.Error("published invalid response")
				}
				want := "abcd"
				if fault == "version" {
					want = downloadData
				}
				partial, err := os.ReadFile(j.PartPath)
				if err != nil || string(partial) != want || saved.ConfirmedOffset != int64(len(want)) || requests.Load() != 1 || saved.RetryCount != 0 {
					t.Fatal("unexpected checkpoint, local bytes or retry")
				}
				switch fault {
				case "version":
					if saved.State != transfer.StateActionRequired || saved.ErrorCategory != "remote_changed" {
						t.Fatal("version change accepted")
					}
					return
				case "disk-full":
					if saved.State != transfer.StateFailedRecoverable || saved.ErrorCategory != "disk_full" {
						t.Errorf("disk full reported as %s/%s", saved.State, saved.ErrorCategory)
					}
					saved = run()
				default:
					if saved.State != transfer.StateFailedRecoverable {
						t.Error("invalid response accepted")
					}
					return
				}
			}
			wantRequests := int32(1)
			if fault != "tail" {
				wantRequests = 2
			}
			got, err := os.ReadFile(target)
			if err != nil || string(got) != downloadData || requests.Load() != wantRequests || saved.State != transfer.StateCompleted || saved.VerificationResult != "matched" || saved.ConfirmedOffset != 8 {
				t.Fatal("byte-exact recovery failed")
			}
			if fault == "short" && saved.RetryCount != 1 {
				t.Error("short body did not retry exactly once")
			}
		})
	}
}
