package transfer

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/KnightChaser/gdtm/internal/drive"
	"github.com/KnightChaser/gdtm/internal/metrics"
)

type virtualPayload int64

func (v virtualPayload) Size() int64 { return int64(v) }
func (v virtualPayload) ReadAt(p []byte, off int64) (int, error) {
	if off >= v.Size() {
		return 0, io.EOF
	}
	n := min(int64(len(p)), v.Size()-off)
	for i := range n {
		p[i] = byte((off + i) % 251)
	}
	if n < int64(len(p)) {
		return int(n), io.EOF
	}
	return int(n), nil
}

func TestVirtualChunkBoundaries(t *testing.T) {
	const src = virtualPayload(300 << 30)
	for size, want := range map[int64]int64{4 << 20: 76800, 64 << 20: 4800} {
		var count int64
		var last [1]byte
		for off := int64(0); off < src.Size(); off += size {
			section := io.NewSectionReader(src, off, size)
			if _, err := section.ReadAt(last[:], size-1); err != nil || last[0] != byte((off+size-1)%251) {
				t.Fatal("incorrect virtual range")
			}
			count++
		}
		if count != want || metrics.TotalChunks(src.Size(), size) != want {
			t.Errorf("size=%d chunks=%d", size, count)
		}
	}
}

// Model a partial ACK, a no-progress retry and a short final request.
// Read one block per virtual quarter-second to exercise the actual reader.
type pacedDrive struct {
	mockDrive
	calls int
}

func (d *pacedDrive) UploadChunk(_ context.Context, _ string, r io.Reader, off, length, total int64) (drive.ChunkResult, error) {
	if d.buf == nil {
		d.buf = make([]byte, total)
	}
	d.calls++
	for remaining := length; remaining > 0; {
		n := min(remaining, int64(8))
		start := off + length - remaining
		if _, err := io.ReadFull(r, d.buf[start:start+n]); err != nil {
			return drive.ChunkResult{}, err
		}
		remaining -= n
		time.Sleep(250 * time.Millisecond)
	}
	if d.calls == 1 {
		return drive.ChunkResult{ConfirmedBytes: 16}, nil
	}
	if d.calls == 2 {
		return drive.ChunkResult{ConfirmedBytes: off}, nil
	}
	if off+length == total {
		time.Sleep(2 * time.Second)
		return drive.ChunkResult{Completed: true, ConfirmedBytes: total, Entry: &drive.RemoteEntry{ID: "pregen-id-1", Size: total, SHA256Checksum: sha256Hex(d.buf)}}, nil
	}
	return drive.ChunkResult{ConfirmedBytes: off + length}, nil
}

type reportingStore struct {
	*memUploadStore
	report func(int64)
}

func (s reportingStore) UpdateConfirmedOffset(ctx context.Context, id JobID, n int64, at time.Time) error {
	if err := s.memUploadStore.UpdateConfirmedOffset(ctx, id, n, at); err != nil {
		return err
	}
	s.report(n)
	return nil
}

func TestPacedUploadActivityAndRates(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		type reading struct {
			InFlightBytes int64
			LocalBPS      float64
			UsefulBPS     float64
		}
		var sawLive, sawStable, sawShort, sawStall bool
		var completed int
		var last time.Time
		m := NewManager(func(ctx context.Context, j *Job, report func(int64)) error {
			queued := *j
			queued.State = StateQueued
			store := reportingStore{newMemUploadStore(&queued), report}
			d := &pacedDrive{}
			_, err := NewUploader(store, d, noopProtector{}).RunUpload(ctx, j.ID, virtualPayload(j.TotalBytes))
			if err == nil && d.calls != 6 {
				return fmt.Errorf("attempts=%d want 6", d.calls)
			}
			return err
		}, func(s TelemetrySnapshot) {
			raw, err := json.Marshal(s)
			var r reading
			if err != nil || json.Unmarshal(raw, &r) != nil {
				t.Error("nonfinite telemetry")
				return
			}
			if s.State == StateCompleted {
				completed++
				last = time.Time{}
			}
			if s.State != StateTransferring {
				if r != (reading{}) {
					t.Error("leaked activity across states")
				}
				return
			}
			if !last.IsZero() && s.Timestamp.Sub(last) < 250*time.Millisecond {
				t.Error("more than four activity samples per second")
			}
			last = s.Timestamp
			if r.LocalBPS < 0 || r.UsefulBPS < 0 {
				t.Error("negative throughput")
			}
			if r.InFlightBytes < 0 || r.InFlightBytes > min(int64(32), s.TotalBytes-s.ConfirmedBytes) {
				t.Errorf("double counted at %d: %+v", s.ConfirmedBytes, r)
			}
			if s.ConfirmedBytes == 0 && r.InFlightBytes == 0 && r.LocalBPS != 0 {
				t.Errorf("nonzero speed without current or confirmed activity: job=%s time=%s sample=%+v", s.JobID, s.Timestamp, r)
			}
			if s.ConfirmedBytes <= 16 && r.UsefulBPS != 0 {
				t.Error("unstable ETA during retry")
			}
			if r.InFlightBytes > 0 && r.LocalBPS > 0 {
				sawLive = true
			}
			if s.ConfirmedBytes >= 80 && r.UsefulBPS > 0 {
				sawStable = true
			}
			if s.ConfirmedBytes == 112 && r.InFlightBytes == 5 {
				sawShort = true
				if r.LocalBPS == 0 && r.UsefulBPS == 0 {
					sawStall = true
				}
			}
		})
		defer m.Shutdown()
		for _, id := range []JobID{"a", "b"} {
			if err := m.Enqueue(&Job{ID: id, Direction: DirectionUpload, TotalBytes: 117, ChunkSize: 32}); err != nil {
				t.Fatal(err)
			}
		}
		time.Sleep(20 * time.Second)
		synctest.Wait()
		if completed != 2 || !sawLive || !sawStable || !sawShort || !sawStall {
			t.Errorf("completed=%d live=%t stable=%t short=%t stalled=%t", completed, sawLive, sawStable, sawShort, sawStall)
		}
	})
}

