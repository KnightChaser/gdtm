package app

import (
	"context"
	"crypto/md5"
	"crypto/sha256"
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
	"github.com/KnightChaser/gdtm/internal/platform"
	"github.com/KnightChaser/gdtm/internal/transfer"
)

func setupReplaceTestApp(t *testing.T, dbPath string, payload []byte) (*App, *httptest.Server) {
	t.Helper()
	ctx := context.Background()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("alt") == "media" {
			w.Header().Set("Content-Range", fmt.Sprintf("bytes 0-%d/%d", len(payload)-1, len(payload)))
			w.WriteHeader(http.StatusPartialContent)
			_, _ = w.Write(payload)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"id":             "rf-1",
			"name":           "report.txt",
			"mimeType":       "text/plain",
			"size":           fmt.Sprintf("%d", len(payload)),
			"version":        "1",
			"headRevisionId": "rev-1",
			"sha256Checksum": fmt.Sprintf("%x", sha256.Sum256(payload)),
			"md5Checksum":    fmt.Sprintf("%x", md5.Sum(payload)),
			"capabilities":   map[string]any{"canDownload": true},
		})
	}))

	a := NewApp()
	a.ctx = ctx
	a.emit = func(context.Context, string, ...any) {}
	a.protector = testSecrets{}
	if err := a.initWithDBPath(ctx, dbPath); err != nil {
		srv.Close()
		t.Fatalf("initWithDBPath() = %v", err)
	}
	acctJSON, _ := json.Marshal(&auth.Account{ID: "acct-1", DisplayEmail: "user@example.com"})
	tokJSON, _ := json.Marshal(&auth.Token{AccessToken: "tok", RefreshToken: "ref", Expiry: time.Now().Add(time.Hour)})
	_ = a.store.SaveSecret(ctx, "oauth_account", acctJSON)
	_ = a.store.SaveSecret(ctx, "oauth_token", tokJSON)
	a.driveCli.BaseURL = srv.URL
	a.driveCli.UploadBaseURL = srv.URL
	return a, srv
}

