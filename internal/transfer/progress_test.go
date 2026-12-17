package transfer

import (
	"context"
	"testing"
	"testing/synctest"
	"time"
)

func TestR03Coalescing(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var events []TelemetrySnapshot
		var m *Manager
		m = NewManager(func(ctx context.Context, _ *Job, report func(int64)) error {
			report(10)
			report(80)
			report(45)
			<-ctx.Done()
			return ctx.Err()
		}, func(s TelemetrySnapshot) {
			m.GetJob(s.JobID) // Delivery must not hold the manager lock.
			events = append(events, s)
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
		if len(events) != 3 {
			t.Errorf("unexpected early events: %v", events)
		}
		time.Sleep(50 * time.Millisecond)
		synctest.Wait()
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
		n := len(events)
		if events[n-1].State != StatePaused || events[n-1].ConfirmedBytes != 45 {
			t.Errorf("pause failed to flush: %v", events)
		}
		time.Sleep(time.Second)
		synctest.Wait()
		if len(events) != n {
			t.Errorf("late events after pause: %v", events[n:])
		}
	})
}

func TestR03TerminalFlush(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var events []TelemetrySnapshot
		m := NewManager(func(ctx context.Context, j *Job, report func(int64)) error {
			report(10)
			report(100)
			return nil
		}, func(s TelemetrySnapshot) { events = append(events, s) })
		defer m.Shutdown()
		if err := m.Enqueue(&Job{ID: "a", TotalBytes: 100}); err != nil {
			t.Fatal(err)
		}
		synctest.Wait()
		if len(events) != 3 || events[2].State != StateCompleted || events[2].ConfirmedBytes != 100 {
			t.Fatalf("missing immediate completion: %v", events)
		}
		time.Sleep(time.Second)
		synctest.Wait()
		if len(events) != 3 {
			t.Errorf("late progress: %v", events)
		}
	})
}
