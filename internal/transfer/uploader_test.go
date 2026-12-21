package transfer

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"sync"
	"testing"
	"time"

	"github.com/KnightChaser/gdtm/internal/drive"
)

type memUploadStore struct {
	mu   sync.Mutex
	jobs map[JobID]*Job
}

func newMemUploadStore(j *Job) *memUploadStore {
	cp := *j
	return &memUploadStore{jobs: map[JobID]*Job{j.ID: &cp}}
}

func (m *memUploadStore) GetJob(_ context.Context, id JobID) (*Job, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	j, ok := m.jobs[id]
	if !ok {
		return nil, errors.New("not found")
	}
	cp := *j
	return &cp, nil
}

func (m *memUploadStore) UpdateJobState(_ context.Context, id JobID, to State, errCat, errMsg string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	j := m.jobs[id]
	if err := ValidateTransition(j.State, to); err != nil {
		return err
	}
	j.State = to
	j.ErrorCategory = errCat
	j.SanitizedError = errMsg
	return nil
}

func (m *memUploadStore) SaveEvidence(_ context.Context, j *Job) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	current := m.jobs[j.ID]
	current.SourceChecksum, current.RemoteChecksum = j.SourceChecksum, j.RemoteChecksum
	current.VerificationLevel, current.VerificationResult = j.VerificationLevel, j.VerificationResult
	current.FinalizationIntent, current.RemoteVersion = j.FinalizationIntent, j.RemoteVersion
	if j.LocalFileIdentity != "" {
		current.LocalFileIdentity = j.LocalFileIdentity
	}
	return nil
}

func (m *memUploadStore) SaveRemoteFileID(_ context.Context, id JobID, remoteFileID string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.jobs[id].RemoteFileID = remoteFileID
	return nil
}

func (m *memUploadStore) SaveEncryptedSessionURI(_ context.Context, id JobID, ct []byte, at time.Time) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.jobs[id].EncryptedSessionURI = append([]byte(nil), ct...)
	m.jobs[id].SessionLastActiveAt = &at
	return nil
}

func (m *memUploadStore) UpdateConfirmedOffset(_ context.Context, id JobID, offset int64, at time.Time) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.jobs[id].ConfirmedOffset = offset
	m.jobs[id].CheckpointAt = &at
	return nil
}

type noopProtector struct{}

func (noopProtector) Protect(p []byte) ([]byte, error) { return append([]byte("enc:"), p...), nil }
func (noopProtector) Unprotect(c []byte) ([]byte, error) {
	return bytes.TrimPrefix(c, []byte("enc:")), nil
}

type bytesSource struct {
	data []byte
}

func (b bytesSource) ReadAt(p []byte, off int64) (int, error) {
	if off >= int64(len(b.data)) {
		return 0, io.EOF
	}
	n := copy(p, b.data[off:])
	if n < len(p) {
		return n, io.EOF
	}
	return n, nil
}

func (b bytesSource) Size() int64 { return int64(len(b.data)) }

type mockDrive struct {
	mu              sync.Mutex
	buf             []byte
	confirmed       int64
	partialAckOnce  bool
	dropFinalResp   bool
	expireOnProbe   bool
	sentOffsets     []int64
	zeroByteCreated bool
}

func (m *mockDrive) GenerateID(context.Context) (string, error) {
	return "pregen-id-1", nil
}

func (m *mockDrive) GetFileMetadata(_ context.Context, fileID string) (*drive.RemoteEntry, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.confirmed == int64(len(m.buf)) && len(m.buf) > 0 {
		return &drive.RemoteEntry{ID: fileID, Size: int64(len(m.buf)), SHA256Checksum: sha256Hex(m.buf)}, nil
	}
	return nil, errors.New("not found")
}

func (m *mockDrive) CreateZeroByteFile(_ context.Context, req drive.InitUploadRequest) (*drive.RemoteEntry, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.zeroByteCreated = true
	return &drive.RemoteEntry{ID: req.FileID, Name: req.Name, Size: 0, SHA256Checksum: sha256Hex(nil)}, nil
}

func (m *mockDrive) InitiateResumableUpload(_ context.Context, req drive.InitUploadRequest) (string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.buf = make([]byte, req.TotalBytes)
	return "https://upload.example.test/session/1", nil
}

