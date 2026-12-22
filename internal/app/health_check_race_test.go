package app

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestHealthCheckConcurrentReset(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "gdtm.db")

	a := reopenRC01App(t, dbPath)
	defer Shutdown(a, ctx)

	startGate := make(chan struct{})
	stopReaders := make(chan struct{})
	var badResponses atomic.Int32
	var readerWG sync.WaitGroup

	// Spawn concurrent readers exercising both HealthCheck() and AppInfo() continuously.
	for i := 0; i < 4; i++ {
		readerWG.Add(1)
		go func() {
			defer readerWG.Done()
			<-startGate
			for {
				select {
				case <-stopReaders:
					return
				default:
				}
				hc := a.HealthCheck()
				if hc != "ready" && !strings.HasPrefix(hc, "error: ") {
					badResponses.Add(1)
				}
				info := a.AppInfo()
				if info.Name == "" || info.Version == "" || (info.Status != "ready" && !strings.HasPrefix(info.Status, "error: ")) {
					badResponses.Add(1)
				}
			}
		}()
	}

	close(startGate)

	// Repeatedly exercise both injected failed resets (entering unavailable state) and successful recovery resets.
	for iter := 0; iter < 5; iter++ {
		a.mu.Lock()
		a.reinitDBFn = func(context.Context, string) error {
			return errors.New("injected reinit failure")
		}
		a.mu.Unlock()
		if err := a.ClearLocalData(); err == nil {
			close(stopReaders)
			readerWG.Wait()
			t.Fatalf("iter %d: ClearLocalData(injected failure) = nil, want error", iter)
		}
		if hc := a.HealthCheck(); !strings.HasPrefix(hc, "error: ") {
			close(stopReaders)
			readerWG.Wait()
			t.Fatalf("iter %d: HealthCheck() while unavailable = %q, want error prefix", iter, hc)
		}
		if info := a.AppInfo(); !strings.HasPrefix(info.Status, "error: ") {
			close(stopReaders)
			readerWG.Wait()
			t.Fatalf("iter %d: AppInfo().Status while unavailable = %q, want error prefix", iter, info.Status)
		}

		a.mu.Lock()
		a.reinitDBFn = nil
		a.mu.Unlock()
		if err := a.ClearLocalData(); err != nil {
			close(stopReaders)
			readerWG.Wait()
			t.Fatalf("iter %d: ClearLocalData(recovery) = %v, want nil", iter, err)
		}
		if hc := a.HealthCheck(); hc != "ready" {
			close(stopReaders)
			readerWG.Wait()
			t.Fatalf("iter %d: HealthCheck() after recovery = %q, want ready", iter, hc)
		}
	}

	close(stopReaders)
	done := make(chan struct{})
	go func() {
		readerWG.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("readers did not exit promptly")
	}
	if bad := badResponses.Load(); bad != 0 {
		t.Fatalf("observed %d inconsistent HealthCheck/AppInfo responses", bad)
	}
}
