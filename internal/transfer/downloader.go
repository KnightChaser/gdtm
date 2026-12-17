package transfer

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"time"

	"github.com/KnightChaser/gdtm/internal/drive"
	"github.com/KnightChaser/gdtm/internal/integrity"
	"github.com/KnightChaser/gdtm/internal/platform"
)

// DownloadStore defines the persistence operations required by Downloader.
type DownloadStore interface {
	GetJob(ctx context.Context, id JobID) (*Job, error)
	UpdateJobState(ctx context.Context, id JobID, to State, errCategory, sanitizedErr string) error
	UpdateConfirmedOffset(ctx context.Context, id JobID, offset int64, checkpointAt time.Time) error
}

// DownloadDriveClient defines the Drive operations required by Downloader.
type DownloadDriveClient interface {
	GetFileMetadata(ctx context.Context, fileID string) (*drive.RemoteEntry, error)
	DownloadRange(ctx context.Context, fileID string, start, end, expectedTotal int64, w io.Writer) (int64, error)
}

// Downloader executes the §5.3 resumable download protocol for a single job.
type Downloader struct {
	store DownloadStore
	drive DownloadDriveClient
	now   func() time.Time
}

// NewDownloader creates a Downloader wired to store and driveClient.
func NewDownloader(store DownloadStore, driveClient DownloadDriveClient) *Downloader {
	return &Downloader{
		store: store,
		drive: driveClient,
		now:   time.Now,
	}
}

