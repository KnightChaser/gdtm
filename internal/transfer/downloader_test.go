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
	"github.com/KnightChaser/gdtm/internal/integrity"
	"github.com/KnightChaser/gdtm/internal/platform"
)

type mockDownloadDrive struct {
	data      []byte
	version   string
	sha256Hex string
}

func (m *mockDownloadDrive) GetFileMetadata(_ context.Context, fileID string) (*drive.RemoteEntry, error) {
	return &drive.RemoteEntry{
		ID:             fileID,
		Name:           "remote.bin",
		Size:           int64(len(m.data)),
		Version:        m.version,
		SHA256Checksum: m.sha256Hex,
		CanDownload:    true,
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
	drv := &mockDownloadDrive{data: payload, sha256Hex: sha256Hex(payload), version: "v1"}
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
	if err := NewDownloader(zStore, &mockDownloadDrive{data: nil, sha256Hex: sha256Hex(nil)}).RunDownload(context.Background(), "dz", false); err != nil {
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
	if err := NewDownloader(store, &mockDownloadDrive{data: payload, sha256Hex: sha256Hex(payload), version: "v1"}).RunDownload(context.Background(), "dr", false); err != nil {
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
	if err := NewDownloader(storeNoOverwrite, &mockDownloadDrive{data: payload, sha256Hex: sha256Hex(payload), version: "v1"}).RunDownload(context.Background(), "dno", false); !errors.Is(err, platform.ErrTargetExists) {
		t.Fatalf("expected ErrTargetExists, got %v", err)
	}

	// Changed remote version must be rejected.
	storeChanged := newMemUploadStore(&Job{
		ID: "dc", Direction: DirectionDownload, RemoteFileID: "rf-r", RemoteVersion: "v1", LocalPath: filepath.Join(dir, "c.bin"), TotalBytes: 16, ChunkSize: 8, State: StateQueued,
	})
	if err := NewDownloader(storeChanged, &mockDownloadDrive{data: payload, sha256Hex: sha256Hex(payload), version: "v2"}).RunDownload(context.Background(), "dc", false); err == nil {
		t.Fatal("expected remote version change to fail")
	}
	jobC, _ := storeChanged.GetJob(context.Background(), "dc")
	if jobC.State != StateActionRequired || jobC.ErrorCategory != "remote_changed" {
		t.Fatalf("job state = (%s, %s), want (ActionRequired, remote_changed)", jobC.State, jobC.ErrorCategory)
	}
}

func TestDownloaderChecksumMismatchNeverCompletedAndIdempotentRename(t *testing.T) {
	dir := t.TempDir()
	payload := []byte("verified-content-1234")
	badTarget := filepath.Join(dir, "bad.bin")

	storeBad := newMemUploadStore(&Job{
		ID: "dbad", Direction: DirectionDownload, RemoteFileID: "rf-bad", LocalPath: badTarget,
		TotalBytes: int64(len(payload)), ChunkSize: 16, State: StateQueued,
	})
	drvBad := &mockDownloadDrive{data: payload, sha256Hex: "0000000000000000"}
	err := NewDownloader(storeBad, drvBad).RunDownload(context.Background(), "dbad", false)
	if !errors.Is(err, integrity.ErrChecksumMismatch) {
		t.Fatalf("expected ErrChecksumMismatch, got %v", err)
	}
	jBad, _ := storeBad.GetJob(context.Background(), "dbad")
	if jBad.State != StateActionRequired || jBad.ErrorCategory != "checksum_mismatch" {
		t.Fatalf("bad job state = (%s, %s), want (ActionRequired, checksum_mismatch)", jBad.State, jBad.ErrorCategory)
	}

	// Crash-after-rename: .part is gone, target already exists with matching content.
	// Without FinalizationIntent + matching stable file identity, remote hash alone must NOT adopt.
	okTarget := filepath.Join(dir, "already-renamed.bin")
	if err := os.WriteFile(okTarget, payload, 0o600); err != nil {
		t.Fatal(err)
	}
	storeNoIntent := newMemUploadStore(&Job{
		ID: "drec-no-intent", Direction: DirectionDownload, RemoteFileID: "rf-ok", LocalPath: okTarget,
		PartPath: platform.PartFilePath(okTarget, "drec-no-intent"), ConfirmedOffset: int64(len(payload)),
		TotalBytes: int64(len(payload)), ChunkSize: 16, State: StatePaused,
	})
	if err := NewDownloader(storeNoIntent, &mockDownloadDrive{data: payload, sha256Hex: sha256Hex(payload)}).RunDownload(context.Background(), "drec-no-intent", false); err == nil {
		t.Fatal("RunDownload() adopted existing target without FinalizationIntent/identity, want error")
	}
	okTargetID, idErr := platform.StablePathIdentity(okTarget)
	if idErr != nil {
		t.Fatalf("StablePathIdentity(okTarget) = %v", idErr)
	}
	storeReconcile := newMemUploadStore(&Job{
		ID: "drec", Direction: DirectionDownload, RemoteFileID: "rf-ok", LocalPath: okTarget,
		PartPath: platform.PartFilePath(okTarget, "drec"), ConfirmedOffset: int64(len(payload)),
		TotalBytes: int64(len(payload)), ChunkSize: 16, State: StatePaused,
		FinalizationIntent: true, SourceChecksum: sha256Hex(payload), LocalFileIdentity: okTargetID,
	})
	if err := NewDownloader(storeReconcile, &mockDownloadDrive{data: payload, sha256Hex: sha256Hex(payload)}).RunDownload(context.Background(), "drec", false); err != nil {
		t.Fatalf("idempotent rename reconciliation error = %v", err)
	}
	jRec, _ := storeReconcile.GetJob(context.Background(), "drec")
	if jRec.State != StateCompleted {
		t.Fatalf("reconciled job state = %s, want Completed", jRec.State)
	}
}

type interruptedDownload struct {
	mockDownloadDrive
	calls int
}

func (d *interruptedDownload) DownloadRange(ctx context.Context, id string, start, end, total int64, w io.Writer) (int64, error) {
	d.calls++
	if d.calls == 2 {
		n, err := w.Write([]byte("xx"))
		return int64(n), errors.Join(err, drive.ErrShortRead)
	}
	return d.mockDownloadDrive.DownloadRange(ctx, id, start, end, total, w)
}

func TestDownloadRetryTruncatesAndSeeks(t *testing.T) {
	target := filepath.Join(t.TempDir(), "out")
	store := newMemUploadStore(&Job{ID: "retry", Direction: DirectionDownload, RemoteFileID: "r", LocalPath: target, TotalBytes: 8, ChunkSize: 4, State: StateQueued})
	d := &interruptedDownload{mockDownloadDrive: mockDownloadDrive{data: []byte("12345678"), sha256Hex: sha256Hex([]byte("12345678"))}}
	if err := NewDownloader(store, d).RunDownload(context.Background(), "retry", false); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(target)
	if err != nil || string(got) != "12345678" || d.calls != 3 {
		t.Fatalf("data=%q calls=%d err=%v", got, d.calls, err)
	}
}
