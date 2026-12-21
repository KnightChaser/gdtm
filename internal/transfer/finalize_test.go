package transfer

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/KnightChaser/gdtm/internal/drive"
	"github.com/KnightChaser/gdtm/internal/platform"
)

type countingDownloadDrive struct {
	mockDownloadDrive
	rangeCalls int
}

func (c *countingDownloadDrive) DownloadRange(ctx context.Context, id string, start, end, total int64, w io.Writer) (int64, error) {
	c.rangeCalls++
	return c.mockDownloadDrive.DownloadRange(ctx, id, start, end, total, w)
}

type changedDownload struct {
	mockDownloadDrive
	reads int
}

func (d *changedDownload) GetFileMetadata(ctx context.Context, id string) (*drive.RemoteEntry, error) {
	e, err := d.mockDownloadDrive.GetFileMetadata(ctx, id)
	d.reads++
	if d.reads > 1 {
		e.Version = "new"
		e.SHA256Checksum = sha256Hex(d.data)
	}
	return e, err
}

func TestDownloadFinalizationSafety(t *testing.T) {
	for _, scenario := range []string{"changed", "empty", "existing", "missing"} {
		t.Run(scenario, func(t *testing.T) {
			target := filepath.Join(t.TempDir(), "target")
			data := []byte("abcd")
			if scenario == "empty" {
				data = nil
			}
			j := &Job{ID: "d", Direction: DirectionDownload, RemoteFileID: "f", LocalPath: target, TotalBytes: int64(len(data)), ChunkSize: 4, State: StateQueued}
			d := &changedDownload{mockDownloadDrive: mockDownloadDrive{data: data, version: "old", sha256Hex: sha256Hex(data)}}
			var client DownloadDriveClient = d
			if scenario == "existing" || scenario == "missing" {
				client = &mockDownloadDrive{data: data}
			}
			if scenario == "existing" {
				j.ConfirmedOffset = 4
				if err := os.WriteFile(target, []byte("user"), 0600); err != nil {
					t.Fatal(err)
				}
			}
			store := newMemUploadStore(j)
			ctx := context.Background()
			err := NewDownloader(store, client).RunDownload(ctx, j.ID, false)
			got, _ := store.GetJob(ctx, j.ID)
			if got.State != StateActionRequired {
				t.Errorf("unsafe finalization state=%s err=%v", got.State, err)
			}
			body, err := os.ReadFile(target)
			if scenario == "existing" {
				if string(body) != "user" {
					t.Fatal("target overwritten")
				}
			} else if !os.IsNotExist(err) {
				t.Fatal("published unverified bytes")
			}
		})
	}
}

func TestDownloadRejectsHardLinkedPartFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(path, []byte("user"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Link(path, path+".part"); err != nil {
		t.Fatal(err)
	}
	job := &Job{ID: "alias", Direction: DirectionDownload, RemoteFileID: "f", LocalPath: path, PartPath: path + ".part", TotalBytes: 4, ChunkSize: 4, State: StateQueued}
	client := &countingDownloadDrive{mockDownloadDrive: mockDownloadDrive{data: []byte("data"), sha256Hex: sha256Hex([]byte("data"))}}
	err := NewDownloader(newMemUploadStore(job), client).RunDownload(context.Background(), job.ID, false)
	got, readErr := os.ReadFile(path)
	if err == nil || readErr != nil || string(got) != "user" {
		t.Fatalf("existing destination changed to %q err=%v", got, err)
	}
	if client.rangeCalls != 0 {
		t.Fatalf("DownloadRange calls = %d, want 0", client.rangeCalls)
	}
}

func TestDownloadRejectsUnverifiedPartIdentity(t *testing.T) {
	for _, tc := range []struct {
		name string
		fn   func(*os.File) (string, error)
	}{
		{name: "error", fn: func(*os.File) (string, error) { return "", platform.ErrIdentityMismatch }},
		{name: "empty", fn: func(*os.File) (string, error) { return "", nil }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			target := filepath.Join(dir, "out.bin")
			part := platform.PartFilePath(target, "id-fail")
			job := &Job{
				ID: "id-fail", Direction: DirectionDownload, RemoteFileID: "f",
				LocalPath: target, PartPath: part, TotalBytes: 4, ChunkSize: 4, State: StateQueued,
			}
			store := newMemUploadStore(job)
			client := &countingDownloadDrive{mockDownloadDrive: mockDownloadDrive{data: []byte("data"), sha256Hex: sha256Hex([]byte("data"))}}
			dl := NewDownloader(store, client)
			dl.stableIdentity = tc.fn
			bound := false
			dl.SetOnPartOpen(func(string, os.FileInfo) error {
				bound = true
				return nil
			})
			err := dl.RunDownload(context.Background(), job.ID, false)
			if err == nil {
				t.Fatal("RunDownload() = nil, want identity failure")
			}
			if bound {
				t.Fatal("onPartOpen must not bind an unverified partial file")
			}
			if client.rangeCalls != 0 {
				t.Fatalf("DownloadRange calls = %d, want 0", client.rangeCalls)
			}
			saved, _ := store.GetJob(context.Background(), job.ID)
			if saved.State != StateActionRequired {
				t.Fatalf("state = %s, want ActionRequired", saved.State)
			}
		})
	}
}

