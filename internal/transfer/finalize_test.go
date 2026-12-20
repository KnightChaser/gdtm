package transfer

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"testing"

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