func TestTimerBetweenResponseAndCommit(t *testing.T) {
	now := time.Unix(0, 0)
	var window activityWindow
	window.reset(func() time.Time { return now }, 0)
	window.current = &attempt{length: 32}
	window.current.bytes.Store(32)
	now = now.Add(time.Second)
	if got := window.sample(now, 0); got.InFlightBytes != 32 || got.LocalBPS != 32 {
		t.Fatalf("initial reading %+v", got)
	}
	window.current.finished.Store(true)
	if got := window.sample(now, 0); got != (Activity{}) {
		t.Fatalf("stale reading during commit: %+v", got)
	}
	window.commit(32)
	now = now.Add(time.Second / 2)
	if got := window.sample(now, 32); got.InFlightBytes != 0 || got.LocalBPS != 32/1.5 || got.UsefulBPS != 0 {
		t.Fatalf("ACK counted twice or unstable ETA: %+v", got)
	}
}

type slowHashReader struct {
	chunks [][]byte
	delay  time.Duration
}

func (s *slowHashReader) Read(p []byte) (int, error) {
	if len(s.chunks) == 0 {
		return 0, io.EOF
	}
	time.Sleep(s.delay)
	n := copy(p, s.chunks[0])
	s.chunks = s.chunks[1:]
	return n, nil
}

func TestHashProgressSlowReaderEmptyAndRetired(t *testing.T) {
	var mu sync.Mutex
	var snaps []TelemetrySnapshot
	var mgr *Manager
	mgr = NewManager(func(ctx context.Context, j *Job, _ func(int64)) error {
		mgr.mu.Lock()
		mgr.jobs[j.ID].State = StatePreparing
		mgr.mu.Unlock()
		r, finish := trackHashReader(ctx, PhaseFingerprint, 8, &slowHashReader{
			chunks: [][]byte{[]byte("abcd"), []byte("efgh")},
			delay:  60 * time.Millisecond,
		})
		_, _ = io.ReadAll(r)
		finish()
		return nil
	}, func(s TelemetrySnapshot) {
		mu.Lock()
		snaps = append(snaps, s)
		mu.Unlock()
	})
	mgr.emitInterval = 20 * time.Millisecond
	defer mgr.Shutdown()

	if err := mgr.Enqueue(&Job{ID: "h1", TotalBytes: 8}); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if j, ok := mgr.GetJob("h1"); ok && j.State == StateCompleted {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}

	mu.Lock()
	var sawHash bool
	for _, s := range snaps {
		if s.Activity.Hash != nil {
			sawHash = true
			if s.ConfirmedBytes != 0 {
				t.Fatalf("hash snapshot mutated ConfirmedBytes = %d", s.ConfirmedBytes)
			}
			if s.Activity.Hash.Phase != PhaseFingerprint {
				t.Fatalf("unexpected phase %s", s.Activity.Hash.Phase)
			}
		}
	}
	mu.Unlock()
	if !sawHash {
		t.Fatal("expected intermediate hash progress snapshots")
	}

	// Empty file and failed read should complete/fail cleanly without NaN.
	var win hashWindow
	now := time.Unix(1000, 0)
	win.start(func() time.Time { return now }, PhaseVerifyDownload, 0)
	p := win.sample(now)
	if p == nil || p.TotalBytes != 0 || p.BytesPerSec != 0 {
		t.Fatalf("empty hash sample = %+v", p)
	}
}