func TestDownloadRejectsUnexpectedEmptyPart(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "fresh.bin")
	part := platform.PartFilePath(target, "fresh-empty")
	if err := os.WriteFile(part, nil, 0600); err != nil {
		t.Fatal(err)
	}
	beforeInfo, err := os.Stat(part)
	if err != nil {
		t.Fatal(err)
	}
	job := &Job{
		ID: "fresh-empty", Direction: DirectionDownload, RemoteFileID: "f",
		LocalPath: target, PartPath: part, TotalBytes: 4, ChunkSize: 4, State: StateQueued,
	}
	store := newMemUploadStore(job)
	client := &countingDownloadDrive{mockDownloadDrive: mockDownloadDrive{data: []byte("data"), sha256Hex: sha256Hex([]byte("data"))}}
	err = NewDownloader(store, client).RunDownload(context.Background(), job.ID, false)
	if err == nil {
		t.Fatal("RunDownload() = nil on unexpected 0-byte part, want error")
	}
	if client.rangeCalls != 0 {
		t.Fatalf("DownloadRange calls = %d, want 0", client.rangeCalls)
	}
	afterBytes, readErr := os.ReadFile(part)
	afterInfo, statErr := os.Stat(part)
	if readErr != nil || statErr != nil || len(afterBytes) != 0 || !os.SameFile(beforeInfo, afterInfo) {
		t.Fatalf("unexpected empty part was modified: len=%d readErr=%v statErr=%v", len(afterBytes), readErr, statErr)
	}
	saved, _ := store.GetJob(context.Background(), job.ID)
	if saved.State != StateActionRequired {
		t.Fatalf("state = %s, want ActionRequired", saved.State)
	}
}

func TestDownloadIdentityFailurePreservesExistingBytes(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "resume.bin")
	part := platform.PartFilePath(target, "res-id")
	// Include extra tail bytes beyond ConfirmedOffset that would be truncated if identity check did not fail closed.
	origBytes := []byte("0123UNTOUCHED_TAIL")
	if err := os.WriteFile(part, origBytes, 0600); err != nil {
		t.Fatal(err)
	}
	job := &Job{
		ID: "res-id", Direction: DirectionDownload, RemoteFileID: "f",
		LocalPath: target, PartPath: part, LocalFileIdentity: "win:expected:id",
		ConfirmedOffset: 4, TotalBytes: 8, ChunkSize: 4, State: StateQueued,
	}
	store := newMemUploadStore(job)
	client := &countingDownloadDrive{mockDownloadDrive: mockDownloadDrive{data: []byte("01234567"), sha256Hex: sha256Hex([]byte("01234567"))}}
	dl := NewDownloader(store, client)
	dl.stableIdentity = func(*os.File) (string, error) { return "", errors.New("identity probe failed") }
	bound := false
	dl.SetOnPartOpen(func(string, os.FileInfo) error {
		bound = true
		return nil
	})
	err := dl.RunDownload(context.Background(), job.ID, false)
	if err == nil {
		t.Fatal("RunDownload() = nil, want identity failure")
	}
	if bound {
		t.Fatal("onPartOpen must not bind when identity validation fails")
	}
	if client.rangeCalls != 0 {
		t.Fatalf("DownloadRange calls = %d, want 0", client.rangeCalls)
	}
	got, readErr := os.ReadFile(part)
	if readErr != nil || !bytes.Equal(got, origBytes) {
		t.Fatalf("existing part bytes changed: got=%q want=%q err=%v", got, origBytes, readErr)
	}
	saved, _ := store.GetJob(context.Background(), job.ID)
	if saved.State != StateActionRequired {
		t.Fatalf("state = %s, want ActionRequired", saved.State)
	}
}

