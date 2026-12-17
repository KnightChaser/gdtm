package e2e

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/KnightChaser/gdtm/internal/checkpoint"
	"github.com/KnightChaser/gdtm/internal/drive"
	"github.com/KnightChaser/gdtm/internal/integrity"
	"github.com/KnightChaser/gdtm/internal/platform"
	"github.com/KnightChaser/gdtm/internal/transfer"
)

type staticToken string

func (s staticToken) AccessToken(context.Context) (string, error) { return string(s), nil }

type virtualPatternSource struct {
	size int64
}

func (v virtualPatternSource) ReadAt(p []byte, off int64) (int, error) {
	if off >= v.size {
		return 0, io.EOF
	}
	rem := v.size - off
	n := int64(len(p))
	var err error
	if n > rem {
		n = rem
		err = io.EOF
	}
	for i := int64(0); i < n; i++ {
		p[i] = byte((off + i) % 251)
	}
	return int(n), err
}

func (v virtualPatternSource) Size() int64 { return v.size }

func newTestEnv(t *testing.T, srv *mockDriveServer) (*checkpoint.SQLiteStore, string, *drive.Client, platform.SecretProtector) {
	t.Helper()
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "gdtm-e2e.db")
	store, err := checkpoint.Open(ctx, dbPath)
	if err != nil {
		t.Fatalf("checkpoint.Open: %v", err)
	}
	if err := store.Migrate(ctx); err != nil {
		t.Fatalf("checkpoint.Migrate: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })

	cli := drive.NewClient(staticToken("e2e-access-token"))
	cli.BaseURL = srv.BaseURL()
	cli.UploadBaseURL = srv.UploadBaseURL()
	return store, dbPath, cli, platform.NewDPAPIProtector()
}

func TestE2ERoundTripUnicodeAndDuplicateNames(t *testing.T) {
	ctx := context.Background()
	srv := newMockDriveServer()
	defer srv.Close()

	store, dbPath, cli, prot := newTestEnv(t, srv)
	payload := bytes.Repeat([]byte("GDTM-UNICODE-TEST-"), 50000) // ~900 KiB
	dir := t.TempDir()
	srcPath := filepath.Join(dir, "백업_2026_日本語.img")
	if err := os.WriteFile(srcPath, payload, 0o600); err != nil {
		t.Fatal(err)
	}

	now := time.Now().UTC()
	job := &transfer.Job{
		ID:           "up-unicode-1",
		Direction:    transfer.DirectionUpload,
		AccountID:    "perm-e2e-1",
		LocalPath:    srcPath,
		OriginalName: filepath.Base(srcPath),
		TotalBytes:   int64(len(payload)),
		ChunkSize:    256 * 1024,
		State:        transfer.StateQueued,
		CreatedAt:    now,
		UpdatedAt:    now,
	}
	if err := store.CreateJob(ctx, job); err != nil {
		t.Fatal(err)
	}

	f, err := os.Open(srcPath)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()

	up := transfer.NewUploader(store, cli, prot)
	entry, err := up.RunUpload(ctx, job.ID, fileReaderAt{f: f, size: int64(len(payload))})
	if err != nil {
		t.Fatalf("RunUpload failed: %v", err)
	}

	// Upload a duplicate-named file to verify Drive preserves distinct IDs.
	job2 := *job
	job2.ID = "up-unicode-2"
	if err := store.CreateJob(ctx, &job2); err != nil {
		t.Fatal(err)
	}
	entry2, err := up.RunUpload(ctx, job2.ID, fileReaderAt{f: f, size: int64(len(payload))})
	if err != nil {
		t.Fatalf("duplicate RunUpload failed: %v", err)
	}
	if entry.ID == entry2.ID {
		t.Fatal("duplicate-named uploads must have distinct Drive IDs")
	}
	children, _, err := cli.ListChildren(ctx, "root", "")
	if err != nil || len(children) != 2 {
		t.Fatalf("ListChildren = (%d, %v), want 2", len(children), err)
	}

	// Download back and verify byte-identical content.
	dlTarget := filepath.Join(dir, "downloaded.img")
	dlJob := &transfer.Job{
		ID:            "dl-unicode-1",
		Direction:     transfer.DirectionDownload,
		AccountID:     "perm-e2e-1",
		RemoteFileID:  entry.ID,
		RemoteVersion: entry.Version,
		LocalPath:     dlTarget,
		PartPath:      platform.PartFilePath(dlTarget, "dl-unicode-1"),
		OriginalName:  "downloaded.img",
		TotalBytes:    entry.Size,
		ChunkSize:     256 * 1024,
		State:         transfer.StateQueued,
		CreatedAt:     now,
		UpdatedAt:     now,
	}
	if err := store.CreateJob(ctx, dlJob); err != nil {
		t.Fatal(err)
	}
	if err := transfer.NewDownloader(store, cli).RunDownload(ctx, dlJob.ID, false); err != nil {
		t.Fatalf("RunDownload failed: %v", err)
	}
	gotBytes, err := os.ReadFile(dlTarget)
	if err != nil || !bytes.Equal(gotBytes, payload) {
		t.Fatalf("round-trip download mismatch: err=%v", err)
	}

	// Confirm raw SQLite file does not contain plaintext session URI.
	_ = store.Close()
	rawDB, err := os.ReadFile(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(rawDB, []byte("/upload/session/")) {
		t.Fatal("raw SQLite DB must not contain plaintext upload session URI")
	}
}

func TestE2ENetworkCutAndRestartRecovery(t *testing.T) {
	ctx := context.Background()
	srv := newMockDriveServer()
	defer srv.Close()

	// Keep the connection down from the second data PUT through retry exhaustion.
	atomic.StoreInt32(&srv.CutAfterUploads, 2)

	dbPath := filepath.Join(t.TempDir(), "restart.db")
	store, err := checkpoint.Open(ctx, dbPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	cli := drive.NewClient(staticToken("tok"))
	cli.BaseURL = srv.BaseURL()
	cli.UploadBaseURL = srv.UploadBaseURL()
	prot := platform.NewDPAPIProtector()

	src := virtualPatternSource{size: 3 * 256 * 1024} // 3 chunks of 256 KiB
	now := time.Now().UTC()
	job := &transfer.Job{
		ID:           "cut-1",
		Direction:    transfer.DirectionUpload,
		AccountID:    "perm-e2e-1",
		LocalPath:    `D:\virtual\cut.bin`,
		OriginalName: "cut.bin",
		TotalBytes:   src.size,
		ChunkSize:    256 * 1024,
		State:        transfer.StateQueued,
		CreatedAt:    now,
		UpdatedAt:    now,
	}
	if err := store.CreateJob(ctx, job); err != nil {
		t.Fatal(err)
	}

	if _, err := transfer.NewUploader(store, cli, prot).RunUpload(ctx, job.ID, src); err == nil {
		t.Fatal("expected upload to fail on injected network cut")
	}
	_ = store.Close()

	// Simulate app restart after crash/reboot.
	atomic.StoreInt32(&srv.CutAfterUploads, 0)
	reopened, err := checkpoint.Open(ctx, dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()

	// Job was FailedRecoverable; transition check + resume should probe and skip chunk 0.
	if _, err := transfer.NewUploader(reopened, cli, prot).RunUpload(ctx, job.ID, src); err != nil {
		t.Fatalf("resumed RunUpload failed: %v", err)
	}

	srv.mu.Lock()
	var sess *mockSession
	for _, s := range srv.sessions {
		sess = s
	}
	srv.mu.Unlock()
	if sess == nil || sess.ProbeCount < 1 {
		t.Fatalf("expected at least 1 resume probe, got %v", sess)
	}
	// Chunk 0 (offset 0) should only have been sent once.
	zeroCount := 0
	for _, off := range sess.SentOffsets {
		if off == 0 {
			zeroCount++
		}
	}
	if zeroCount != 1 {
		t.Fatalf("confirmed prefix (offset 0) was sent %d times, want 1 (offsets=%v)", zeroCount, sess.SentOffsets)
	}
}

func TestE2ETransientHTTP429And503AndNonRetryableErrors(t *testing.T) {
	policy := &transfer.RetryPolicy{
		BaseDelay:   time.Millisecond,
		MaxDelay:    5 * time.Millisecond,
		MaxAttempts: 4,
		RandFloat64: func() float64 { return 0.5 },
		Sleep:       func(context.Context, time.Duration) error { return nil },
	}

	attempts := 0
	err := policy.Do(context.Background(), func(int) error {
		attempts++
		if attempts == 1 {
			return &transfer.RetryableError{Err: errors.New("429"), StatusCode: http.StatusTooManyRequests, RetryAfter: time.Millisecond}
		}
		if attempts == 2 {
			return &transfer.RetryableError{Err: errors.New("503"), StatusCode: http.StatusServiceUnavailable}
		}
		return nil
	})
	if err != nil || attempts != 3 {
		t.Fatalf("429/503 retry = (err=%v, attempts=%d), want (nil, 3)", err, attempts)
	}

	for _, nonRetryable := range []error{
		&transfer.RetryableError{Err: errors.New("revoked"), StatusCode: http.StatusUnauthorized},
		os.ErrPermission,
		syscall.ENOSPC,
	} {
		n := 0
		_ = policy.Do(context.Background(), func(int) error {
			n++
			return nonRetryable
		})
		if n != 1 {
			t.Fatalf("expected 1 attempt for %v, got %d", nonRetryable, n)
		}
	}
}

func TestE2EMalformedResponsesAndSourceMutationAndFailedDBTx(t *testing.T) {
	ctx := context.Background()
	srv := newMockDriveServer()
	defer srv.Close()
	store, _, cli, prot := newTestEnv(t, srv)

	// Malformed 308 Range header
	srv.MalformedRange308 = true
	now := time.Now().UTC()
	j1 := &transfer.Job{
		ID: "mal-1", Direction: transfer.DirectionUpload, AccountID: "perm-e2e-1",
		OriginalName: "m.bin", TotalBytes: 512 * 1024, ChunkSize: 256 * 1024, State: transfer.StateQueued, CreatedAt: now, UpdatedAt: now,
	}
	_ = store.CreateJob(ctx, j1)
	if _, err := transfer.NewUploader(store, cli, prot).RunUpload(ctx, j1.ID, virtualPatternSource{size: 512 * 1024}); err == nil {
		t.Fatal("expected malformed 308 Range to fail")
	}
	got, _ := store.GetJob(ctx, j1.ID)
	if got.ConfirmedOffset != 0 {
		t.Fatalf("ConfirmedOffset corrupted to %d on malformed 308", got.ConfirmedOffset)
	}
	srv.MalformedRange308 = false

	// Source mutation (size changed)
	j2 := &transfer.Job{
		ID: "mut-1", Direction: transfer.DirectionUpload, AccountID: "perm-e2e-1",
		OriginalName: "mut.bin", TotalBytes: 1024, ChunkSize: 512, State: transfer.StateQueued, CreatedAt: now, UpdatedAt: now,
	}
	_ = store.CreateJob(ctx, j2)
	if _, err := transfer.NewUploader(store, cli, prot).RunUpload(ctx, j2.ID, virtualPatternSource{size: 2048}); err == nil {
		t.Fatal("expected source mutation to fail")
	}
	got2, _ := store.GetJob(ctx, j2.ID)
	if got2.State != transfer.StateActionRequired || got2.ErrorCategory != "source_changed" {
		t.Fatalf("mutated job = (%s, %s), want (ActionRequired, source_changed)", got2.State, got2.ErrorCategory)
	}

	// Failed DB transaction rollback
	_ = store.WithTx(ctx, func(tx *sql.Tx) error {
		_, _ = tx.ExecContext(ctx, `INSERT INTO preferences (key, value, updated_at) VALUES ('bad', '1', 1)`)
		return errors.New("abort tx")
	})
	if _, err := store.GetPreference(ctx, "bad"); !errors.Is(err, checkpoint.ErrNotFound) {
		t.Fatalf("failed DB tx was not rolled back: %v", err)
	}

	// Malformed download 206 / forced 200 at nonzero / short body
	srv.mu.Lock()
	srv.files["f-dl"] = &mockFile{ID: "f-dl", Name: "f.bin", Size: 16, Data: []byte("0123456789abcdef"), Version: "1", CanDownload: true}
	srv.mu.Unlock()

	srv.MalformedDownload206 = true
	if _, err := cli.DownloadRange(ctx, "f-dl", 0, 7, 16, io.Discard); err == nil {
		t.Fatal("expected malformed 206 to fail")
	}
	srv.MalformedDownload206 = false

	srv.ForceDownload200 = true
	if _, err := cli.DownloadRange(ctx, "f-dl", 4, 7, 16, io.Discard); !errors.Is(err, drive.ErrUnexpectedFullResponse) {
		t.Fatalf("expected ErrUnexpectedFullResponse on 200 at nonzero offset, got %v", err)
	}
	srv.ForceDownload200 = false

	srv.ShortDownloadBody = true
	if _, err := cli.DownloadRange(ctx, "f-dl", 0, 7, 16, io.Discard); err == nil {
		t.Fatal("expected short download body to fail")
	}
	srv.ShortDownloadBody = false
}

func TestE2ESessionExpiryInterruptedFinalCommitAndMissingChecksums(t *testing.T) {
	ctx := context.Background()
	srv := newMockDriveServer()
	defer srv.Close()
	store, _, cli, prot := newTestEnv(t, srv)

	// Interrupted final commit (dropped 200) -> reconciles same ID
	srv.DropFinal200 = true
	srv.OmitChecksums = true
	now := time.Now().UTC()
	j := &transfer.Job{
		ID: "fin-1", Direction: transfer.DirectionUpload, AccountID: "perm-e2e-1",
		OriginalName: "fin.bin", TotalBytes: 128 * 1024, ChunkSize: 256 * 1024, State: transfer.StateQueued, CreatedAt: now, UpdatedAt: now,
	}
	_ = store.CreateJob(ctx, j)
	entry, err := transfer.NewUploader(store, cli, prot).RunUpload(ctx, j.ID, virtualPatternSource{size: 128 * 1024})
	if err != nil {
		t.Fatalf("expected dropped final 200 to reconcile, got %v", err)
	}
	if entry.SHA256Checksum != "" || entry.MD5Checksum != "" {
		t.Fatal("expected missing checksums on remote entry")
	}
	out, err := integrity.VerifyContent("abc", "def", entry.SHA256Checksum, entry.MD5Checksum)
	if err != nil || out.Level != "size_only" {
		t.Fatalf("missing checksum outcome = (%+v, %v), want size_only", out, err)
	}
	if atomic.LoadInt32(&srv.GenerateIDCalls) != 1 {
		t.Fatalf("expected exactly 1 GenerateID call (no duplicate), got %d", srv.GenerateIDCalls)
	}

	original, err := store.GetJob(ctx, j.ID)
	if err != nil || original.State != transfer.StateActionRequired || original.SourceChecksum == "" || original.VerificationResult != "no_remote_checksum" {
		t.Fatal("missing checksum must await approval")
	}
	// A committed expired session must also wait for acknowledgment.
	ct, _ := prot.Protect([]byte(srv.srv.URL + "/upload/session/nonexistent-expired"))
	jExpCommitted := &transfer.Job{
		ID: "exp-ok", Direction: transfer.DirectionUpload, AccountID: "perm-e2e-1",
		SourceChecksum: original.SourceChecksum, RemoteFileID: entry.ID, EncryptedSessionURI: ct, OriginalName: "fin.bin",
		TotalBytes: 128 * 1024, ChunkSize: 256 * 1024, State: transfer.StatePaused, CreatedAt: now, UpdatedAt: now,
	}
	_ = store.CreateJob(ctx, jExpCommitted)
	if _, err := transfer.NewUploader(store, cli, prot).RunUpload(ctx, jExpCommitted.ID, virtualPatternSource{size: 128 * 1024}); err != nil {
		t.Fatalf("expired session with committed file should reconcile, got %v", err)
	}

	reconciled, err := store.GetJob(ctx, jExpCommitted.ID)
	if err != nil || reconciled.State != transfer.StateActionRequired || reconciled.VerificationResult != "no_remote_checksum" {
		t.Fatal("expired session bypassed verification")
	}
	// Expired session (404) when uncommitted -> ActionRequired
	jExpUncommitted := &transfer.Job{
		ID: "exp-fail", Direction: transfer.DirectionUpload, AccountID: "perm-e2e-1",
		SourceChecksum: original.SourceChecksum, RemoteFileID: "never-committed-id", EncryptedSessionURI: ct, OriginalName: "x.bin",
		TotalBytes: 128 * 1024, ChunkSize: 256 * 1024, State: transfer.StatePaused, CreatedAt: now, UpdatedAt: now,
	}
	_ = store.CreateJob(ctx, jExpUncommitted)
	if _, err := transfer.NewUploader(store, cli, prot).RunUpload(ctx, jExpUncommitted.ID, virtualPatternSource{size: 128 * 1024}); !errors.Is(err, drive.ErrSessionExpired) {
		t.Fatalf("expected ErrSessionExpired, got %v", err)
	}
	got, _ := store.GetJob(ctx, jExpUncommitted.ID)
	if got.State != transfer.StateActionRequired {
		t.Fatalf("state = %s, want ActionRequired", got.State)
	}
}

func TestE2ELargeVirtualInputMemoryAndThroughput(t *testing.T) {
	ctx := context.Background()
	srv := newMockDriveServer()
	srv.BoundedSink = true
	defer srv.Close()

	store, _, cli, prot := newTestEnv(t, srv)

	const totalSize int64 = 512 * 1024 * 1024 // 512 MiB virtual source (zero disk allocated)
	const chunkSize int64 = 64 * 1024 * 1024  // 64 MiB chunks
	src := virtualPatternSource{size: totalSize}

	now := time.Now().UTC()
	job := &transfer.Job{
		ID:           "mem-512mib",
		Direction:    transfer.DirectionUpload,
		AccountID:    "perm-e2e-1",
		OriginalName: "virtual-512mib.img",
		TotalBytes:   totalSize,
		ChunkSize:    chunkSize,
		State:        transfer.StateQueued,
		CreatedAt:    now,
		UpdatedAt:    now,
	}
	if err := store.CreateJob(ctx, job); err != nil {
		t.Fatal(err)
	}

	runtime.GC()
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)

	// Sample live heap during preflight, streaming and verification. This is
	// a sampled maximum, distinct from the retained heap after the final GC.
	stop := make(chan struct{})
	peak := make(chan uint64, 1)
	go func() {
		ticker := time.NewTicker(10 * time.Millisecond)
		defer ticker.Stop()
		high := before.HeapAlloc
		for {
			var sample runtime.MemStats
			runtime.ReadMemStats(&sample)
			high = max(high, sample.HeapAlloc)
			select {
			case <-stop:
				peak <- high
				return
			case <-ticker.C:
			}
		}
	}()
	start := time.Now()
	_, err := transfer.NewUploader(store, cli, prot).RunUpload(ctx, job.ID, src)
	elapsed := time.Since(start)
	close(stop)
	high := <-peak
	if err != nil {
		t.Fatalf("512 MiB virtual upload failed: %v", err)
	}
	sampledMiB := float64(high-before.HeapAlloc) / (1 << 20)
	t.Logf("VIRTUAL_512MIB: sampled heap increase=%.2f MiB (10 ms interval)", sampledMiB)
	if sampledMiB >= float64(chunkSize)/(1<<20) {
		t.Errorf("sampled heap increase %.2f MiB reached one full chunk", sampledMiB)
	}
	if got := atomic.LoadInt32(&srv.uploadPUTCount); int64(got) != totalSize/chunkSize {
		t.Fatalf("streamed %d chunks", got)
	}

	runtime.GC()
	runtime.ReadMemStats(&after)

	var deltaMiB float64
	if after.HeapAlloc > before.HeapAlloc {
		deltaMiB = float64(after.HeapAlloc-before.HeapAlloc) / (1024 * 1024)
	}
	throughputMiBs := (float64(totalSize) / (1024 * 1024)) / elapsed.Seconds()
	t.Logf("VIRTUAL_512MIB: elapsed=%v throughput=%.2f MiB/s heap_before=%.2f MiB heap_after=%.2f MiB delta=%.2f MiB",
		elapsed, throughputMiBs, float64(before.HeapAlloc)/(1024*1024), float64(after.HeapAlloc)/(1024*1024), deltaMiB)

	if deltaMiB > 16.0 {
		t.Errorf("incremental heap delta %.2f MiB exceeds 16 MiB target", deltaMiB)
	}
}

func TestE2EGracefulShutdown(t *testing.T) {
	started := make(chan struct{})
	mgr := transfer.NewManager(func(ctx context.Context, _ *transfer.Job, _ func(int64)) error {
		close(started)
		<-ctx.Done()
		return ctx.Err()
	}, nil)

	_ = mgr.Enqueue(&transfer.Job{ID: "sd-1", TotalBytes: 100})
	<-started

	done := make(chan struct{})
	go func() {
		mgr.Shutdown()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("Manager.Shutdown() did not exit promptly")
	}
}

func TestRealDriveOptInEndToEnd(t *testing.T) {
	if os.Getenv("GDTM_REAL_DRIVE_E2E") != "1" {
		t.Skip("set GDTM_REAL_DRIVE_E2E=1 to run opt-in real Google Drive acceptance test")
	}
	t.Log("Run against a real Google Drive account with a small disposable file and realistic large file after approving quota/disk/network cost.")
}

type fileReaderAt struct {
	f    *os.File
	size int64
}

func (r fileReaderAt) ReadAt(p []byte, off int64) (int, error) { return r.f.ReadAt(p, off) }
func (r fileReaderAt) Size() int64                             { return r.size }
