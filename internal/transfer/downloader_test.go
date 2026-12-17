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

type mockDownloadDrive struct {
	data    []byte
	version string
}

func (m *mockDownloadDrive) GetFileMetadata(_ context.Context, fileID string) (*drive.RemoteEntry, error) {
	return &drive.RemoteEntry{
		ID:          fileID,
		Name:        "remote.bin",
		Size:        int64(len(m.data)),
		Version:     m.version,
		CanDownload: true,
	}, nil
}

func (m *mockDownloadDrive) DownloadRange(_ context.Context, _ string, start, end, _ int64, w io.Writer) (int64, error) {
	slice := m.data[start : end+1]
	n, err := w.Write(slice)
	return int64(n), err
}

func TestDownloaderByteIdenticalAndZeroByte(t *testing.T) {
	dir := t.TempDir()
	payload := []byte("0123456789abcdefghijklmnopqrstuvwxyz")
	target := filepath.Join(dir, "out.bin")
	part := platform.PartFilePath(target, "d1")

	store := newMemUploadStore(&Job{
		ID:            "d1",
		Direction:     DirectionDownload,
		RemoteFileID:  "rf-1",
		RemoteVersion: "v1",
		LocalPath:     target,
		PartPath:      part,
		TotalBytes:    int64(len(payload)),
		ChunkSize:     16,
		State:         StateQueued,
	})
	drv := &mockDownloadDrive{data: payload, version: "v1"}
	if err := NewDownloader(store, drv).RunDownload(context.Background(), "d1", false); err != nil {
		t.Fatalf("RunDownload() error = %v", err)
	}
	got, err := os.ReadFile(target)
	if err != nil || !bytes.Equal(got, payload) {
		t.Fatalf("downloaded file mismatch: err=%v", err)
	}

	// Zero-byte download
	zTarget := filepath.Join(dir, "empty.bin")
	zStore := newMemUploadStore(&Job{
		ID: "dz", Direction: DirectionDownload, RemoteFileID: "rf-z", LocalPath: zTarget, TotalBytes: 0, ChunkSize: 16, State: StateQueued,
	})
	if err := NewDownloader(zStore, &mockDownloadDrive{data: nil}).RunDownload(context.Background(), "dz", false); err != nil {
		t.Fatalf("zero-byte RunDownload() error = %v", err)
	}
	if info, err := os.Stat(zTarget); err != nil || info.Size() != 0 {
		t.Fatalf("expected 0-byte file, got %v, %v", info, err)
	}
}

func TestDownloaderCrashTailTruncatedAndNoOverwriteAndVersionChange(t *testing.T) {
	dir := t.TempDir()
	payload := []byte("AAAABBBBCCCCDDDD")
	target := filepath.Join(dir, "resume.bin")
	part := platform.PartFilePath(target, "dr")

	// Simulate crash tail: durable offset is 8, but .part has 12 bytes with garbage tail.
	if err := os.WriteFile(part, []byte("AAAABBBBXXXX"), 0o600); err != nil {
		t.Fatal(err)
	}
	store := newMemUploadStore(&Job{
		ID:              "dr",
		Direction:       DirectionDownload,
		RemoteFileID:    "rf-r",
		RemoteVersion:   "v1",
		LocalPath:       target,
		PartPath:        part,
		ConfirmedOffset: 8,
		TotalBytes:      16,
		ChunkSize:       8,
		State:           StatePaused,
	})
	if err := NewDownloader(store, &mockDownloadDrive{data: payload, version: "v1"}).RunDownload(context.Background(), "dr", false); err != nil {
		t.Fatalf("resume RunDownload() error = %v", err)
	}
	got, _ := os.ReadFile(target)
	if !bytes.Equal(got, payload) {
		t.Fatalf("resumed file = %q, want %q", got, payload)
	}

	// Existing target must not be overwritten when allowReplace=false.
	storeNoOverwrite := newMemUploadStore(&Job{
		ID: "dno", Direction: DirectionDownload, RemoteFileID: "rf-r", RemoteVersion: "v1", LocalPath: target, TotalBytes: 16, ChunkSize: 8, State: StateQueued,
	})
	if err := NewDownloader(storeNoOverwrite, &mockDownloadDrive{data: payload, version: "v1"}).RunDownload(context.Background(), "dno", false); !errors.Is(err, platform.ErrTargetExists) {
		t.Fatalf("expected ErrTargetExists, got %v", err)
	}

	// Changed remote version must be rejected.
	storeChanged := newMemUploadStore(&Job{
		ID: "dc", Direction: DirectionDownload, RemoteFileID: "rf-r", RemoteVersion: "v1", LocalPath: filepath.Join(dir, "c.bin"), TotalBytes: 16, ChunkSize: 8, State: StateQueued,
	})
	if err := NewDownloader(storeChanged, &mockDownloadDrive{data: payload, version: "v2"}).RunDownload(context.Background(), "dc", false); err == nil {
		t.Fatal("expected remote version change to fail")
	}
	jobC, _ := storeChanged.GetJob(context.Background(), "dc")
	if jobC.State != StateActionRequired || jobC.ErrorCategory != "remote_changed" {
		t.Fatalf("job state = (%s, %s), want (ActionRequired, remote_changed)", jobC.State, jobC.ErrorCategory)
	}
}
