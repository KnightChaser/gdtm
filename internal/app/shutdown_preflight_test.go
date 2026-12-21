package app

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/KnightChaser/gdtm/internal/auth"
	"github.com/KnightChaser/gdtm/internal/transfer"
)

func TestShutdownDuringPreflightCooldown(t *testing.T) {
	ctx := context.Background()

	t.Run("Cooldown600s_ShutdownReturnsPromptlyWithoutAdvancingClock", func(t *testing.T) {
		dir := t.TempDir()
		destDir := filepath.Join(dir, "dest")
		if err := os.MkdirAll(destDir, 0o700); err != nil {
			t.Fatal(err)
		}

		var httpHits atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			httpHits.Add(1)
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprint(w, `{"id":"file-1","name":"sample.bin","size":"4","mimeType":"application/octet-stream"}`)
		}))
		defer srv.Close()

		a := reopenRC01App(t, filepath.Join(dir, "gdtm.db"))
		a.driveCli.BaseURL = srv.URL
		publishSyntheticAccount(t, a, "principal-A", "tok-A")

		// Freeze fake clock at t0 (never advance it) and arm a 600-second cooldown.
		t0 := time.Date(2026, 12, 22, 0, 0, 0, 0, time.UTC)
		sleepEntered := make(chan struct{})
		var enteredOnce atomic.Bool
		fakeSleep := func(sctx context.Context, _ time.Duration) error {
			if enteredOnce.CompareAndSwap(false, true) {
				close(sleepEntered)
			}
			<-sctx.Done()
			return sctx.Err()
		}
		a.cooldown.SetClock(func() time.Time { return t0 }, fakeSleep)
		a.reqBudget.SetClock(func() time.Time { return t0 }, fakeSleep)
		a.cooldown.RecordRateLimit(600 * time.Second)

		dlErrCh := make(chan error, 1)
		go func() {
			_, err := a.EnqueueDownloadWithPolicy("file-1", destDir, "", "")
			dlErrCh <- err
		}()
		select {
		case <-sleepEntered:
		case <-time.After(3 * time.Second):
			t.Fatal("download preflight did not enter 600s cooldown sleep")
		}

		shutdownDone := make(chan struct{})
		start := time.Now()
		go func() {
			Shutdown(a, ctx)
			close(shutdownDone)
		}()
		select {
		case <-shutdownDone:
		case <-time.After(3 * time.Second):
			t.Fatalf("Shutdown hung for %v during 600s preflight cooldown", time.Since(start))
		}

		err := <-dlErrCh
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("EnqueueDownloadWithPolicy err = %v, want context.Canceled", err)
		}
		if got := httpHits.Load(); got != 0 {
			t.Fatalf("HTTP requests dispatched during cooldown = %d, want 0", got)
		}
		if w := a.reqBudget.WaiterCount(); w != 0 {
			t.Fatalf("reqBudget.WaiterCount() = %d, want 0", w)
		}
		if u := a.reqBudget.Used(); u != 0 {
			t.Fatalf("reqBudget.Used() = %d, want 0 (no unsent debit)", u)
		}
		entries, err := os.ReadDir(destDir)
		if err != nil {
			t.Fatal(err)
		}
		if len(entries) != 0 {
			t.Fatalf("abandoned provisional files in destDir: %v", entries)
		}
	})

	t.Run("SaturatedBudget_ShutdownRemovesWaiterWithoutDebit", func(t *testing.T) {
		dir := t.TempDir()
		destDir := filepath.Join(dir, "dest")
		if err := os.MkdirAll(destDir, 0o700); err != nil {
			t.Fatal(err)
		}

		var httpHits atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			httpHits.Add(1)
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprint(w, `{"id":"file-1","name":"sample.bin","size":"4","mimeType":"application/octet-stream"}`)
		}))
		defer srv.Close()

		a := reopenRC01App(t, filepath.Join(dir, "gdtm.db"))
		a.driveCli.BaseURL = srv.URL
		publishSyntheticAccount(t, a, "principal-A", "tok-A")

		t0 := time.Date(2026, 12, 22, 0, 0, 0, 0, time.UTC)
		waitEntered := make(chan struct{})
		var enteredOnce atomic.Bool
		fakeSleep := func(sctx context.Context, _ time.Duration) error {
			if enteredOnce.CompareAndSwap(false, true) {
				close(waitEntered)
			}
			<-sctx.Done()
			return sctx.Err()
		}
		budget := transfer.NewRequestBudget(10, time.Minute)
		budget.SetClock(func() time.Time { return t0 }, fakeSleep)
		if err := budget.Acquire(ctx, 10); err != nil {
			t.Fatalf("seed budget saturate: %v", err)
		}
		a.reqBudget = budget

		dlErrCh := make(chan error, 1)
		go func() {
			_, err := a.EnqueueDownloadWithPolicy("file-1", destDir, "", "")
			dlErrCh <- err
		}()
		select {
		case <-waitEntered:
		case <-time.After(3 * time.Second):
			t.Fatal("download preflight did not queue on saturated budget")
		}
		if w := a.reqBudget.WaiterCount(); w != 1 {
			t.Fatalf("reqBudget.WaiterCount() while blocked = %d, want 1", w)
		}

		shutdownDone := make(chan struct{})
		go func() {
			Shutdown(a, ctx)
			close(shutdownDone)
		}()
		select {
		case <-shutdownDone:
		case <-time.After(3 * time.Second):
			t.Fatal("Shutdown hung while preflight waited on saturated budget")
		}

		if err := <-dlErrCh; !errors.Is(err, context.Canceled) {
			t.Fatalf("EnqueueDownloadWithPolicy err = %v, want context.Canceled", err)
		}
		if got := httpHits.Load(); got != 0 {
			t.Fatalf("HTTP requests dispatched while budget saturated = %d, want 0", got)
		}
		if w := a.reqBudget.WaiterCount(); w != 0 {
			t.Fatalf("reqBudget.WaiterCount() after shutdown = %d, want 0", w)
		}
		if u := a.reqBudget.Used(); u != 10 {
			t.Fatalf("reqBudget.Used() after shutdown = %d, want 10 (no unsent debit)", u)
		}
	})

	t.Run("InFlightHTTP_ShutdownCancelsTransportAndStopsBatchPromptly", func(t *testing.T) {
		dir := t.TempDir()
		src1 := filepath.Join(dir, "a.bin")
		src2 := filepath.Join(dir, "b.bin")
		if err := os.WriteFile(src1, []byte("aaaa"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(src2, []byte("bbbb"), 0o600); err != nil {
			t.Fatal(err)
		}

		httpEntered := make(chan struct{})
		httpCanceled := make(chan struct{})
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			close(httpEntered)
			<-r.Context().Done()
			close(httpCanceled)
		}))
		defer srv.Close()

		a := reopenRC01App(t, filepath.Join(dir, "gdtm.db"))
		a.driveCli.BaseURL = srv.URL
		publishSyntheticAccount(t, a, "principal-A", "tok-A")

		batchErrCh := make(chan error, 1)
		go func() {
			_, err := a.EnqueueUploadBatch([]string{src1, src2}, "folder-1")
			batchErrCh <- err
		}()
		select {
		case <-httpEntered:
		case <-time.After(3 * time.Second):
			t.Fatal("in-flight folder validation HTTP request never reached server")
		}

		shutdownDone := make(chan struct{})
		go func() {
			Shutdown(a, ctx)
			close(shutdownDone)
		}()
		select {
		case <-httpCanceled:
		case <-time.After(3 * time.Second):
			t.Fatal("in-flight HTTP request context was not cancelled on Shutdown")
		}
		select {
		case <-shutdownDone:
		case <-time.After(3 * time.Second):
			t.Fatal("Shutdown hung waiting for cancelled HTTP preflight")
		}
		if err := <-batchErrCh; !errors.Is(err, context.Canceled) {
			t.Fatalf("EnqueueUploadBatch err = %v, want context.Canceled", err)
		}
		if owner := a.paths.OwnerOf(src1); owner != "" {
			t.Fatalf("abandoned upload reservation on src1: %q", owner)
		}
	})

	t.Run("RefusedReset_CancelsBlockedPreflightAndRestoresLiveContext", func(t *testing.T) {
		dir := t.TempDir()
		src := filepath.Join(dir, "active.bin")
		if err := os.WriteFile(src, []byte("active"), 0o600); err != nil {
			t.Fatal(err)
		}

		var httpHits atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			httpHits.Add(1)
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprint(w, `{"files":[]}`)
		}))
		defer srv.Close()

		a := reopenRC01App(t, filepath.Join(dir, "gdtm.db"))
		defer Shutdown(a, ctx)
		a.driveCli.BaseURL = srv.URL

		// Hold an active upload job so ClearLocalData MUST be refused.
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

		if _, err := a.EnqueueUpload(src, "root"); err != nil {
			t.Fatalf("EnqueueUpload(active) = %v", err)
		}

		// Arm a 600s cooldown and block ListDriveFolder before dispatch.
		var nowUnix atomic.Int64
		t0 := time.Date(2026, 12, 22, 0, 0, 0, 0, time.UTC)
		nowUnix.Store(t0.Unix())
		sleepEntered := make(chan struct{})
		var enteredOnce atomic.Bool
		a.cooldown.SetClock(
			func() time.Time { return time.Unix(nowUnix.Load(), 0).UTC() },
			func(sctx context.Context, _ time.Duration) error {
				if enteredOnce.CompareAndSwap(false, true) {
					close(sleepEntered)
				}
				<-sctx.Done()
				return sctx.Err()
			},
		)
		a.cooldown.RecordRateLimit(600 * time.Second)

		listErrCh := make(chan error, 1)
		go func() {
			_, err := a.ListDriveFolder("root", "")
			listErrCh <- err
		}()
		select {
		case <-sleepEntered:
		case <-time.After(3 * time.Second):
			t.Fatal("ListDriveFolder did not enter cooldown sleep")
		}

		// ClearLocalData must cancel the blocked browser call immediately, then refuse reset because of active job.
		clearErr := a.ClearLocalData()
		if clearErr == nil || !strings.Contains(clearErr.Error(), "active transfers") {
			t.Fatalf("ClearLocalData() = %v, want active transfers refusal", clearErr)
		}
		if err := <-listErrCh; !errors.Is(err, context.Canceled) {
			t.Fatalf("blocked ListDriveFolder err = %v, want context.Canceled", err)
		}
		if got := httpHits.Load(); got != 0 {
			t.Fatalf("HTTP hits during cooldown = %d, want 0", got)
		}

		// Advance fake clock past cooldown: future commands MUST have a fresh live opCtx and succeed!
		nowUnix.Store(t0.Add(601 * time.Second).Unix())
		if _, err := a.ListDriveFolder("root", ""); err != nil {
			t.Fatalf("ListDriveFolder after refused reset = %v, want nil (live context restored)", err)
		}
		if got := httpHits.Load(); got != 1 {
			t.Fatalf("HTTP hits after refused reset = %d, want 1", got)
		}
	})

	t.Run("PostCutoffPublication_ShutdownCompletesFinalCommitWhileCancellingPreflight", func(t *testing.T) {
		dir := t.TempDir()
		dbPath := filepath.Join(dir, "gdtm.db")
		destDir := filepath.Join(dir, "dest")
		if err := os.MkdirAll(destDir, 0o700); err != nil {
			t.Fatal(err)
		}

		payload := []byte("verified-post-cutoff-payload-rc04")
		srv := newRC01DriveServer(payload)
		defer srv.Close()

		a := reopenRC01App(t, dbPath)
		a.driveCli.BaseURL = srv.URL
		publishSyntheticAccount(t, a, "principal-A", "tok-A")

		beforeMove := make(chan struct{})
		releaseMove := make(chan struct{})
		var releasedOnce atomic.Bool
		release := func() {
			if releasedOnce.CompareAndSwap(false, true) {
				close(releaseMove)
			}
		}
		defer release()
		a.mu.Lock()
		a.onDownloadFinalizeStep = func(_ transfer.JobID, step string) {
			if step == "after_intent" {
				close(beforeMove)
				<-releaseMove
			}
		}
		a.mu.Unlock()

		jv, err := a.EnqueueDownloadWithPolicy("dl-1", destDir, "", "")
		if err != nil {
			t.Fatalf("EnqueueDownloadWithPolicy() = %v", err)
		}
		select {
		case <-beforeMove:
		case <-time.After(5 * time.Second):
			Shutdown(a, ctx)
			t.Fatal("download never reached post-cutoff after_intent")
		}

		// Also block a browser call in a 600s cooldown concurrently with post-cutoff publication.
		t0 := time.Date(2026, 12, 22, 0, 0, 0, 0, time.UTC)
		sleepEntered := make(chan struct{})
		var enteredOnce atomic.Bool
		a.cooldown.SetClock(
			func() time.Time { return t0 },
			func(sctx context.Context, _ time.Duration) error {
				if enteredOnce.CompareAndSwap(false, true) {
					close(sleepEntered)
				}
				<-sctx.Done()
				return sctx.Err()
			},
		)
		a.cooldown.RecordRateLimit(600 * time.Second)
		listErrCh := make(chan error, 1)
		go func() {
			_, lerr := a.ListDriveFolder("root", "")
			listErrCh <- lerr
		}()
		select {
		case <-sleepEntered:
		case <-time.After(3 * time.Second):
			t.Fatal("ListDriveFolder did not enter cooldown sleep")
		}

		shutdownDone := make(chan struct{})
		go func() {
			Shutdown(a, ctx)
			close(shutdownDone)
		}()

		// Blocked preflight must cancel immediately even while post-cutoff publication is still held!
		select {
		case lerr := <-listErrCh:
			if !errors.Is(lerr, context.Canceled) {
				t.Fatalf("ListDriveFolder during shutdown = %v, want context.Canceled", lerr)
			}
		case <-time.After(2 * time.Second):
			t.Fatal("ListDriveFolder was not cancelled promptly during post-cutoff shutdown")
		}

		// Release post-cutoff publication and verify Shutdown waits for the final commit to complete.
		release()
		select {
		case <-shutdownDone:
		case <-time.After(5 * time.Second):
			t.Fatal("Shutdown did not finish after releasing post-cutoff publication")
		}

		// Reopen DB and verify no interrupted final commit.
		a2 := reopenRC01App(t, dbPath)
		defer Shutdown(a2, ctx)
		job, err := a2.store.GetJob(ctx, transfer.JobID(jv.ID))
		if err != nil {
			t.Fatalf("GetJob after reopen = %v", err)
		}
		if job.State != transfer.StateCompleted {
			t.Fatalf("post-cutoff job state after shutdown = %s, want Completed", job.State)
		}
		gotBytes, err := os.ReadFile(filepath.Join(destDir, "report.txt"))
		if err != nil {
			t.Fatalf("ReadFile(report.txt) = %v", err)
		}
		if string(gotBytes) != string(payload) {
			t.Fatalf("report.txt content mismatch: got %q, want %q", gotBytes, payload)
		}
	})

	t.Run("DetachedTokenRefresh_ShutdownCancelsAndJoinsBeforeClosingStore", func(t *testing.T) {
		dir := t.TempDir()
		refreshEntered := make(chan struct{})
		refreshCanceled := make(chan struct{})

		tokenSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, _ = io.Copy(io.Discard, r.Body)
			close(refreshEntered)
			<-r.Context().Done()
			close(refreshCanceled)
		}))
		defer tokenSrv.Close()

		a := reopenRC01App(t, filepath.Join(dir, "gdtm.db"))
		rawCfg := fmt.Sprintf(`{"installed":{"client_id":"cid-1","client_secret":"csec-1","auth_uri":"http://127.0.0.1/auth","token_uri":"%s","redirect_uris":["http://127.0.0.1"]}}`, tokenSrv.URL)
		if err := a.ImportOAuthClientJSON(rawCfg); err != nil {
			t.Fatalf("ImportOAuthClientJSON() = %v", err)
		}
		if _, err := a.authSvc.PublishCredentials(ctx, &auth.Token{
			AccessToken:  "expired-tok",
			RefreshToken: "ref-tok-1",
			TokenType:    "Bearer",
			Expiry:       time.Now().Add(-10 * time.Minute),
		}, &auth.Account{ID: "principal-A", DisplayEmail: "a@example.test"}); err != nil {
			t.Fatalf("PublishCredentials() = %v", err)
		}

		listErrCh := make(chan error, 1)
		go func() {
			_, err := a.ListDriveFolder("root", "")
			listErrCh <- err
		}()
		select {
		case <-refreshEntered:
		case <-time.After(3 * time.Second):
			t.Fatal("detached token refresh never reached token endpoint")
		}

		shutdownDone := make(chan struct{})
		go func() {
			Shutdown(a, ctx)
			close(shutdownDone)
		}()
		select {
		case <-refreshCanceled:
		case <-time.After(3 * time.Second):
			t.Fatal("detached token refresh was not cancelled on Shutdown")
		}
		select {
		case <-shutdownDone:
		case <-time.After(3 * time.Second):
			t.Fatal("Shutdown hung waiting for detached token refresh")
		}
		if err := <-listErrCh; err == nil {
			t.Fatal("ListDriveFolder succeeded after shutdown cancelled refresh")
		}
	})
}
