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
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/KnightChaser/gdtm/internal/auth"
	"github.com/KnightChaser/gdtm/internal/drive"
	"github.com/KnightChaser/gdtm/internal/transfer"
)

func TestRefreshGenerationProductionPath(t *testing.T) {
	ctx := context.Background()

	t.Run("DelayedSecond401ProductionPathSingleRefresh", func(t *testing.T) {
		dir := t.TempDir()
		dlDir := filepath.Join(dir, "dl")
		if err := os.MkdirAll(dlDir, 0o755); err != nil {
			t.Fatal(err)
		}
		payload := []byte("verified-payload")
		sum256 := fmt.Sprintf("%x", sha256.Sum256(payload))
		sumMD5 := fmt.Sprintf("%x", md5.Sum(payload))

		var refreshCalls atomic.Int32
		refreshDone := make(chan struct{})
		var refreshDoneOnce sync.Once

		oauthSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			n := refreshCalls.Add(1)
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"access_token":  fmt.Sprintf("tok-gen-%d", n+1),
				"refresh_token": "ref-keep",
				"token_type":    "Bearer",
				"expires_in":    3600,
			})
			refreshDoneOnce.Do(func() { close(refreshDone) })
		}))
		defer oauthSrv.Close()

		bothSentOld := make(chan struct{})
		var oldMediaCount atomic.Int32
		var (
			mu          sync.Mutex
			mediaTokens []string
		)

		driveSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			authHdr := r.Header.Get("Authorization")
			if r.URL.Query().Get("alt") == "media" {
				mu.Lock()
				mediaTokens = append(mediaTokens, authHdr)
				mu.Unlock()
				if authHdr == "Bearer tok-gen-1" {
					n := oldMediaCount.Add(1)
					if n == 2 {
						close(bothSentOld)
						// Delay the second 401 until AFTER the first refresh has already completed.
						<-refreshDone
						time.Sleep(25 * time.Millisecond)
					} else {
						// Wait for the second worker to also send with tok-gen-1 before returning the first 401.
						select {
						case <-bothSentOld:
						case <-time.After(5 * time.Second):
						}
					}
					w.WriteHeader(http.StatusUnauthorized)
					return
				}
				w.Header().Set("Content-Range", fmt.Sprintf("bytes 0-%d/%d", len(payload)-1, len(payload)))
				w.WriteHeader(http.StatusPartialContent)
				_, _ = w.Write(payload)
				return
			}
			id := strings.TrimPrefix(r.URL.Path, "/files/")
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"id":             id,
				"name":           id + ".bin",
				"mimeType":       "application/octet-stream",
				"size":           fmt.Sprintf("%d", len(payload)),
				"version":        "1",
				"headRevisionId": "rev-1",
				"sha256Checksum": sum256,
				"md5Checksum":    sumMD5,
				"capabilities":   map[string]any{"canDownload": true},
			})
		}))
		defer driveSrv.Close()

		a := setupOAuthApp(t, filepath.Join(dir, "db.sqlite"), oauthSrv.URL)
		defer Shutdown(a, ctx)
		a.driveCli.BaseURL = driveSrv.URL
		a.driveCli.UploadBaseURL = driveSrv.URL

		prefs := a.GetPreferences()
		prefs.MaxConcurrentFiles = 4
		prefs.ParallelFileMaxMiB = 4
		prefs.MaxRequestRetries = 0 // Zero transient retries must still permit the 1 independent 401 refresh.
		if err := a.SavePreferences(prefs); err != nil {
			t.Fatal(err)
		}

		publishSyntheticAccount(t, a, "principal-A", "tok-gen-1")

		j1, err := a.EnqueueDownload("file-1", dlDir)
		if err != nil {
			t.Fatalf("EnqueueDownload(file-1) = %v", err)
		}
		j2, err := a.EnqueueDownload("file-2", dlDir)
		if err != nil {
			t.Fatalf("EnqueueDownload(file-2) = %v", err)
		}

		waitUntil(t, 10*time.Second, "both downloads to complete after single refresh", func() bool {
			s1, e1 := a.store.GetJob(ctx, transfer.JobID(j1.ID))
			s2, e2 := a.store.GetJob(ctx, transfer.JobID(j2.ID))
			return e1 == nil && e2 == nil && s1.State == transfer.StateCompleted && s2.State == transfer.StateCompleted && !a.manager.HasRunnable()
		})

		if got := refreshCalls.Load(); got != 1 {
			t.Fatalf("OAuth refresh calls = %d, want 1 (delayed 401 must not trigger second refresh)", got)
		}
		mu.Lock()
		gotTokens := append([]string(nil), mediaTokens...)
		mu.Unlock()
		gen2Count := 0
		for _, tok := range gotTokens {
			if tok == "Bearer tok-gen-2" {
				gen2Count++
			}
		}
		if gen2Count != 2 {
			t.Fatalf("subsequent media requests with tok-gen-2 = %d (all=%v), want 2", gen2Count, gotTokens)
		}
	})

	t.Run("SimultaneousExpiryAndCancelledWaiter", func(t *testing.T) {
		dir := t.TempDir()
		var refreshCalls atomic.Int32
		refreshEntered := make(chan struct{})
		refreshRelease := make(chan struct{})
		var enterOnce sync.Once

		oauthSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			refreshCalls.Add(1)
			enterOnce.Do(func() { close(refreshEntered) })
			<-refreshRelease
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"access_token":  "tok-fresh",
				"refresh_token": "ref-keep",
				"token_type":    "Bearer",
				"expires_in":    3600,
			})
		}))
		defer oauthSrv.Close()

		a := setupOAuthApp(t, filepath.Join(dir, "db.sqlite"), oauthSrv.URL)
		defer Shutdown(a, ctx)

		// Publish an already-expired token.
		if _, err := a.authSvc.PublishCredentials(ctx, &auth.Token{
			AccessToken:  "tok-expired",
			RefreshToken: "ref-keep",
			TokenType:    "Bearer",
			Expiry:       time.Now().Add(-5 * time.Minute),
		}, &auth.Account{ID: "principal-A", DisplayEmail: "a@example.test"}); err != nil {
			t.Fatal(err)
		}

		// Leader has a cancellable context; 3 live followers share the same flight.
		leaderCtx, cancelLeader := context.WithCancel(ctx)
		leaderErr := make(chan error, 1)
		go func() {
			_, _, _, err := a.authSvc.AccessTokenWithGeneration(leaderCtx)
			leaderErr <- err
		}()
		<-refreshEntered

		const followers = 3
		followerToks := make(chan string, followers)
		followerErrs := make(chan error, followers)
		for i := 0; i < followers; i++ {
			go func() {
				tok, _, _, err := a.authSvc.AccessTokenWithGeneration(ctx)
				followerToks <- tok
				followerErrs <- err
			}()
		}
		time.Sleep(20 * time.Millisecond)

		// Cancel leader: it must exit immediately without killing the shared flight.
		cancelLeader()
		select {
		case err := <-leaderErr:
			if !errors.Is(err, context.Canceled) {
				t.Fatalf("cancelled leader err = %v, want context.Canceled", err)
			}
		case <-time.After(3 * time.Second):
			t.Fatal("cancelled leader did not exit promptly")
		}

		close(refreshRelease)
		for i := 0; i < followers; i++ {
			if err := <-followerErrs; err != nil {
				t.Fatalf("follower %d err = %v", i, err)
			}
			if tok := <-followerToks; tok != "tok-fresh" {
				t.Fatalf("follower %d token = %q, want tok-fresh", i, tok)
			}
		}
		if got := refreshCalls.Load(); got != 1 {
			t.Fatalf("simultaneous expiry refresh calls = %d, want 1", got)
		}
	})

	t.Run("FailedFlightSharedThenNextSucceeds", func(t *testing.T) {
		dir := t.TempDir()
		var refreshCalls atomic.Int32
		oauthSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			n := refreshCalls.Add(1)
			if n == 1 {
				w.WriteHeader(http.StatusInternalServerError)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"access_token":  "tok-recovered",
				"refresh_token": "ref-keep",
				"token_type":    "Bearer",
				"expires_in":    3600,
			})
		}))
		defer oauthSrv.Close()

		a := setupOAuthApp(t, filepath.Join(dir, "db.sqlite"), oauthSrv.URL)
		defer Shutdown(a, ctx)
		publishSyntheticAccount(t, a, "principal-A", "tok-1")

		if err := a.authSvc.RefreshAccessToken(ctx); err == nil {
			t.Fatal("first failing refresh = nil, want error")
		}
		if err := a.authSvc.RefreshAccessToken(ctx); err != nil {
			t.Fatalf("second refresh after failed flight = %v, want nil", err)
		}
		tok, err := a.authSvc.AccessToken(ctx)
		if err != nil || tok != "tok-recovered" {
			t.Fatalf("AccessToken() = (%q, %v), want tok-recovered", tok, err)
		}
		if got := refreshCalls.Load(); got != 2 {
			t.Fatalf("refresh calls = %d, want 2", got)
		}
	})

	t.Run("AccountChangeDuringRefreshPreservesNewerCredentials", func(t *testing.T) {
		dir := t.TempDir()
		refreshEntered := make(chan struct{})
		refreshRelease := make(chan struct{})
		var enterOnce sync.Once

		oauthSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			enterOnce.Do(func() { close(refreshEntered) })
			<-refreshRelease
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"access_token":  "tok-A-stale-refresh",
				"refresh_token": "ref-A",
				"token_type":    "Bearer",
				"expires_in":    3600,
			})
		}))
		defer oauthSrv.Close()

		a := setupOAuthApp(t, filepath.Join(dir, "db.sqlite"), oauthSrv.URL)
		defer Shutdown(a, ctx)
		publishSyntheticAccount(t, a, "principal-A", "tok-A")

		errCh := make(chan error, 1)
		go func() {
			errCh <- a.authSvc.RefreshAccessToken(ctx)
		}()
		<-refreshEntered

		publishSyntheticAccount(t, a, "principal-B", "tok-B")
		close(refreshRelease)

		if err := <-errCh; !errors.Is(err, auth.ErrAccountMismatch) {
			t.Fatalf("stale refresh during account switch err = %v, want ErrAccountMismatch", err)
		}
		tok, err := a.authSvc.AccessToken(ctx)
		if err != nil || tok != "tok-B" {
			t.Fatalf("newer account token overwritten: got (%q, %v), want tok-B", tok, err)
		}
	})

	t.Run("Repeated401ZeroTransientRetriesStopsActionRequired", func(t *testing.T) {
		dir := t.TempDir()
		dlDir := filepath.Join(dir, "dl")
		if err := os.MkdirAll(dlDir, 0o755); err != nil {
			t.Fatal(err)
		}
		var refreshCalls atomic.Int32
		oauthSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			n := refreshCalls.Add(1)
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"access_token":  fmt.Sprintf("tok-r-%d", n+1),
				"refresh_token": "ref-keep",
				"token_type":    "Bearer",
				"expires_in":    3600,
			})
		}))
		defer oauthSrv.Close()

		var mediaCalls atomic.Int32
		driveSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Query().Get("alt") == "media" {
				mediaCalls.Add(1)
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"id":           "rf-401",
				"name":         "deny.bin",
				"mimeType":     "application/octet-stream",
				"size":         "16",
				"version":      "1",
				"capabilities": map[string]any{"canDownload": true},
			})
		}))
		defer driveSrv.Close()

		a := setupOAuthApp(t, filepath.Join(dir, "db.sqlite"), oauthSrv.URL)
		defer Shutdown(a, ctx)
		a.driveCli.BaseURL = driveSrv.URL
		a.driveCli.UploadBaseURL = driveSrv.URL

		prefs := a.GetPreferences()
		prefs.MaxRequestRetries = 0
		if err := a.SavePreferences(prefs); err != nil {
			t.Fatal(err)
		}
		publishSyntheticAccount(t, a, "principal-A", "tok-r-1")

		jv, err := a.EnqueueDownload("rf-401", dlDir)
		if err != nil {
			t.Fatal(err)
		}
		waitUntil(t, 5*time.Second, "repeated 401 job to hit ActionRequired", func() bool {
			j, gerr := a.store.GetJob(ctx, transfer.JobID(jv.ID))
			return gerr == nil && j.State == transfer.StateActionRequired && !a.manager.HasRunnable()
		})

		j, _ := a.store.GetJob(ctx, transfer.JobID(jv.ID))
		if j.ErrorCategory != transfer.CategoryAuthRequired {
			t.Fatalf("ErrorCategory = %q, want %q", j.ErrorCategory, transfer.CategoryAuthRequired)
		}
		if strings.Contains(j.SanitizedError, "tok-r-") {
			t.Fatalf("raw token leaked in SanitizedError: %q", j.SanitizedError)
		}
		if got := refreshCalls.Load(); got != 1 {
			t.Fatalf("refresh calls on repeated 401 = %d, want 1", got)
		}
		if got := mediaCalls.Load(); got != 2 {
			t.Fatalf("media calls on repeated 401 = %d, want 2 (initial + 1 post-refresh retry)", got)
		}
	})

	t.Run("UnauthorizedErrorPreservesErrorsIsAndNoRawToken", func(t *testing.T) {
		dir := t.TempDir()
		driveSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusUnauthorized)
		}))
		defer driveSrv.Close()

		a := setupOAuthApp(t, filepath.Join(dir, "db.sqlite"), driveSrv.URL)
		defer Shutdown(a, ctx)
		a.driveCli.BaseURL = driveSrv.URL
		publishSyntheticAccount(t, a, "principal-A", "secret-raw-token-xyz")

		_, err := a.driveCli.GetFileMetadata(ctx, "rf-1")
		if !errors.Is(err, drive.ErrUnauthorized) {
			t.Fatalf("err = %v, want errors.Is(drive.ErrUnauthorized)", err)
		}
		if strings.Contains(err.Error(), "secret-raw-token-xyz") {
			t.Fatalf("raw token leaked into error string: %q", err.Error())
		}
		var reqErr *drive.RequestError
		if !errors.As(err, &reqErr) || reqErr.AccountGen == 0 || reqErr.TokenGen == 0 {
			t.Fatalf("RequestError missing opaque generation pair: %+v", reqErr)
		}
	})
}