func (m *mockDrive) UploadChunk(_ context.Context, _ string, r io.Reader, offset, length, total int64) (drive.ChunkResult, error) {
	data, err := io.ReadAll(r)
	if err != nil {
		return drive.ChunkResult{}, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.sentOffsets = append(m.sentOffsets, offset)

	ackLen := int64(len(data))
	if m.partialAckOnce && ackLen > 4 {
		ackLen = 4
		m.partialAckOnce = false
	}
	copy(m.buf[offset:offset+ackLen], data[:ackLen])
	if offset+ackLen > m.confirmed {
		m.confirmed = offset + ackLen
	}

	if m.confirmed == total {
		if m.dropFinalResp {
			return drive.ChunkResult{}, errors.New("simulated connection drop on final 200")
		}
		return drive.ChunkResult{
			Completed:      true,
			ConfirmedBytes: total,
			Entry:          &drive.RemoteEntry{ID: "pregen-id-1", Size: total, SHA256Checksum: sha256Hex(m.buf)},
		}, nil
	}
	return drive.ChunkResult{Completed: false, ConfirmedBytes: m.confirmed}, nil
}

func (m *mockDrive) ProbeUploadSession(_ context.Context, _ string, total int64) (drive.ChunkResult, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.expireOnProbe {
		return drive.ChunkResult{}, drive.ErrSessionExpired
	}
	return drive.ChunkResult{Completed: false, ConfirmedBytes: m.confirmed}, nil
}

func TestUploaderByteIdenticalAndPartialAck(t *testing.T) {
	payload := []byte("0123456789abcdefghijklmnopqrstuvwxyz") // 36 bytes; chunk=16 -> 16, 16, 4
	store := newMemUploadStore(&Job{
		ID:           "u1",
		Direction:    DirectionUpload,
		OriginalName: "test.bin",
		TotalBytes:   int64(len(payload)),
		ChunkSize:    16,
		State:        StateQueued,
	})
	drv := &mockDrive{partialAckOnce: true}
	up := NewUploader(store, drv, noopProtector{})

	entry, err := up.RunUpload(context.Background(), "u1", bytesSource{data: payload})
	if err != nil {
		t.Fatalf("RunUpload() error = %v", err)
	}
	if entry.ID != "pregen-id-1" {
		t.Fatalf("entry.ID = %q, want pregen-id-1", entry.ID)
	}
	if sha256Hex(drv.buf) != sha256Hex(payload) {
		t.Fatal("uploaded bytes do not match original payload")
	}
}

func TestUploaderZeroByteAndLostFinalResponseAndSessionExpiry(t *testing.T) {
	// Zero-byte
	zStore := newMemUploadStore(&Job{
		ID: "z1", Direction: DirectionUpload, OriginalName: "empty.bin", TotalBytes: 0, ChunkSize: 16, State: StateQueued,
	})
	zDrv := &mockDrive{}
	if _, err := NewUploader(zStore, zDrv, noopProtector{}).RunUpload(context.Background(), "z1", bytesSource{}); err != nil {
		t.Fatalf("zero-byte RunUpload() error = %v", err)
	}
	if !zDrv.zeroByteCreated || len(zDrv.sentOffsets) != 0 {
		t.Fatal("zero-byte upload must use CreateZeroByteFile and send no chunks")
	}

	// Lost final response reconciles same pre-generated ID
	payload := []byte("hello-world-1234")
	lStore := newMemUploadStore(&Job{
		ID: "l1", Direction: DirectionUpload, OriginalName: "lost.bin", TotalBytes: int64(len(payload)), ChunkSize: 16, State: StateQueued,
	})
	lDrv := &mockDrive{dropFinalResp: true}
	entry, err := NewUploader(lStore, lDrv, noopProtector{}).RunUpload(context.Background(), "l1", bytesSource{data: payload})
	if err != nil || entry.ID != "pregen-id-1" {
		t.Fatalf("lost final response reconciliation = (%+v, %v)", entry, err)
	}

	// Forced session expiration -> ActionRequired
	eStore := newMemUploadStore(&Job{
		ID: "e1", SourceChecksum: sha256Hex(make([]byte, 100)),
		Direction:           DirectionUpload,
		OriginalName:        "exp.bin",
		RemoteFileID:        "pregen-id-1",
		EncryptedSessionURI: []byte("enc:https://upload.example.test/s"),
		TotalBytes:          100,
		ChunkSize:           16,
		State:               StatePaused,
	})
	eDrv := &mockDrive{expireOnProbe: true}
	_, err = NewUploader(eStore, eDrv, noopProtector{}).RunUpload(context.Background(), "e1", bytesSource{data: make([]byte, 100)})
	if !errors.Is(err, drive.ErrSessionExpired) {
		t.Fatalf("expected ErrSessionExpired, got %v", err)
	}
	got, _ := eStore.GetJob(context.Background(), "e1")
	if got.State != StateActionRequired || got.ErrorCategory != "session_expired" {
		t.Fatalf("job state = (%s, %s), want (ActionRequired, session_expired)", got.State, got.ErrorCategory)
	}
}

func TestUploaderResumeDoesNotResendConfirmedPrefix(t *testing.T) {
	payload := []byte("AAAABBBBCCCCDDDD")
	store := newMemUploadStore(&Job{
		ID: "r1", SourceChecksum: sha256Hex(payload),
		Direction:           DirectionUpload,
		OriginalName:        "res.bin",
		RemoteFileID:        "pregen-id-1",
		EncryptedSessionURI: []byte("enc:https://upload.example.test/s"),
		ConfirmedOffset:     8,
		TotalBytes:          16,
		ChunkSize:           8,
		State:               StatePaused,
	})
	drv := &mockDrive{
		buf:       append([]byte("AAAABBBB"), make([]byte, 8)...),
		confirmed: 8,
	}
	if _, err := NewUploader(store, drv, noopProtector{}).RunUpload(context.Background(), "r1", bytesSource{data: payload}); err != nil {
		t.Fatalf("resume RunUpload() error = %v", err)
	}
	if len(drv.sentOffsets) != 1 || drv.sentOffsets[0] != 8 {
		t.Fatalf("sentOffsets = %v, want [8]", drv.sentOffsets)
	}
}

func sha256Hex(b []byte) string {
	s := sha256.Sum256(b)
	return fmt.Sprintf("%s", hex.EncodeToString(s[:]))
}
