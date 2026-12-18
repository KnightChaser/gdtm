package transfer

import (
	"context"
	"slices"
	"sync"
	"testing"
	"testing/synctest"
	"time"
)

// Virtual time controls timer deadlines, but advancing the clock does not
// synchronize an earlier assertion with the next timer callback.
type snapshotLog struct {
	mu     sync.Mutex
	events []TelemetrySnapshot
}

func (l *snapshotLog) record(s TelemetrySnapshot) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.events = append(l.events, s)
}

func (l *snapshotLog) snapshot() []TelemetrySnapshot {
	l.mu.Lock()
	defer l.mu.Unlock()
	return slices.Clone(l.events)
}

func TestSnapshotCoalescing(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var log snapshotLog
		var m *Manager
		m = NewManager(func(ctx context.Context, _ *Job, report func(int64)) error {
			report(10)
			report(80)
			report(45)
			<-ctx.Done()
			return ctx.Err()
		}, func(s TelemetrySnapshot) {
			m.GetJob(s.JobID) // Delivery must not hold the manager lock.
			log.record(s)
		})
		defer m.Shutdown()
		if err := m.Enqueue(&Job{ID: "a", TotalBytes: 100}); err != nil {
			t.Fatal(err)
		}
		synctest.Wait()
		time.Sleep(200 * time.Millisecond)
		if err := m.Enqueue(&Job{ID: "b", TotalBytes: 200}); err != nil {
			t.Fatal(err)
		}
		synctest.Wait()
		events := log.snapshot()
		if len(events) != 3 {
			t.Errorf("unexpected early events: %v", events)
		}
		time.Sleep(50 * time.Millisecond)
		synctest.Wait()
		events = log.snapshot()
		if len(events) != 4 || events[3].JobID != "a" || events[3].State != StateTransferring || events[3].ConfirmedBytes != 45 || events[3].TotalBytes != 100 {
			t.Errorf("latest checkpoint missing at 250ms: %v", events)
		}
		if err := m.Pause(context.Background(), "a"); err != nil {
			t.Fatal(err)
		}
		synctest.Wait()
		if err := m.Pause(context.Background(), "b"); err != nil {
			t.Fatal(err)
		}
		synctest.Wait()
		events = log.snapshot()
		n := len(events)
		if events[n-1].State != StatePaused || events[n-1].ConfirmedBytes != 45 {
			t.Errorf("pause failed to flush: %v", events)
		}
		time.Sleep(time.Second)
		synctest.Wait()
		events = log.snapshot()
		if len(events) != n {
			t.Errorf("late events after pause: %v", events[n:])
		}
	})
}

func TestSnapshotTerminalFlush(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var log snapshotLog
		m := NewManager(func(ctx context.Context, j *Job, report func(int64)) error {
			report(10)
			report(100)
			return nil
		}, log.record)
		defer m.Shutdown()
		if err := m.Enqueue(&Job{ID: "a", TotalBytes: 100}); err != nil {
			t.Fatal(err)
		}
		synctest.Wait()
		events := log.snapshot()
		if len(events) != 3 || events[2].State != StateCompleted || events[2].ConfirmedBytes != 100 {
			t.Fatalf("missing immediate completion: %v", events)
		}
		time.Sleep(time.Second)
		synctest.Wait()
		events = log.snapshot()
		if len(events) != 3 {
			t.Errorf("late progress: %v", events)
		}
	})
}