type finalizeGateStore struct {
	*memUploadStore
	mu          sync.Mutex
	failCompErr error
}

func (s *finalizeGateStore) UpdateJobState(ctx context.Context, id JobID, to State, category, message string) error {
	s.mu.Lock()
	err := s.failCompErr
	s.mu.Unlock()
	if err != nil && to == StateCompleted {
		return err
	}
	return s.memUploadStore.UpdateJobState(ctx, id, to, category, message)
}

func TestCancelDuringFinalization(t *testing.T) {
	payload := []byte("VERIFIED-NEW-DATA")
	priorTarget := []byte("PRIOR-TARGET-DATA")

	for _, tc := range []struct {
		gate        string
		action      string
		allowRepl   bool
		wantState   State
		wantBytes   []byte
	}{
		{gate: "before_intent", action: "cancel", allowRepl: true, wantState: StateCancelled, wantBytes: priorTarget},
		{gate: "before_intent", action: "pause", allowRepl: true, wantState: StatePaused, wantBytes: priorTarget},
		{gate: "after_intent", action: "cancel", allowRepl: true, wantState: StateCompleted, wantBytes: payload},
		{gate: "after_move", action: "cancel", allowRepl: true, wantState: StateCompleted, wantBytes: payload},
		{gate: "before_commit", action: "pause", allowRepl: true, wantState: StateCompleted, wantBytes: payload},
		{gate: "before_commit", action: "shutdown", allowRepl: true, wantState: StateCompleted, wantBytes: payload},
		{gate: "after_intent", action: "cancel", allowRepl: false, wantState: StateActionRequired, wantBytes: priorTarget},
	} {
		t.Run(tc.gate+"_"+tc.action+"_replace="+func() string {
			if tc.allowRepl {
				return "true"
			}
			return "false"
		}(), func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()

			dir := t.TempDir()
			target := filepath.Join(dir, "target.bin")
			if err := os.WriteFile(target, priorTarget, 0o600); err != nil {
				t.Fatal(err)
			}
			var approved *platform.TargetIdentity
			if tc.allowRepl {
				ident, idErr := platform.CaptureTargetIdentity(target)
				if idErr != nil {
					t.Fatalf("CaptureTargetIdentity() = %v", idErr)
				}
				approved = &ident
			}
			part := platform.PartFilePath(target, "j-fin")
			job := &Job{
				ID: "j-fin", Direction: DirectionDownload, RemoteFileID: "rf-1",
				LocalPath: target, PartPath: part, TotalBytes: int64(len(payload)),
				ChunkSize: int64(len(payload)), State: StateQueued,
			}
			store := &finalizeGateStore{memUploadStore: newMemUploadStore(job)}
			client := &mockDownloadDrive{data: payload, version: "v1", sha256Hex: sha256Hex(payload)}

			entered := make(chan struct{})
			release := make(chan struct{})
			var once sync.Once

			var mgr *Manager
			mgr = NewPersistentManager(store, nil, func(rctx context.Context, j *Job, _ func(int64)) error {
				dl := NewDownloader(store, client)
				dl.SetFinalizationHooks(
					func(c context.Context) error { return mgr.BeginFinalization(c, j.ID) },
					func() error { return mgr.CompleteFinalization(j.ID) },
				)
				dl.SetAbortFinalizationHook(func(to State, category, message string) error {
					return mgr.AbortFinalization(j.ID, to, category, message)
				})
				if approved != nil {
					dl.SetApprovedReplace(approved)
				}
				dl.onFinalizeStep = func(step string) {
					if step == tc.gate {
						once.Do(func() { close(entered) })
						<-release
					}
				}
				return dl.RunDownload(rctx, j.ID, tc.allowRepl)
			}, nil)
			defer mgr.Shutdown()

			if err := mgr.Enqueue(job); err != nil {
				t.Fatal(err)
			}

			select {
			case <-entered:
			case <-ctx.Done():
				t.Fatalf("timed out reaching gate %s", tc.gate)
			}

			actDone := make(chan error, 1)
			go func() {
				switch tc.action {
				case "cancel":
					actDone <- mgr.Cancel(ctx, "j-fin")
				case "pause":
					actDone <- mgr.Pause(ctx, "j-fin")
				case "shutdown":
					mgr.Shutdown()
					actDone <- nil
				}
			}()
			time.Sleep(15 * time.Millisecond)
			close(release)
			<-actDone

			saved, err := store.GetJob(ctx, "j-fin")
			if err != nil {
				t.Fatal(err)
			}
			if saved.State != tc.wantState {
				t.Fatalf("state = %s, want %s", saved.State, tc.wantState)
			}
			gotBytes, err := os.ReadFile(target)
			if err != nil || !bytes.Equal(gotBytes, tc.wantBytes) {
				t.Fatalf("target bytes = %q (err=%v), want %q", gotBytes, err, tc.wantBytes)
			}
		})
	}

	// DB commit failure after move: never classified as Cancelled; restart reconciles target-only with digest evidence.
	t.Run("CommitRollbackAndRestartReconcile", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()

		dir := t.TempDir()
		target := filepath.Join(dir, "reconcile.bin")
		part := platform.PartFilePath(target, "j-rec")
		job := &Job{
			ID: "j-rec", Direction: DirectionDownload, RemoteFileID: "rf-1",
			LocalPath: target, PartPath: part, TotalBytes: int64(len(payload)),
			ChunkSize: int64(len(payload)), State: StateQueued,
		}
		store := &finalizeGateStore{memUploadStore: newMemUploadStore(job), failCompErr: errors.New("db commit rollback")}
		client := &mockDownloadDrive{data: payload, version: "v1", sha256Hex: sha256Hex(payload)}

		var mgr *Manager
		mgr = NewPersistentManager(store, nil, func(rctx context.Context, j *Job, _ func(int64)) error {
			dl := NewDownloader(store, client)
			dl.SetFinalizationHooks(
				func(c context.Context) error { return mgr.BeginFinalization(c, j.ID) },
				func() error { return mgr.CompleteFinalization(j.ID) },
			)
			return dl.RunDownload(rctx, j.ID, false)
		}, nil)
		defer mgr.Shutdown()

		_ = mgr.Enqueue(job)
		deadline := time.Now().Add(3 * time.Second)
		for time.Now().Before(deadline) {
			j, _ := store.GetJob(ctx, "j-rec")
			if j.State == StateFailedRecoverable {
				break
			}
			time.Sleep(10 * time.Millisecond)
		}
		j, _ := store.GetJob(ctx, "j-rec")
		if j.State != StateFailedRecoverable || !j.FinalizationIntent || j.SourceChecksum == "" {
			t.Fatalf("post-rollback job = %+v, want FailedRecoverable with FinalizationIntent and SourceChecksum", j)
		}
		if got, err := os.ReadFile(target); err != nil || !bytes.Equal(got, payload) {
			t.Fatalf("published target missing/corrupt: err=%v data=%q", err, got)
		}

		// Clear DB fault and simulate restart reconciliation (target-only, no part file).
		store.mu.Lock()
		store.failCompErr = nil
		store.mu.Unlock()
		if err := NewDownloader(store, client).RunDownload(ctx, "j-rec", false); err != nil {
			t.Fatalf("restart reconciliation RunDownload() = %v", err)
		}
		j2, _ := store.GetJob(ctx, "j-rec")
		if j2.State != StateCompleted {
			t.Fatalf("reconciled state = %s, want Completed", j2.State)
		}
	})
}