// RunDownload executes or resumes a download job into its .part file and atomically finalizes it.
func (d *Downloader) RunDownload(ctx context.Context, id JobID, allowReplace bool) error {
	job, err := d.store.GetJob(ctx, id)
	if err != nil {
		return err
	}
	if job.Direction != DirectionDownload {
		return fmt.Errorf("job %s is not a download job", id)
	}
	if err := d.store.UpdateJobState(ctx, id, StatePreparing, "", ""); err != nil {
		return err
	}

	meta, err := d.drive.GetFileMetadata(ctx, job.RemoteFileID)
	if err != nil {
		_ = d.store.UpdateJobState(ctx, id, StateFailedRecoverable, "drive_error", "failed to fetch remote metadata")
		return err
	}
	if meta.Trashed || meta.IsFolder || meta.IsGoogleNative || meta.IsShortcut || !meta.CanDownload {
		_ = d.store.UpdateJobState(ctx, id, StateActionRequired, "unsupported_remote", "remote item cannot be downloaded")
		return errors.New("remote item cannot be downloaded")
	}
	if meta.Size != job.TotalBytes || (job.RemoteVersion != "" && meta.Version != "" && meta.Version != job.RemoteVersion) {
		_ = d.store.UpdateJobState(ctx, id, StateActionRequired, "remote_changed", "remote file changed since job creation")
		return errors.New("remote file changed")
	}

	partPath := job.PartPath
	if partPath == "" {
		partPath = platform.PartFilePath(job.LocalPath, string(job.ID))
	}

	// Idempotent crash-after-rename reconciliation: if .part is gone but target exists and matches, complete.
	if _, partErr := os.Stat(partPath); errors.Is(partErr, os.ErrNotExist) {
		if targetInfo, targetErr := os.Stat(job.LocalPath); targetErr == nil && targetInfo.Size() == job.TotalBytes && job.ConfirmedOffset == job.TotalBytes {
			s256, m5, hashErr := integrity.NewStreamingVerifier().HashFile(ctx, job.LocalPath)
			if hashErr == nil {
				if _, verErr := integrity.VerifyContent(s256, m5, meta.SHA256Checksum, meta.MD5Checksum); verErr == nil {
					_ = d.store.UpdateJobState(ctx, id, StateVerifying, "", "")
					return d.store.UpdateJobState(ctx, id, StateCompleted, "", "")
				}
			}
		}
	}

	f, err := os.OpenFile(partPath, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		_ = d.store.UpdateJobState(ctx, id, StateActionRequired, "local_io", "failed to open .part file")
		return err
	}
	defer f.Close()

	// Reconcile .part size against durable ConfirmedOffset: truncate uncommitted crash tail.
	stat, err := f.Stat()
	if err != nil {
		return err
	}
	offset := job.ConfirmedOffset
	if stat.Size() > offset {
		if err := f.Truncate(offset); err != nil {
			_ = d.store.UpdateJobState(ctx, id, StateActionRequired, "local_io", "failed to truncate uncommitted tail")
			return err
		}
		if err := f.Sync(); err != nil {
			return err
		}
	} else if stat.Size() < offset {
		_ = d.store.UpdateJobState(ctx, id, StateActionRequired, "local_corrupt", ".part file shorter than durable checkpoint")
		return errors.New(".part file shorter than durable checkpoint")
	}

	if job.TotalBytes == 0 {
		if err := f.Sync(); err != nil {
			return err
		}
		_ = f.Close()
		if err := d.store.UpdateJobState(ctx, id, StateVerifying, "", ""); err != nil {
			return err
		}
		if err := platform.FinalizePartFile(partPath, job.LocalPath, allowReplace); err != nil {
			_ = d.store.UpdateJobState(ctx, id, StateActionRequired, "target_exists", err.Error())
			return err
		}
		return d.store.UpdateJobState(ctx, id, StateCompleted, "", "")
	}

	if err := d.store.UpdateJobState(ctx, id, StateTransferring, "", ""); err != nil {
		return err
	}

	if _, err := f.Seek(offset, io.SeekStart); err != nil {
		return err
	}

	for offset < job.TotalBytes {
		if err := ctx.Err(); err != nil {
			return err
		}

		end := offset + job.ChunkSize - 1
		if end >= job.TotalBytes {
			end = job.TotalBytes - 1
		}

		var destination io.Writer = f
		activity := beginAttempt(ctx, offset, end-offset+1)
		if activity != nil {
			destination = fileWriter{Writer: f, attempt: activity}
		}
		n, err := d.drive.DownloadRange(ctx, job.RemoteFileID, offset, end, job.TotalBytes, destination)
		if activity != nil {
			activity.finished.Store(true)
		}
		if err != nil {
			// Truncate any partial uncommitted bytes before failing.
			_ = f.Truncate(offset)
			_ = f.Sync()
			if ctx.Err() != nil {
				return ctx.Err()
			}
			_ = d.store.UpdateJobState(ctx, id, StateFailedRecoverable, "download_error", "range download failed")
			return err
		}
		if err := f.Sync(); err != nil {
			return err
		}
		offset += n
		if err := d.store.UpdateConfirmedOffset(ctx, id, offset, d.now().UTC()); err != nil {
			return err
		}
	}

	_ = f.Close()
	if err := d.store.UpdateJobState(ctx, id, StateVerifying, "", ""); err != nil {
		return err
	}

	// Re-verify remote metadata and local streaming checksum before atomic rename.
	latest, err := d.drive.GetFileMetadata(ctx, job.RemoteFileID)
	if err != nil || latest.Size != job.TotalBytes || (job.RemoteVersion != "" && latest.Version != "" && latest.Version != job.RemoteVersion) {
		_ = d.store.UpdateJobState(ctx, id, StateActionRequired, "remote_changed", "remote file changed before finalization")
		return errors.New("remote file changed before finalization")
	}

	s256, m5, err := integrity.NewStreamingVerifier().HashFile(ctx, partPath)
	if err != nil {
		_ = d.store.UpdateJobState(ctx, id, StateActionRequired, "local_io", "failed to hash downloaded .part file")
		return err
	}
	if _, err := integrity.VerifyContent(s256, m5, latest.SHA256Checksum, latest.MD5Checksum); err != nil {
		_ = d.store.UpdateJobState(ctx, id, StateActionRequired, "checksum_mismatch", "downloaded content checksum mismatch")
		return err
	}

	if err := platform.FinalizePartFile(partPath, job.LocalPath, allowReplace); err != nil {
		_ = d.store.UpdateJobState(ctx, id, StateActionRequired, "target_exists", err.Error())
		return err
	}
	return d.store.UpdateJobState(ctx, id, StateCompleted, "", "")
}
