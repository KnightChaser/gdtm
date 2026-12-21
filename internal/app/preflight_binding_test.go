package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/KnightChaser/gdtm/internal/auth"
	"github.com/KnightChaser/gdtm/internal/transfer"
)

func publishSyntheticAccount(t *testing.T, a *App, principal, token string) {
	t.Helper()
	ctx := context.Background()
	if _, err := a.authSvc.PublishCredentials(ctx, &auth.Token{
		AccessToken:  token,
		RefreshToken: "ref-" + token,
		TokenType:    "Bearer",
		Expiry:       time.Now().Add(time.Hour),
	}, &auth.Account{
		ID:           principal,
		DisplayEmail: principal + "@example.test",
	}); err != nil {
		t.Fatalf("PublishCredentials(%s) = %v", principal, err)
	}
}

func TestPreflightBoundToAdmission(t *testing.T) {
	ctx := context.Background()

	t.Run("GateBetweenCaptureAndTokenLookup_SwitchAB", func(t *testing.T) {
		dir := t.TempDir()
		dlDir := filepath.Join(dir, "dl")
		if err := os.MkdirAll(dlDir, 0o755); err != nil {
			t.Fatal(err)
		}
		src := filepath.Join(dir, "u.bin")
		if err := os.WriteFile(src, []byte("hello"), 0o600); err != nil {
			t.Fatal(err)
		}

		var (
			mu    sync.Mutex
			auths []string
		)
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			mu.Lock()
			auths = append(auths, r.Header.Get("Authorization"))
			mu.Unlock()
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprint(w, `{"id":"folder-A","name":"A","mimeType":"application/vnd.google-apps.folder","trashed":false}`)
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

		entered := make(chan struct{})
		release := make(chan struct{})
		a.mu.Lock()
		a.onPreflightStep = func(step string) {
			if step == "after_capture" {
				close(entered)
				<-release
			}
		}
		a.mu.Unlock()

		errCh := make(chan error, 1)
		go func() {
			_, err := a.EnqueueUpload(src, "folder-A")
			errCh <- err
		}()
		<-entered
		publishSyntheticAccount(t, a, "principal-B", "tok-B")
		close(release)

		if err := <-errCh; !errors.Is(err, auth.ErrAccountMismatch) {
			t.Fatalf("EnqueueUpload after A->B switch before token lookup = %v, want ErrAccountMismatch", err)
		}
		mu.Lock()
		gotAuths := append([]string(nil), auths...)
		mu.Unlock()
		if len(gotAuths) != 0 {
			t.Fatalf("transport received requests under unintended principal: %v", gotAuths)
		}
		jobs, _ := a.store.ListJobs(ctx)
		if len(jobs) != 0 {
			t.Fatalf("committed jobs = %d, want 0", len(jobs))
		}
		if a.paths.IsTargetReserved(src) {
			t.Fatal("leaked source reservation")
		}
	})

	for _, mode := range []string{"A_to_B", "A_to_B_to_A"} {
		t.Run("GateBetweenMetadataReturnAndAdmission_"+mode, func(t *testing.T) {
			dir := t.TempDir()
			dlDir := filepath.Join(dir, "dl")
			if err := os.MkdirAll(dlDir, 0o755); err != nil {
				t.Fatal(err)
			}
			existing := filepath.Join(dlDir, "doc.bin")
			if err := os.WriteFile(existing, []byte("prior"), 0o600); err != nil {
				t.Fatal(err)
			}

			var (
				mu    sync.Mutex
				auths []string
			)
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				mu.Lock()
				auths = append(auths, r.Header.Get("Authorization"))
				mu.Unlock()
				w.Header().Set("Content-Type", "application/json")
				_ = json.NewEncoder(w).Encode(map[string]any{
					"id":           "rf-A",
					"name":         "doc.bin",
					"mimeType":     "application/octet-stream",
					"size":         "16",
					"version":      "1",
					"capabilities": map[string]any{"canDownload": true},
				})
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

			conflict, err := a.CheckDownloadConflict(dlDir, "doc.bin")
			if err != nil || !conflict.Exists || conflict.ApprovalToken == "" {
				t.Fatalf("CheckDownloadConflict() = %+v, err=%v", conflict, err)
			}

			entered := make(chan struct{})
			release := make(chan struct{})
			a.mu.Lock()
			a.onPreflightStep = func(step string) {
				if step == "before_admit" {
					close(entered)
					<-release
				}
			}
			a.mu.Unlock()

			errCh := make(chan error, 1)
			go func() {
				_, err := a.EnqueueDownloadWithPolicy("rf-A", dlDir, "replace", conflict.ApprovalToken)
				errCh <- err
			}()
			<-entered

			publishSyntheticAccount(t, a, "principal-B", "tok-B")
			if mode == "A_to_B_to_A" {
				publishSyntheticAccount(t, a, "principal-A", "tok-A2")
			}
			close(release)

			if err := <-errCh; !errors.Is(err, auth.ErrAccountMismatch) {
				t.Fatalf("EnqueueDownloadWithPolicy(%s) = %v, want ErrAccountMismatch", mode, err)
			}
			mu.Lock()
			gotAuths := append([]string(nil), auths...)
			mu.Unlock()
			if len(gotAuths) != 1 || gotAuths[0] != "Bearer tok-A" {
				t.Fatalf("transport auth headers = %v, want [Bearer tok-A]", gotAuths)
			}
			jobs, _ := a.store.ListJobs(ctx)
			if len(jobs) != 0 {
				t.Fatalf("obsolete preflight created %d jobs, want 0", len(jobs))
			}
			if a.paths.IsTargetReserved(existing) {
				t.Fatal("leaked download target reservation after stale admission rejection")
			}
			a.mu.Lock()
			replaceLen := len(a.replaceJobs)
			a.mu.Unlock()
			if replaceLen != 0 {
				t.Fatalf("leaked replaceJobs = %d, want 0", replaceLen)
			}
		})
	}

	t.Run("GateBetweenBatchItems_PartialBatchPreservesAdmitted", func(t *testing.T) {
		dir := t.TempDir()
		paths := make([]string, 3)
		for i := range paths {
			p := filepath.Join(dir, fmt.Sprintf("f%d.bin", i+1))
			if err := os.WriteFile(p, []byte("data"), 0o600); err != nil {
				t.Fatal(err)
			}
			paths[i] = p
		}

		a := NewApp()
		a.ctx = ctx
		a.emit = func(context.Context, string, ...any) {}
		a.protector = testSecrets{}
		if err := a.initWithDBPath(ctx, filepath.Join(dir, "db.sqlite")); err != nil {
			t.Fatal(err)
		}
		defer Shutdown(a, ctx)
		// Inert runner that completes item 1 immediately so no job blocks account switch.
		a.manager.Shutdown()
		a.manager = transfer.NewPersistentManager(a.store, a.authSvc.ValidateAccount, func(rctx context.Context, j *transfer.Job, _ func(int64)) error {
			if err := a.manager.Transition(rctx, j.ID, transfer.StateTransferring, "", ""); err != nil {
				return err
			}
			if err := a.manager.Transition(rctx, j.ID, transfer.StateVerifying, "", ""); err != nil {
				return err
			}
			return a.manager.Transition(rctx, j.ID, transfer.StateCompleted, "", "")
		}, nil)
		a.manager.SetOnTerminal(a.handleJobTerminal)
		publishSyntheticAccount(t, a, "principal-A", "tok-A")

		entered := make(chan struct{})
		release := make(chan struct{})
		var once sync.Once
		a.mu.Lock()
		a.onPreflightStep = func(step string) {
			if step == "between_batch_items" {
				once.Do(func() {
					close(entered)
					<-release
				})
			}
		}
		a.mu.Unlock()

		resCh := make(chan BatchEnqueueResult, 1)
		errCh := make(chan error, 1)
		go func() {
			r, err := a.EnqueueUploadBatch(paths, "root")
			resCh <- r
			errCh <- err
		}()
		<-entered

		waitUntil(t, 5*time.Second, "first admitted job to finish", func() bool {
			return !a.manager.HasRunnable()
		})
		publishSyntheticAccount(t, a, "principal-B", "tok-B")
		close(release)

		if err := <-errCh; err != nil {
			t.Fatalf("EnqueueUploadBatch() top-level err = %v", err)
		}
		res := <-resCh
		if len(res.Jobs) != 1 || res.Jobs[0].OriginalName != "f1.bin" {
			t.Fatalf("admitted jobs = %+v, want only f1.bin", res.Jobs)
		}
		if len(res.Errors) != 2 {
			t.Fatalf("batch errors = %+v, want 2 (f2 and f3)", res.Errors)
		}
		jobs, _ := a.store.ListJobs(ctx)
		if len(jobs) != 1 || jobs[0].AccountID != "principal-A" {
			t.Fatalf("committed DB jobs = %+v, want 1 job for principal-A", jobs)
		}
		if a.paths.IsTargetReserved(paths[1]) || a.paths.IsTargetReserved(paths[2]) {
			t.Fatal("provisional reservations for rejected batch items were not released")
		}
	})

	t.Run("DisconnectVsResumeAndAbort", func(t *testing.T) {
		dir := t.TempDir()
		var (
			mu          sync.Mutex
			deleteAuths []string
		)
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method == http.MethodDelete {
				mu.Lock()
				deleteAuths = append(deleteAuths, r.Header.Get("Authorization"))
				mu.Unlock()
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

		encURI, err := a.protector.Protect([]byte(srv.URL + "/upload/sess-A"))
		if err != nil {
			t.Fatal(err)
		}
		now := time.Now().UTC()
		jA := &transfer.Job{
			ID: "job-A", Direction: transfer.DirectionUpload, AccountID: "principal-A",
			OriginalName: "a.bin", TotalBytes: 10, ChunkSize: 10, State: transfer.StatePaused,
			EncryptedSessionURI: encURI, CreatedAt: now, UpdatedAt: now,
		}
		jB := &transfer.Job{
			ID: "job-B", Direction: transfer.DirectionUpload, AccountID: "principal-B",
			OriginalName: "b.bin", TotalBytes: 10, ChunkSize: 10, State: transfer.StatePaused,
			CreatedAt: now.Add(time.Second), UpdatedAt: now.Add(time.Second),
		}
		if err := a.store.CreateJob(ctx, jA); err != nil {
			t.Fatal(err)
		}
		if err := a.store.CreateJob(ctx, jB); err != nil {
			t.Fatal(err)
		}

		// ResumeAllJobs must validate EVERY paused job's stored account, not just the first!
		if err := a.ResumeAllJobs(); err == nil {
			t.Fatal("ResumeAllJobs() with mixed-account paused jobs = nil, want error")
		}

		// Disconnect invalidates resume and prevents abort from firing under no/wrong account.
		if err := a.Disconnect(); err != nil {
			t.Fatal(err)
		}
		if err := a.ResumeJob("job-A"); err == nil {
			t.Fatal("ResumeJob(job-A) after Disconnect = nil, want error")
		}
		if err := a.CancelJob("job-A"); err == nil {
			t.Fatal("CancelJob(job-A) after Disconnect should report skipped remote cleanup")
		}

		// Sign in as principal-B and remove job-A: cleanup intent MUST NOT send DELETE under tok-B.
		publishSyntheticAccount(t, a, "principal-B", "tok-B")
		if err := a.RemoveJobs([]string{"job-A"}); err == nil {
			t.Fatal("RemoveJobs(job-A) under principal-B should report skipped remote cleanup")
		}
		mu.Lock()
		gotDeletes := append([]string(nil), deleteAuths...)
		mu.Unlock()
		if len(gotDeletes) != 0 {
			t.Fatalf("remote abort sent under wrong principal: %v", gotDeletes)
		}
		intents, err := a.store.ListCleanupIntents(ctx)
		if err != nil || len(intents) != 1 || intents[0].AccountID != "principal-A" || len(intents[0].EncryptedSessionURI) == 0 {
			t.Fatalf("cleanup intent not preserved with original account: %+v, err=%v", intents, err)
		}
	})
}
