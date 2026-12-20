package transfer

import (
	"bytes"
	"context"
	"errors"
	"io"
	"testing"
	"time"

	"github.com/KnightChaser/gdtm/internal/drive"
)

type retryClassDrive struct {
	refreshCalls int
	putCalls     int
	probeCalls   int
	createCalls  int
	lookupCalls  int

	onPut    func(call int, offset, length int64) (drive.ChunkResult, error)
	onProbe  func(call int) (drive.ChunkResult, error)
	onCreate func(call int) (string, error)
	onLookup func(call int, fileID string) (*drive.RemoteEntry, error)
}

func (d *retryClassDrive) RefreshAccessToken(context.Context) error {
	d.refreshCalls++
	return nil
}

func (d *retryClassDrive) GenerateID(context.Context) (string, error) { return "gen-id-1", nil }

func (d *retryClassDrive) InitiateResumableUpload(_ context.Context, _ drive.InitUploadRequest) (string, error) {
	d.createCalls++
	if d.onCreate != nil {
		return d.onCreate(d.createCalls)
	}
	return "https://example.invalid/session", nil
}

func (d *retryClassDrive) CreateZeroByteFile(context.Context, drive.InitUploadRequest) (*drive.RemoteEntry, error) {
	return nil, errors.New("not implemented")
}

func (d *retryClassDrive) UploadChunk(_ context.Context, _ string, body io.Reader, offset, length, _ int64) (drive.ChunkResult, error) {
	_, _ = io.Copy(io.Discard, body)
	d.putCalls++
	if d.onPut != nil {
		return d.onPut(d.putCalls, offset, length)
	}
	return drive.ChunkResult{Completed: true}, nil
}

func (d *retryClassDrive) ProbeUploadSession(_ context.Context, _ string, _ int64) (drive.ChunkResult, error) {
	d.probeCalls++
	if d.onProbe != nil {
		return d.onProbe(d.probeCalls)
	}
	return drive.ChunkResult{ConfirmedBytes: 0}, nil
}

func (d *retryClassDrive) GetFileMetadata(_ context.Context, fileID string) (*drive.RemoteEntry, error) {
	d.lookupCalls++
	if d.onLookup != nil {
		return d.onLookup(d.lookupCalls, fileID)
	}
	return nil, drive.ErrNotFound
}

type noopSleepProtector struct{}

func (noopSleepProtector) Protect(b []byte) ([]byte, error)   { return append([]byte(nil), b...), nil }
func (noopSleepProtector) Unprotect(b []byte) ([]byte, error) { return append([]byte(nil), b...), nil }

type memBytesSource struct{ data []byte }

func (s memBytesSource) ReadAt(p []byte, off int64) (int, error) {
	if off >= int64(len(s.data)) {
		return 0, io.EOF
	}
	n := copy(p, s.data[off:])
	if off+int64(n) >= int64(len(s.data)) {
		return n, io.EOF
	}
	return n, nil
}
func (s memBytesSource) Size() int64     { return int64(len(s.data)) }
func (s memBytesSource) Validate() error { return nil }

