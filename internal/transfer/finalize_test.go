package transfer

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/KnightChaser/gdtm/internal/drive"
)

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
	client := &mockDownloadDrive{data: []byte("data"), sha256Hex: sha256Hex([]byte("data"))}
	err := NewDownloader(newMemUploadStore(job), client).RunDownload(context.Background(), job.ID, false)
	got, readErr := os.ReadFile(path)
	if err == nil || readErr != nil || string(got) != "user" {
		t.Fatalf("existing destination changed to %q err=%v", got, err)
	}
}