func swapWithEqualSizeAndTime(t *testing.T, dir, target string, content []byte, ts time.Time) {
	t.Helper()
	tmp := filepath.Join(dir, fmt.Sprintf("swap-%d.tmp", time.Now().UnixNano()))
	if err := os.WriteFile(tmp, content, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(tmp, ts, ts); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(tmp, target); err != nil {
		t.Fatal(err)
	}
}

func TestReplaceConsentProtectsDestination(t *testing.T) {
	ctx := context.Background()
	fileA := []byte("AAAAAAAA")
	fileB := []byte("BBBBBBBB")
	payload := []byte("NEW-DATA")
	fixedTime := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)

	t.Run("SwapWhilePromptOpen", func(t *testing.T) {
		dir := t.TempDir()
		dlDir := filepath.Join(dir, "dl")
		if err := os.MkdirAll(dlDir, 0o755); err != nil {
			t.Fatal(err)
		}
		target := filepath.Join(dlDir, "report.txt")
		if err := os.WriteFile(target, fileA, 0o600); err != nil {
			t.Fatal(err)
		}
		_ = os.Chtimes(target, fixedTime, fixedTime)

		a, srv := setupReplaceTestApp(t, filepath.Join(dir, "db.sqlite"), payload)
		defer srv.Close()
		defer Shutdown(a, ctx)

		c, err := a.CheckDownloadConflict(dlDir, "report.txt")
		if err != nil || !c.Exists || c.ApprovalToken == "" {
			t.Fatalf("CheckDownloadConflict() = %+v, err=%v", c, err)
		}

		// Swap A for equal-size, equal-timestamp B while prompt is open.
		swapWithEqualSizeAndTime(t, dir, target, fileB, fixedTime)

		if _, err := a.EnqueueDownloadWithPolicy("rf-1", dlDir, "replace", c.ApprovalToken); !errors.Is(err, platform.ErrIdentityMismatch) {
			t.Fatalf("EnqueueDownloadWithPolicy(swapped) = %v, want ErrIdentityMismatch", err)
		}
		// Single-use token must not be reusable.
		if _, err := a.EnqueueDownloadWithPolicy("rf-1", dlDir, "replace", c.ApprovalToken); !errors.Is(err, platform.ErrIdentityMismatch) {
			t.Fatalf("EnqueueDownloadWithPolicy(reused token) = %v, want ErrIdentityMismatch", err)
		}
		got, err := os.ReadFile(target)
		if err != nil || string(got) != string(fileB) {
			t.Fatalf("target bytes = %q (err=%v), want %q", string(got), err, string(fileB))
		}
		if a.paths.IsTargetReserved(target) {
			t.Fatal("failed replace enqueue leaked target reservation")
		}
	})

	for _, gate := range []string{"before_intent", "after_intent"} {
		t.Run("SwapAt_"+gate, func(t *testing.T) {
			dir := t.TempDir()
			dlDir := filepath.Join(dir, "dl")
			if err := os.MkdirAll(dlDir, 0o755); err != nil {
				t.Fatal(err)
			}
			target := filepath.Join(dlDir, "report.txt")
			if err := os.WriteFile(target, fileA, 0o600); err != nil {
				t.Fatal(err)
			}
			_ = os.Chtimes(target, fixedTime, fixedTime)

			a, srv := setupReplaceTestApp(t, filepath.Join(dir, "db.sqlite"), payload)
			defer srv.Close()
			defer Shutdown(a, ctx)

			entered := make(chan struct{})
			release := make(chan struct{})
			var once sync.Once
			a.mu.Lock()
			a.onDownloadFinalizeStep = func(_ transfer.JobID, step string) {
				if step == gate {
					once.Do(func() { close(entered) })
					<-release
				}
			}
			a.mu.Unlock()

			c, err := a.CheckDownloadConflict(dlDir, "report.txt")
			if err != nil || !c.Exists || c.ApprovalToken == "" {
				t.Fatalf("CheckDownloadConflict() = %+v, err=%v", c, err)
			}
			jv, err := a.EnqueueDownloadWithPolicy("rf-1", dlDir, "replace", c.ApprovalToken)
			if err != nil {
				t.Fatalf("EnqueueDownloadWithPolicy() = %v", err)
			}

			select {
			case <-entered:
			case <-time.After(5 * time.Second):
				t.Fatalf("timed out reaching %s", gate)
			}

			// Swap A for equal-size, equal-timestamp B before publication.
			swapWithEqualSizeAndTime(t, dir, target, fileB, fixedTime)
			close(release)

			waitUntil(t, 5*time.Second, "job to reach ActionRequired", func() bool {
				j, gerr := a.store.GetJob(ctx, transfer.JobID(jv.ID))
				return gerr == nil && j.State == transfer.StateActionRequired && !a.manager.HasRunnable()
			})

			got, err := os.ReadFile(target)
			if err != nil || string(got) != string(fileB) {
				t.Fatalf("target bytes = %q (err=%v), want %q", string(got), err, string(fileB))
			}
			j, err := a.store.GetJob(ctx, transfer.JobID(jv.ID))
			if err != nil {
				t.Fatal(err)
			}
			partBytes, err := os.ReadFile(j.PartPath)
			if err != nil || string(partBytes) != string(payload) {
				t.Fatalf("verified part preserved = %q (err=%v), want %q", string(partBytes), err, string(payload))
			}
			if stats := a.GetLifetimeStats(); stats.TotalFiles != 0 {
				t.Fatalf("TotalFiles = %d, want 0", stats.TotalFiles)
			}
			a.mu.Lock()
			_, stillHasConsent := a.replaceJobs[j.ID]
			a.mu.Unlock()
			if stillHasConsent {
				t.Fatal("stale replace consent was not revoked after conflict")
			}
		})
	}

	t.Run("UnchangedA", func(t *testing.T) {
		dir := t.TempDir()
		dlDir := filepath.Join(dir, "dl")
		if err := os.MkdirAll(dlDir, 0o755); err != nil {
			t.Fatal(err)
		}
		target := filepath.Join(dlDir, "report.txt")
		if err := os.WriteFile(target, fileA, 0o600); err != nil {
			t.Fatal(err)
		}

		a, srv := setupReplaceTestApp(t, filepath.Join(dir, "db.sqlite"), payload)
		defer srv.Close()
		defer Shutdown(a, ctx)

		c, err := a.CheckDownloadConflict(dlDir, "report.txt")
		if err != nil || !c.Exists || c.ApprovalToken == "" {
			t.Fatalf("CheckDownloadConflict() = %+v, err=%v", c, err)
		}
		jv, err := a.EnqueueDownloadWithPolicy("rf-1", dlDir, "replace", c.ApprovalToken)
		if err != nil {
			t.Fatalf("EnqueueDownloadWithPolicy() = %v", err)
		}
		waitUntil(t, 5*time.Second, "job to complete and release ownership", func() bool {
			j, gerr := a.store.GetJob(ctx, transfer.JobID(jv.ID))
			return gerr == nil && j.State == transfer.StateCompleted && !a.manager.HasRunnable() && !a.paths.IsTargetReserved(target)
		})
		got, err := os.ReadFile(target)
		if err != nil || string(got) != string(payload) {
			t.Fatalf("target bytes = %q (err=%v), want %q", string(got), err, string(payload))
		}
		if stats := a.GetLifetimeStats(); stats.TotalFiles != 1 {
			t.Fatalf("TotalFiles = %d, want 1", stats.TotalFiles)
		}
		a.mu.Lock()
		_, consentRemains := a.replaceJobs[transfer.JobID(jv.ID)]
		a.mu.Unlock()
		if consentRemains {
			t.Fatal("replace consent not released after completion")
		}
	})

	t.Run("NewOccupantAtFormerlyEmptyPath", func(t *testing.T) {
		dir := t.TempDir()
		dlDir := filepath.Join(dir, "dl")
		if err := os.MkdirAll(dlDir, 0o755); err != nil {
			t.Fatal(err)
		}
		target := filepath.Join(dlDir, "report.txt")

		a, srv := setupReplaceTestApp(t, filepath.Join(dir, "db.sqlite"), payload)
		defer srv.Close()
		defer Shutdown(a, ctx)

		entered := make(chan struct{})
		release := make(chan struct{})
		var once sync.Once
		a.mu.Lock()
		a.onDownloadFinalizeStep = func(_ transfer.JobID, step string) {
			if step == "after_intent" {
				once.Do(func() { close(entered) })
				<-release
			}
		}
		a.mu.Unlock()

		c, err := a.CheckDownloadConflict(dlDir, "report.txt")
		if err != nil || c.Exists {
			t.Fatalf("CheckDownloadConflict(empty) = %+v, err=%v", c, err)
		}
		jv, err := a.EnqueueDownload("rf-1", dlDir)
		if err != nil {
			t.Fatalf("EnqueueDownload() = %v", err)
		}
		<-entered
		if err := os.WriteFile(target, fileB, 0o600); err != nil {
			t.Fatal(err)
		}
		close(release)

		waitUntil(t, 5*time.Second, "job to reach ActionRequired", func() bool {
			j, gerr := a.store.GetJob(ctx, transfer.JobID(jv.ID))
			return gerr == nil && j.State == transfer.StateActionRequired && !a.manager.HasRunnable()
		})
		got, err := os.ReadFile(target)
		if err != nil || string(got) != string(fileB) {
			t.Fatalf("new occupant B overwritten: got %q (err=%v), want %q", string(got), err, string(fileB))
		}
		j, _ := a.store.GetJob(ctx, transfer.JobID(jv.ID))
		if partBytes, err := os.ReadFile(j.PartPath); err != nil || string(partBytes) != string(payload) {
			t.Fatalf("verified part not preserved: %q, err=%v", string(partBytes), err)
		}
	})

	t.Run("ModifiedAInPlace", func(t *testing.T) {
		dir := t.TempDir()
		dlDir := filepath.Join(dir, "dl")
		if err := os.MkdirAll(dlDir, 0o755); err != nil {
			t.Fatal(err)
		}
		target := filepath.Join(dlDir, "report.txt")
		if err := os.WriteFile(target, fileA, 0o600); err != nil {
			t.Fatal(err)
		}

		a, srv := setupReplaceTestApp(t, filepath.Join(dir, "db.sqlite"), payload)
		defer srv.Close()
		defer Shutdown(a, ctx)

		entered := make(chan struct{})
		release := make(chan struct{})
		var once sync.Once
		a.mu.Lock()
		a.onDownloadFinalizeStep = func(_ transfer.JobID, step string) {
			if step == "after_intent" {
				once.Do(func() { close(entered) })
				<-release
			}
		}
		a.mu.Unlock()

		c, err := a.CheckDownloadConflict(dlDir, "report.txt")
		if err != nil || !c.Exists || c.ApprovalToken == "" {
			t.Fatalf("CheckDownloadConflict() = %+v, err=%v", c, err)
		}
		jv, err := a.EnqueueDownloadWithPolicy("rf-1", dlDir, "replace", c.ApprovalToken)
		if err != nil {
			t.Fatalf("EnqueueDownloadWithPolicy() = %v", err)
		}
		<-entered

		// Modify A in-place (same NTFS file ID, new content and size/timestamp).
		modifiedA := []byte("MODIFIED-IN-PLACE")
		f, err := os.OpenFile(target, os.O_WRONLY|os.O_TRUNC, 0o600)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = f.Write(modifiedA)
		_ = f.Close()
		close(release)

		waitUntil(t, 5*time.Second, "job to reach ActionRequired", func() bool {
			j, gerr := a.store.GetJob(ctx, transfer.JobID(jv.ID))
			return gerr == nil && j.State == transfer.StateActionRequired && !a.manager.HasRunnable()
		})
		got, err := os.ReadFile(target)
		if err != nil || string(got) != string(modifiedA) {
			t.Fatalf("modified A overwritten: got %q (err=%v), want %q", string(got), err, string(modifiedA))
		}
	})

	t.Run("ApprovedTargetDisappears", func(t *testing.T) {
		dir := t.TempDir()
		dlDir := filepath.Join(dir, "dl")
		if err := os.MkdirAll(dlDir, 0o755); err != nil {
			t.Fatal(err)
		}
		target := filepath.Join(dlDir, "report.txt")
		if err := os.WriteFile(target, fileA, 0o600); err != nil {
			t.Fatal(err)
		}

		a, srv := setupReplaceTestApp(t, filepath.Join(dir, "db.sqlite"), payload)
		defer srv.Close()
		defer Shutdown(a, ctx)

		entered := make(chan struct{})
		release := make(chan struct{})
		var once sync.Once
		a.mu.Lock()
		a.onDownloadFinalizeStep = func(_ transfer.JobID, step string) {
			if step == "after_intent" {
				once.Do(func() { close(entered) })
				<-release
			}
		}
		a.mu.Unlock()

		c, err := a.CheckDownloadConflict(dlDir, "report.txt")
		if err != nil || !c.Exists || c.ApprovalToken == "" {
			t.Fatalf("CheckDownloadConflict() = %+v, err=%v", c, err)
		}
		jv, err := a.EnqueueDownloadWithPolicy("rf-1", dlDir, "replace", c.ApprovalToken)
		if err != nil {
			t.Fatalf("EnqueueDownloadWithPolicy() = %v", err)
		}
		<-entered
		if err := os.Remove(target); err != nil {
			t.Fatal(err)
		}
		close(release)

		waitUntil(t, 5*time.Second, "job to reach ActionRequired", func() bool {
			j, gerr := a.store.GetJob(ctx, transfer.JobID(jv.ID))
			return gerr == nil && j.State == transfer.StateActionRequired && !a.manager.HasRunnable()
		})
		if _, err := os.Stat(target); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("disappeared target should remain absent pending fresh decision, stat err = %v", err)
		}
		j, _ := a.store.GetJob(ctx, transfer.JobID(jv.ID))
		if partBytes, err := os.ReadFile(j.PartPath); err != nil || string(partBytes) != string(payload) {
			t.Fatalf("verified part not preserved: %q, err=%v", string(partBytes), err)
		}
	})

	t.Run("LockedTarget", func(t *testing.T) {
		dir := t.TempDir()
		dlDir := filepath.Join(dir, "dl")
		if err := os.MkdirAll(dlDir, 0o755); err != nil {
			t.Fatal(err)
		}
		target := filepath.Join(dlDir, "report.txt")
		if err := os.WriteFile(target, fileA, 0o600); err != nil {
			t.Fatal(err)
		}

		a, srv := setupReplaceTestApp(t, filepath.Join(dir, "db.sqlite"), payload)
		defer srv.Close()
		defer Shutdown(a, ctx)

		entered := make(chan struct{})
		release := make(chan struct{})
		var once sync.Once
		a.mu.Lock()
		a.onDownloadFinalizeStep = func(_ transfer.JobID, step string) {
			if step == "after_intent" {
				once.Do(func() { close(entered) })
				<-release
			}
		}
		a.mu.Unlock()

		c, err := a.CheckDownloadConflict(dlDir, "report.txt")
		if err != nil || !c.Exists || c.ApprovalToken == "" {
			t.Fatalf("CheckDownloadConflict() = %+v, err=%v", c, err)
		}
		jv, err := a.EnqueueDownloadWithPolicy("rf-1", dlDir, "replace", c.ApprovalToken)
		if err != nil {
			t.Fatalf("EnqueueDownloadWithPolicy() = %v", err)
		}
		<-entered

		// Hold target open without FILE_SHARE_DELETE (os.Open on Windows omits FILE_SHARE_DELETE).
		lockFile, err := os.Open(target)
		if err != nil {
			t.Fatal(err)
		}
		close(release)

		waitUntil(t, 5*time.Second, "job to reach ActionRequired on locked target", func() bool {
			j, gerr := a.store.GetJob(ctx, transfer.JobID(jv.ID))
			return gerr == nil && j.State == transfer.StateActionRequired && !a.manager.HasRunnable()
		})
		_ = lockFile.Close()

		got, err := os.ReadFile(target)
		if err != nil || string(got) != string(fileA) {
			t.Fatalf("locked target bytes = %q (err=%v), want %q", string(got), err, string(fileA))
		}
		j, _ := a.store.GetJob(ctx, transfer.JobID(jv.ID))
		if partBytes, err := os.ReadFile(j.PartPath); err != nil || string(partBytes) != string(payload) {
			t.Fatalf("verified part not preserved on locked target: %q, err=%v", string(partBytes), err)
		}
	})

	t.Run("RestartRevokesConsent", func(t *testing.T) {
		dir := t.TempDir()
		dbPath := filepath.Join(dir, "db.sqlite")
		dlDir := filepath.Join(dir, "dl")
		if err := os.MkdirAll(dlDir, 0o755); err != nil {
			t.Fatal(err)
		}
		target := filepath.Join(dlDir, "report.txt")
		if err := os.WriteFile(target, fileA, 0o600); err != nil {
			t.Fatal(err)
		}

		a1, srv := setupReplaceTestApp(t, dbPath, payload)
		defer srv.Close()

		entered := make(chan struct{})
		release := make(chan struct{})
		var once sync.Once
		a1.mu.Lock()
		a1.onDownloadFinalizeStep = func(_ transfer.JobID, step string) {
			if step == "before_intent" {
				once.Do(func() { close(entered) })
				<-release
			}
		}
		a1.mu.Unlock()

		c, err := a1.CheckDownloadConflict(dlDir, "report.txt")
		if err != nil || !c.Exists || c.ApprovalToken == "" {
			t.Fatalf("CheckDownloadConflict() = %+v, err=%v", c, err)
		}
		jv, err := a1.EnqueueDownloadWithPolicy("rf-1", dlDir, "replace", c.ApprovalToken)
		if err != nil {
			t.Fatalf("EnqueueDownloadWithPolicy() = %v", err)
		}
		<-entered
		// Shutdown before BeginFinalization pauses the job and discards in-memory replace consent.
		doneShut := make(chan struct{})
		go func() {
			Shutdown(a1, ctx)
			close(doneShut)
		}()
		time.Sleep(15 * time.Millisecond)
		close(release)
		<-doneShut

		// Restart on the same DB and resume: replace consent MUST NOT survive restart.
		a2, srv2 := setupReplaceTestApp(t, dbPath, payload)
		defer srv2.Close()
		defer Shutdown(a2, ctx)

		if err := a2.ResumeJob(jv.ID); err != nil {
			t.Fatalf("ResumeJob() after restart = %v", err)
		}
		waitUntil(t, 5*time.Second, "resumed job to hit ActionRequired without stale consent", func() bool {
			j, gerr := a2.store.GetJob(ctx, transfer.JobID(jv.ID))
			return gerr == nil && j.State == transfer.StateActionRequired && !a2.manager.HasRunnable()
		})
		got, err := os.ReadFile(target)
		if err != nil || string(got) != string(fileA) {
			t.Fatalf("target overwritten after restart: got %q (err=%v), want %q", string(got), err, string(fileA))
		}
	})
}
