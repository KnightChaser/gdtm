package app

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/KnightChaser/gdtm/internal/auth"
	"github.com/KnightChaser/gdtm/internal/checkpoint"
	"github.com/KnightChaser/gdtm/internal/transfer"
)

func TestClearLocalDataAdmission(t *testing.T) {
	ctx := context.Background()

	t.Run("BarrierBeforeEnqueueCommit_ResetRefusedAndJobPreserved", func(t *testing.T) {
		dir := t.TempDir()
		dbPath := filepath.Join(dir, "gdtm.db")
		src := filepath.Join(dir, "f.bin")
		if err := os.WriteFile(src, []byte("hello"), 0o600); err != nil {
			t.Fatal(err)
		}

		a := reopenRC01App(t, dbPath)
		defer Shutdown(a, ctx)
		// Hold admitted worker until cleanup so the job stays runnable for ClearLocalData's check.
		a.manager.Shutdown()
		releaseWorker := make(chan struct{})
		defer close(releaseWorker)
		a.manager = transfer.NewPersistentManager(a.store, a.authSvc.ValidateAccount, func(rctx context.Context, _ *transfer.Job, _ func(int64)) error {
			select {
			case <-releaseWorker:
			case <-rctx.Done():
			}
			return context.Canceled
		}, nil)
		publishSyntheticAccount(t, a, "principal-A", "tok-A")

		enqueueEntered := make(chan struct{})
		enqueueRelease := make(chan struct{})
		a.mu.Lock()
		a.onPreflightStep = func(step string) {
			if step == "before_admit" {
				close(enqueueEntered)
				<-enqueueRelease
			}
		}
		a.mu.Unlock()

		clearFroze := make(chan struct{})
		a.mu.Lock()
		a.onClearStep = func(step string) {
			if step == "after_freeze" {
				close(clearFroze)
			}
		}
		a.mu.Unlock()

		enqErrCh := make(chan error, 1)
		go func() {
			_, err := a.EnqueueUpload(src, "root")
			enqErrCh <- err
		}()
		<-enqueueEntered

		clearErrCh := make(chan error, 1)
		go func() {
			clearErrCh <- a.ClearLocalData()
		}()
		<-clearFroze

		// Release EnqueueUpload so it commits while ClearLocalData waits on a.transfers.Wait().
		close(enqueueRelease)
		if err := <-enqErrCh; err != nil {
			t.Fatalf("EnqueueUpload() = %v, want nil", err)
		}
		if err := <-clearErrCh; err == nil {
			t.Fatal("ClearLocalData() = nil after concurrent enqueue committed, want refusal error")
		}

		// Job and manager must remain preserved and usable.
		jobs, err := a.ListJobs()
		if err != nil || len(jobs) != 1 {
			t.Fatalf("ListJobs() after refused reset = (%d, %v), want 1 preserved job", len(jobs), err)
		}
	})

	t.Run("ResetFreezesAdmission_CompetingCommandsAndDoubleResetRejected", func(t *testing.T) {
		dir := t.TempDir()
		dbPath := filepath.Join(dir, "gdtm.db")
		src := filepath.Join(dir, "f.bin")
		if err := os.WriteFile(src, []byte("hello"), 0o600); err != nil {
			t.Fatal(err)
		}

		a := reopenRC01App(t, dbPath)
		defer Shutdown(a, ctx)
		publishSyntheticAccount(t, a, "principal-A", "tok-A")

		// Seed a paused job (allowed to be purged by ClearLocalData) to also test concurrent ResumeJob.
		now := time.Now().UTC()
		_ = a.store.CreateJob(ctx, &transfer.Job{
			ID: "paused-1", Direction: transfer.DirectionUpload, AccountID: "principal-A",
			LocalPath: src, OriginalName: "f.bin", TotalBytes: 5, ChunkSize: 5,
			State: transfer.StatePaused, CreatedAt: now, UpdatedAt: now,
		})

		clearEntered := make(chan struct{})
		clearRelease := make(chan struct{})
		a.mu.Lock()
		a.onClearStep = func(step string) {
			if step == "after_quiesce" {
				close(clearEntered)
				<-clearRelease
			}
		}
		a.mu.Unlock()

		clearDone := make(chan error, 1)
		go func() {
			clearDone <- a.ClearLocalData()
		}()
		<-clearEntered

		// Competing reset, enqueue, resume, and browser call must all be rejected immediately!
		if err := a.ClearLocalData(); err == nil || !strings.Contains(err.Error(), "already in progress") {
			t.Fatalf("competing ClearLocalData() = %v, want already in progress", err)
		}
		if _, err := a.EnqueueUpload(src, "root"); !errors.Is(err, transfer.ErrInvalidTransition) {
			t.Fatalf("competing EnqueueUpload() = %v, want ErrInvalidTransition", err)
		}
		if err := a.ResumeJob("paused-1"); !errors.Is(err, transfer.ErrInvalidTransition) {
			t.Fatalf("competing ResumeJob() = %v, want ErrInvalidTransition", err)
		}
		if _, err := a.ListDriveFolder("root", ""); !errors.Is(err, transfer.ErrInvalidTransition) {
			t.Fatalf("competing ListDriveFolder() = %v, want ErrInvalidTransition", err)
		}

		close(clearRelease)
		if err := <-clearDone; err != nil {
			t.Fatalf("ClearLocalData() = %v", err)
		}

		// After reset, app must be ready with 0 jobs and disconnected auth.
		jobs, err := a.ListJobs()
		if err != nil || len(jobs) != 0 {
			t.Fatalf("ListJobs() after reset = (%d, %v), want 0", len(jobs), err)
		}
		if st := a.GetAuthStatus(); st.Connected {
			t.Fatalf("GetAuthStatus() after reset = %+v, want disconnected", st)
		}
	})

	t.Run("StaleOAuthCallbackRejectedAcrossResetEvenWithSameNumericGen", func(t *testing.T) {
		dir := t.TempDir()
		dbPath := filepath.Join(dir, "gdtm.db")
		srv := newFakeOAuthServer(t, map[string]string{"code-A": "tok-A"})
		defer srv.Close()

		a := setupOAuthApp(t, dbPath, srv.URL)
		defer Shutdown(a, ctx)

		fetcher := staticUserFetcher{
			accounts: map[string]*auth.Account{
				"tok-A": {ID: "principal-A", DisplayEmail: "a@example.test"},
			},
		}
		entered := make(chan struct{})
		release := make(chan struct{})
		signErrCh := make(chan error, 1)
		go func() {
			_, err := a.signInWith(ctx, fakeBrowserWithCode("code-A"), fetcher, func() {
				close(entered)
				<-release
			})
			signErrCh <- err
		}()
		<-entered

		// Reset local data, then re-import OAuth config so the new auth.Service has the exact same
		// numeric accountGen (2) as before the reset!
		if err := a.ClearLocalData(); err != nil {
			t.Fatalf("ClearLocalData() = %v", err)
		}
		rawCfg := fmt.Sprintf(`{"installed":{"client_id":"cid-1","client_secret":"csec-1","auth_uri":"http://127.0.0.1/auth","token_uri":"%s","redirect_uris":["http://127.0.0.1"]}}`, srv.URL)
		if err := a.ImportOAuthClientJSON(rawCfg); err != nil {
			t.Fatalf("ImportOAuthClientJSON(post-reset) = %v", err)
		}

		close(release)
		if err := <-signErrCh; !errors.Is(err, auth.ErrStaleSignIn) {
			t.Fatalf("stale OAuth callback across ClearLocalData = %v, want ErrStaleSignIn", err)
		}
		if st := a.GetAuthStatus(); st.Connected {
			t.Fatalf("stale OAuth callback connected after reset: %+v", st)
		}
	})

	t.Run("ConcurrentShutdownWaitsForResetCleanly", func(t *testing.T) {
		dir := t.TempDir()
		dbPath := filepath.Join(dir, "gdtm.db")
		a := reopenRC01App(t, dbPath)

		clearEntered := make(chan struct{})
		clearRelease := make(chan struct{})
		a.mu.Lock()
		a.onClearStep = func(step string) {
			if step == "after_quiesce" {
				close(clearEntered)
				<-clearRelease
			}
		}
		a.mu.Unlock()

		var wg sync.WaitGroup
		wg.Add(2)
		go func() {
			defer wg.Done()
			_ = a.ClearLocalData()
		}()
		<-clearEntered
		go func() {
			defer wg.Done()
			Shutdown(a, ctx)
		}()
		time.Sleep(15 * time.Millisecond)
		close(clearRelease)

		done := make(chan struct{})
		go func() {
			wg.Wait()
			close(done)
		}()
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			t.Fatal("ClearLocalData + Shutdown deadlocked")
		}
	})

	t.Run("InjectedCloseAndReinitFailureSurfacesUnavailableState", func(t *testing.T) {
		dir := t.TempDir()
		dbPath := filepath.Join(dir, "gdtm.db")
		a := reopenRC01App(t, dbPath)
		defer Shutdown(a, ctx)

		// 1. Injected close failure: close the real store so TempDir can clean up, then return an error.
		a.mu.Lock()
		a.closeStoreFn = func(s *checkpoint.SQLiteStore) error {
			_ = s.Close()
			return errors.New("injected close failure")
		}
		a.mu.Unlock()
		if err := a.ClearLocalData(); err == nil {
			t.Fatal("ClearLocalData(close failure) = nil, want error")
		}
		if hc := a.HealthCheck(); !strings.HasPrefix(hc, "error:") {
			t.Fatalf("HealthCheck() after close failure = %q, want error prefix", hc)
		}
		if _, err := a.ListJobs(); !errors.Is(err, transfer.ErrInvalidTransition) {
			t.Fatalf("ListJobs() while unavailable = %v, want ErrInvalidTransition", err)
		}

		// 2. Recover via ClearLocalData with injected reinit failure first, then real recovery.
		a.mu.Lock()
		a.closeStoreFn = nil
		a.reinitDBFn = func(context.Context, string) error {
			return errors.New("injected reinit failure")
		}
		a.mu.Unlock()
		if err := a.ClearLocalData(); err == nil {
			t.Fatal("ClearLocalData(reinit failure) = nil, want error")
		}
		if hc := a.HealthCheck(); !strings.HasPrefix(hc, "error:") {
			t.Fatalf("HealthCheck() after reinit failure = %q, want error prefix", hc)
		}

		// Clear fault and verify recovery succeeds cleanly.
		a.mu.Lock()
		a.reinitDBFn = nil
		a.mu.Unlock()
		if err := a.ClearLocalData(); err != nil {
			t.Fatalf("ClearLocalData(recovery) = %v, want nil", err)
		}
		if hc := a.HealthCheck(); hc != "ready" {
			t.Fatalf("HealthCheck() after recovery = %q, want ready", hc)
		}
		if jobs, err := a.ListJobs(); err != nil || len(jobs) != 0 {
			t.Fatalf("ListJobs() after recovery = (%d, %v), want 0", len(jobs), err)
		}
	})
}