func TestUnauthorizedDoesNotConsumeRetry(t *testing.T) {
	ctx := context.Background()
	payload := []byte("01234567")
	sha := sha256Hex(payload)

	// 1. PUT: MaxRetries=1, 401 -> refresh -> unchanged probe -> 503 -> probe -> success.
	t.Run("PUT_401_Then_503_SucceedsWithOneRetry", func(t *testing.T) {
		job := &Job{
			ID: "u-put", Direction: DirectionUpload, RemoteParentID: "root",
			OriginalName: "f.bin", TotalBytes: int64(len(payload)), ChunkSize: 8, State: StateQueued,
		}
		store := newMemUploadStore(job)
		drv := &retryClassDrive{
			onPut: func(call int, _, _ int64) (drive.ChunkResult, error) {
				switch call {
				case 1:
					return drive.ChunkResult{}, drive.ErrUnauthorized
				case 2:
					return drive.ChunkResult{}, drive.ErrTransient
				default:
					return drive.ChunkResult{
						Completed: true,
						Entry: &drive.RemoteEntry{
							ID: "gen-id-1", Parents: []string{"root"}, Size: int64(len(payload)), SHA256Checksum: sha,
						},
					}, nil
				}
			},
			onProbe: func(int) (drive.ChunkResult, error) {
				return drive.ChunkResult{ConfirmedBytes: 0}, nil
			},
		}
		up := NewUploader(store, drv, noopSleepProtector{})
		up.SetRetryPolicy(RetryPolicy{MaxRetries: 1, BaseDelay: time.Millisecond, CapDelay: 10 * time.Millisecond})
		entry, err := up.RunUpload(ctx, job.ID, memBytesSource{data: payload})
		if err != nil || entry == nil {
			t.Fatalf("RunUpload() = (%v, %v), want success", entry, err)
		}
		if drv.refreshCalls != 1 || drv.putCalls != 3 || drv.probeCalls != 2 {
			t.Fatalf("calls: refresh=%d put=%d probe=%d, want 1/3/2", drv.refreshCalls, drv.putCalls, drv.probeCalls)
		}
		saved, _ := store.GetJob(ctx, job.ID)
		if saved.State != StateCompleted {
			t.Fatalf("state = %s, want Completed", saved.State)
		}
	})

	// 2. GET (retryReadCost): MaxRetries=1, 401 -> refresh -> 503 -> success.
	t.Run("GET_401_Then_503_SucceedsWithOneRetry", func(t *testing.T) {
		job := &Job{ID: "u-get", Direction: DirectionDownload, State: StatePreparing}
		store := newMemUploadStore(job)
		drv := &retryClassDrive{}
		rr := &requestRetry{
			store: store, id: job.ID, client: drv,
			policy: RetryPolicy{MaxRetries: 1, BaseDelay: time.Millisecond, CapDelay: 10 * time.Millisecond}, policySet: true,
			sleep: func(context.Context, time.Duration) error { return nil },
		}
		calls := 0
		val, err := retryReadCost(ctx, rr, StatePreparing, 0, func() (string, error) {
			calls++
			switch calls {
			case 1:
				return "", drive.ErrUnauthorized
			case 2:
				return "", drive.ErrTransient
			default:
				return "ok", nil
			}
		})
		if err != nil || val != "ok" || calls != 3 || drv.refreshCalls != 1 {
			t.Fatalf("retryReadCost = (%q, %v) calls=%d refresh=%d", val, err, calls, drv.refreshCalls)
		}
	})

	// 3. Create: MaxRetries=1, 401 -> refresh -> lookup 404 -> 503 -> lookup 404 -> success.
	t.Run("Create_401_Then_503_SucceedsWithOneRetry", func(t *testing.T) {
		job := &Job{
			ID: "u-create", Direction: DirectionUpload, RemoteParentID: "root",
			OriginalName: "f.bin", TotalBytes: int64(len(payload)), ChunkSize: 8, State: StateQueued,
		}
		store := newMemUploadStore(job)
		drv := &retryClassDrive{
			onCreate: func(call int) (string, error) {
				switch call {
				case 1:
					return "", drive.ErrUnauthorized
				case 2:
					return "", drive.ErrTransient
				default:
					return "https://example.invalid/session", nil
				}
			},
			onPut: func(int, int64, int64) (drive.ChunkResult, error) {
				return drive.ChunkResult{
					Completed: true,
					Entry:     &drive.RemoteEntry{ID: "gen-id-1", Parents: []string{"root"}, Size: int64(len(payload)), SHA256Checksum: sha},
				}, nil
			},
		}
		up := NewUploader(store, drv, noopSleepProtector{})
		up.SetRetryPolicy(RetryPolicy{MaxRetries: 1, BaseDelay: time.Millisecond, CapDelay: 10 * time.Millisecond})
		if _, err := up.RunUpload(ctx, job.ID, memBytesSource{data: payload}); err != nil {
			t.Fatalf("RunUpload(create 401+503) = %v", err)
		}
		if drv.createCalls != 3 || drv.refreshCalls != 1 || drv.lookupCalls != 2 {
			t.Fatalf("calls: create=%d refresh=%d lookup=%d, want 3/1/2", drv.createCalls, drv.refreshCalls, drv.lookupCalls)
		}
	})

	// 4. Second 401 -> ActionRequired (CategoryAuthRequired), only 1 refresh.
	t.Run("Second401FailsWithAuthRequired", func(t *testing.T) {
		job := &Job{
			ID: "u-2x401", Direction: DirectionUpload, RemoteParentID: "root",
			OriginalName: "f.bin", TotalBytes: int64(len(payload)), ChunkSize: 4, State: StateQueued,
		}
		store := newMemUploadStore(job)
		drv := &retryClassDrive{
			onPut: func(int, int64, int64) (drive.ChunkResult, error) {
				return drive.ChunkResult{}, drive.ErrUnauthorized
			},
		}
		up := NewUploader(store, drv, noopSleepProtector{})
		up.SetRetryPolicy(RetryPolicy{MaxRetries: 2, BaseDelay: time.Millisecond, CapDelay: 10 * time.Millisecond})
		if _, err := up.RunUpload(ctx, job.ID, memBytesSource{data: payload}); !errors.Is(err, drive.ErrUnauthorized) {
			t.Fatalf("RunUpload(2x401) = %v, want ErrUnauthorized", err)
		}
		saved, _ := store.GetJob(ctx, job.ID)
		if drv.refreshCalls != 1 || saved.State != StateActionRequired || saved.ErrorCategory != CategoryAuthRequired {
			t.Fatalf("refresh=%d state=%s cat=%s", drv.refreshCalls, saved.State, saved.ErrorCategory)
		}
	})

	// 5. MaxRetries=0 still permits independent 401 refresh; long Retry-After fails with CategoryRateLimit.
	t.Run("ZeroRetriesAndLongRetryAfter", func(t *testing.T) {
		job := &Job{ID: "u-zero", Direction: DirectionDownload, State: StatePreparing}
		store := newMemUploadStore(job)
		drv := &retryClassDrive{}
		rr := &requestRetry{
			store: store, id: job.ID, client: drv,
			policy: RetryPolicy{MaxRetries: 0, BaseDelay: time.Millisecond, CapDelay: 10 * time.Millisecond}, policySet: true,
			sleep: func(context.Context, time.Duration) error { return nil },
		}
		calls := 0
		if _, err := retryReadCost(ctx, rr, StatePreparing, 0, func() (int, error) {
			calls++
			if calls == 1 {
				return 0, drive.ErrUnauthorized
			}
			return 42, nil
		}); err != nil || calls != 2 || drv.refreshCalls != 1 {
			t.Fatalf("MaxRetries=0 401 refresh failed: err=%v calls=%d refresh=%d", err, calls, drv.refreshCalls)
		}

		longRL := &drive.RequestError{StatusCode: 429, RetryAfter: time.Hour, Kind: drive.ErrRateLimit}
		if err := rr.wait(ctx, StatePreparing, 0, longRL); !errors.Is(err, drive.ErrRateLimit) {
			t.Fatalf("long Retry-After wait() = %v, want ErrRateLimit", err)
		}
		_ = rr.fail(ctx, longRL)
		saved, _ := store.GetJob(ctx, job.ID)
		if saved.State != StateFailedRecoverable || saved.ErrorCategory != CategoryRateLimit {
			t.Fatalf("long Retry-After state=%s cat=%s", saved.State, saved.ErrorCategory)
		}
	})

	// 6. Stalled prefix -> CategoryNoProgress; lost final reply -> reconciled by lookup.
	t.Run("StalledPrefixAndLostFinalReply", func(t *testing.T) {
		job := &Job{
			ID: "u-stall", Direction: DirectionUpload, RemoteParentID: "root",
			OriginalName: "f.bin", TotalBytes: int64(len(payload)), ChunkSize: 4, State: StateQueued,
		}
		store := newMemUploadStore(job)
		drv := &retryClassDrive{
			onPut: func(int, int64, int64) (drive.ChunkResult, error) {
				return drive.ChunkResult{ConfirmedBytes: 0}, nil
			},
		}
		up := NewUploader(store, drv, noopSleepProtector{})
		up.maxNoProgress = 2
		if _, err := up.RunUpload(ctx, job.ID, memBytesSource{data: payload}); err == nil {
			t.Fatal("stalled upload = nil, want error")
		}
		saved, _ := store.GetJob(ctx, job.ID)
		if saved.State != StateFailedRecoverable || saved.ErrorCategory != CategoryNoProgress {
			t.Fatalf("stalled state=%s cat=%s, want FailedRecoverable/no_progress", saved.State, saved.ErrorCategory)
		}

		// Lost final PUT reply reconciles by generated ID lookup.
		job2 := &Job{
			ID: "u-lost-final", Direction: DirectionUpload, RemoteParentID: "root",
			OriginalName: "f.bin", TotalBytes: int64(len(payload)), ChunkSize: 8, State: StateQueued,
		}
		store2 := newMemUploadStore(job2)
		drv2 := &retryClassDrive{
			onPut: func(int, int64, int64) (drive.ChunkResult, error) {
				return drive.ChunkResult{}, drive.ErrTransient
			},
			onLookup: func(_ int, fileID string) (*drive.RemoteEntry, error) {
				return &drive.RemoteEntry{ID: fileID, Parents: []string{"root"}, Size: int64(len(payload)), SHA256Checksum: sha}, nil
			},
		}
		up2 := NewUploader(store2, drv2, noopSleepProtector{})
		up2.SetRetryPolicy(RetryPolicy{MaxRetries: 0, BaseDelay: time.Millisecond, CapDelay: 10 * time.Millisecond})
		entry, err := up2.RunUpload(ctx, job2.ID, memBytesSource{data: bytes.Clone(payload)})
		if err != nil || entry == nil {
			t.Fatalf("lost final reply reconciliation = (%v, %v), want Completed", entry, err)
		}
		saved2, _ := store2.GetJob(ctx, job2.ID)
		if saved2.State != StateCompleted {
			t.Fatalf("lost final reply state = %s, want Completed", saved2.State)
		}
	})
}
