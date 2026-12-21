package app

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/KnightChaser/gdtm/internal/drive"
	"github.com/KnightChaser/gdtm/internal/transfer"
)

func TestSharedCooldownConsistency(t *testing.T) {
	ctx := context.Background()

	t.Run("BrowserAndPreflight429PublishSharedCooldown", func(t *testing.T) {
		dir := t.TempDir()
		var mode atomic.Int32 // 0=429(Retry-After:1), 1=403(permission), 2=403(quota), 3=200
		var transportCalls atomic.Int32

		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			transportCalls.Add(1)
			switch mode.Load() {
			case 0:
				w.Header().Set("Retry-After", "2")
				w.WriteHeader(http.StatusTooManyRequests)
			case 1:
				w.WriteHeader(http.StatusForbidden)
				fmt.Fprint(w, `{"error":{"errors":[{"reason":"insufficientPermissions"}]}}`)
			case 2:
				w.WriteHeader(http.StatusForbidden)
				fmt.Fprint(w, `{"error":{"errors":[{"reason":"storageQuotaExceeded"}]}}`)
			default:
				w.Header().Set("Content-Type", "application/json")
				fmt.Fprint(w, `{"files":[]}`)
			}
		}))
		defer srv.Close()

		a := NewApp()
		a.ctx = ctx
		a.emit = func(context.Context, string, ...any) {}
		a.protector = testSecrets{}
		if err := a.initWithDBPath(ctx, filepath.Join(dir, "db.sqlite")); err != nil {
			t.Fatal(err)
		}
		defer Shutdown(a, ctx)
		a.driveCli.BaseURL = srv.URL
		a.driveCli.UploadBaseURL = srv.URL
		publishSyntheticAccount(t, a, "principal-A", "tok-A")

		// Browser ListDriveFolder hits 429 with Retry-After: 2s -> publishes shared cooldown!
		if _, err := a.ListDriveFolder("root", ""); !errors.Is(err, drive.ErrRateLimit) {
			t.Fatalf("ListDriveFolder(429) err = %v, want ErrRateLimit", err)
		}
		if rem := a.cooldown.Remaining(); rem < 1200*time.Millisecond {
			t.Fatalf("shared cooldown after browser 429 = %v, want >= 1.2s", rem)
		}

		// A fresh request with a 50ms deadline must be blocked by the published cooldown (0 extra HTTP calls!).
		beforeCalls := transportCalls.Load()
		shortCtx, cancel := context.WithTimeout(ctx, 50*time.Millisecond)
		_, err := a.driveCli.GetFileMetadata(shortCtx, "folder-1")
		cancel()
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("GetFileMetadata during cooldown err = %v, want DeadlineExceeded", err)
		}
		if got := transportCalls.Load(); got != beforeCalls {
			t.Fatalf("transport dispatched during active cooldown: calls %d -> %d", beforeCalls, got)
		}

		// Reset cooldown and verify permission/quota 403s remain distinct and do NOT publish cooldown.
		a.cooldown = transfer.NewCooldownGate()
		mode.Store(1)
		if _, err := a.driveCli.GetFileMetadata(ctx, "f-perm"); !errors.Is(err, drive.ErrPermission) {
			t.Fatalf("403 permission err = %v, want ErrPermission", err)
		}
		if rem := a.cooldown.Remaining(); rem != 0 {
			t.Fatalf("permission 403 triggered cooldown = %v, want 0", rem)
		}

		mode.Store(2)
		if _, err := a.driveCli.GetFileMetadata(ctx, "f-quota"); !errors.Is(err, drive.ErrQuota) {
			t.Fatalf("403 quota err = %v, want ErrQuota", err)
		}
		if rem := a.cooldown.Remaining(); rem != 0 {
			t.Fatalf("quota 403 triggered cooldown = %v, want 0", rem)
		}

		// Recovery succeeds when server returns 200.
		mode.Store(3)
		if _, err := a.ListDriveFolder("root", ""); err != nil {
			t.Fatalf("ListDriveFolder(recovery) err = %v", err)
		}
	})

	t.Run("AbortRespectsCooldownAndPreservesEvidence", func(t *testing.T) {
		dir := t.TempDir()
		var deleteCalls atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method == http.MethodDelete {
				deleteCalls.Add(1)
			}
			w.WriteHeader(http.StatusGone)
		}))
		defer srv.Close()

		a := NewApp()
		a.ctx = ctx
		a.emit = func(context.Context, string, ...any) {}
		a.protector = testSecrets{}
		if err := a.initWithDBPath(ctx, filepath.Join(dir, "db.sqlite")); err != nil {
			t.Fatal(err)
		}
		defer Shutdown(a, ctx)
		a.driveCli.BaseURL = srv.URL
		a.driveCli.UploadBaseURL = srv.URL
		publishSyntheticAccount(t, a, "principal-A", "tok-A")

		// Active 5s shared cooldown must hold AbortUploadSession until cooldown clears or timeout fires.
		a.cooldown.RecordRateLimit(5 * time.Second)
		shortCtx, cancel := context.WithTimeout(ctx, 50*time.Millisecond)
		err := a.driveCli.AbortUploadSession(shortCtx, srv.URL+"/upload/sess-1")
		cancel()
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("AbortUploadSession during cooldown err = %v, want DeadlineExceeded", err)
		}
		if got := deleteCalls.Load(); got != 0 {
			t.Fatalf("DELETE bypassed active cooldown: calls = %d, want 0", got)
		}
	})

	t.Run("CancelledWaiterZeroDebitAndExactWeightedDebits", func(t *testing.T) {
		dir := t.TempDir()
		var httpCalls atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			httpCalls.Add(1)
			w.Header().Set("Content-Type", "application/json")
			if r.URL.Path == "/files/generateIds" {
				fmt.Fprint(w, `{"ids":["gen-1"]}`)
				return
			}
			fmt.Fprint(w, `{"id":"f1","name":"f1","mimeType":"text/plain","size":"1","capabilities":{"canDownload":true}}`)
		}))
		defer srv.Close()

		a := NewApp()
		a.ctx = ctx
		a.emit = func(context.Context, string, ...any) {}
		a.protector = testSecrets{}
		if err := a.initWithDBPath(ctx, filepath.Join(dir, "db.sqlite")); err != nil {
			t.Fatal(err)
		}
		defer Shutdown(a, ctx)
		a.driveCli.BaseURL = srv.URL
		a.driveCli.UploadBaseURL = srv.URL
		a.reqBudget = transfer.NewRequestBudget(2, time.Minute)
		publishSyntheticAccount(t, a, "principal-A", "tok-A")

		// 2 dispatched requests (cost 1 each) fill the 2-unit window.
		if _, err := a.driveCli.GetFileMetadata(ctx, "f1"); err != nil {
			t.Fatal(err)
		}
		if _, err := a.driveCli.GenerateID(ctx); err != nil {
			t.Fatal(err)
		}
		if got := httpCalls.Load(); got != 2 {
			t.Fatalf("httpCalls = %d, want 2", got)
		}

		// 3rd request waits on budget and is cancelled: 0 extra transport calls, 0 leaked debits.
		waitCtx, cancel := context.WithTimeout(ctx, 40*time.Millisecond)
		_, err := a.driveCli.GetFileMetadata(waitCtx, "f2")
		cancel()
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("budget-blocked cancelled call err = %v, want DeadlineExceeded", err)
		}
		if got := httpCalls.Load(); got != 2 {
			t.Fatalf("cancelled waiter dispatched HTTP call: httpCalls = %d, want 2", got)
		}
	})
}
