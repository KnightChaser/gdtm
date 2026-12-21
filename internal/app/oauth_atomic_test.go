package app

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"testing"
	"time"

	"github.com/KnightChaser/gdtm/internal/auth"
	"github.com/KnightChaser/gdtm/internal/transfer"
	_ "modernc.org/sqlite"
)

type staticUserFetcher struct {
	accounts map[string]*auth.Account
}

func (f staticUserFetcher) FetchUser(_ context.Context, accessToken string) (*auth.Account, error) {
	acct, ok := f.accounts[accessToken]
	if !ok {
		return nil, fmt.Errorf("unknown token %q", accessToken)
	}
	cp := *acct
	return &cp, nil
}

func newFakeOAuthServer(t *testing.T, codeToToken map[string]string) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := r.ParseForm(); err != nil {
			http.Error(w, "bad form", http.StatusBadRequest)
			return
		}
		code := r.FormValue("code")
		tok, ok := codeToToken[code]
		if !ok {
			http.Error(w, "unknown code", http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"access_token":  tok,
			"refresh_token": "ref-" + tok,
			"token_type":    "Bearer",
			"expires_in":    3600,
		})
	}))
}

func fakeBrowserWithCode(code string) auth.BrowserOpener {
	return func(ctx context.Context, authURL string) error {
		u, err := url.Parse(authURL)
		if err != nil {
			return err
		}
		redirectURI := u.Query().Get("redirect_uri")
		state := u.Query().Get("state")
		cbURL := fmt.Sprintf("%s?code=%s&state=%s", redirectURI, url.QueryEscape(code), url.QueryEscape(state))
		go func() {
			req, err := http.NewRequestWithContext(ctx, http.MethodGet, cbURL, nil)
			if err != nil {
				return
			}
			resp, err := http.DefaultClient.Do(req)
			if err == nil && resp != nil {
				_ = resp.Body.Close()
			}
		}()
		return nil
	}
}

func setupOAuthApp(t *testing.T, dbPath, tokenURL string) *App {
	t.Helper()
	ctx := context.Background()
	a := NewApp()
	a.ctx = ctx
	a.emit = func(context.Context, string, ...any) {}
	a.protector = testSecrets{}
	if err := a.initWithDBPath(ctx, dbPath); err != nil {
		t.Fatalf("initWithDBPath() = %v", err)
	}
	rawCfg := fmt.Sprintf(`{"installed":{"client_id":"cid-1","client_secret":"csec-1","auth_uri":"http://127.0.0.1/auth","token_uri":"%s","redirect_uris":["http://127.0.0.1"]}}`, tokenURL)
	if err := a.ImportOAuthClientJSON(rawCfg); err != nil {
		Shutdown(a, ctx)
		t.Fatalf("ImportOAuthClientJSON() = %v", err)
	}
	return a
}

func reopenAuthStatus(t *testing.T, dbPath string) AuthStatus {
	t.Helper()
	ctx := context.Background()
	a := NewApp()
	a.ctx = ctx
	a.emit = func(context.Context, string, ...any) {}
	a.protector = testSecrets{}
	if err := a.initWithDBPath(ctx, dbPath); err != nil {
		t.Fatalf("reopen initWithDBPath() = %v", err)
	}
	defer Shutdown(a, ctx)
	return a.GetAuthStatus()
}

func TestOAuthAtomicAcceptance(t *testing.T) {
	ctx := context.Background()
	fetcher := staticUserFetcher{
		accounts: map[string]*auth.Account{
			"tok-A": {ID: "principal-A", DisplayEmail: "a@example.test"},
			"tok-B": {ID: "principal-B", DisplayEmail: "b@example.test"},
		},
	}

	t.Run("TwoSimultaneousSignInsOnlyFirstCommitterWins", func(t *testing.T) {
		dir := t.TempDir()
		dbPath := filepath.Join(dir, "oauth_race.db")
		srv := newFakeOAuthServer(t, map[string]string{"code-A": "tok-A", "code-B": "tok-B"})
		defer srv.Close()

		a := setupOAuthApp(t, dbPath, srv.URL)
		defer Shutdown(a, ctx)

		gateAEntered := make(chan struct{})
		gateARelease := make(chan struct{})
		gateBEntered := make(chan struct{})
		gateBRelease := make(chan struct{})

		type res struct {
			st  AuthStatus
			err error
		}
		resA := make(chan res, 1)
		resB := make(chan res, 1)

		go func() {
			st, err := a.signInWith(ctx, fakeBrowserWithCode("code-A"), fetcher, func() {
				close(gateAEntered)
				<-gateARelease
			})
			resA <- res{st, err}
		}()
		go func() {
			st, err := a.signInWith(ctx, fakeBrowserWithCode("code-B"), fetcher, func() {
				close(gateBEntered)
				<-gateBRelease
			})
			resB <- res{st, err}
		}()

		select {
		case <-gateAEntered:
		case <-time.After(5 * time.Second):
			t.Fatal("sign-in A never reached pre-commit gate")
		}
		select {
		case <-gateBEntered:
		case <-time.After(5 * time.Second):
			t.Fatal("sign-in B never reached pre-commit gate")
		}

		// Allow B to commit first, then release A.
		close(gateBRelease)
		rb := <-resB
		if rb.err != nil || rb.st.AccountID != "principal-B" {
			t.Fatalf("sign-in B = (%+v, %v), want principal-B", rb.st, rb.err)
		}

		close(gateARelease)
		ra := <-resA
		if !errors.Is(ra.err, auth.ErrStaleSignIn) {
			t.Fatalf("sign-in A err = %v, want ErrStaleSignIn", ra.err)
		}

		live := a.GetAuthStatus()
		if !live.Connected || live.AccountID != "principal-B" {
			t.Fatalf("live status = %+v, want principal-B", live)
		}
		Shutdown(a, ctx)

		persisted := reopenAuthStatus(t, dbPath)
		if !persisted.Connected || persisted.AccountID != "principal-B" {
			t.Fatalf("reopened DB status = %+v, want principal-B", persisted)
		}
	})

	t.Run("DisconnectInvalidatesPendingSignIn", func(t *testing.T) {
		dir := t.TempDir()
		dbPath := filepath.Join(dir, "oauth_disc.db")
		srv := newFakeOAuthServer(t, map[string]string{"code-A": "tok-A"})
		defer srv.Close()

		a := setupOAuthApp(t, dbPath, srv.URL)
		defer Shutdown(a, ctx)

		// Seed initial signed-in account.
		if _, err := a.authSvc.PublishCredentials(ctx, &auth.Token{AccessToken: "tok-init", Expiry: time.Now().Add(time.Hour)}, &auth.Account{ID: "principal-init", DisplayEmail: "init@example.test"}); err != nil {
			t.Fatal(err)
		}

		entered := make(chan struct{})
		release := make(chan struct{})
		errCh := make(chan error, 1)
		go func() {
			_, err := a.signInWith(ctx, fakeBrowserWithCode("code-A"), fetcher, func() {
				close(entered)
				<-release
			})
			errCh <- err
		}()
		<-entered

		// Disconnect while sign-in A is open (proves admission guard is not held during login).
		if err := a.Disconnect(); err != nil {
			t.Fatalf("Disconnect() during pending sign-in = %v", err)
		}
		close(release)

		if err := <-errCh; !errors.Is(err, auth.ErrStaleSignIn) {
			t.Fatalf("stale sign-in after Disconnect err = %v, want ErrStaleSignIn", err)
		}
		if st := a.GetAuthStatus(); st.Connected {
			t.Fatalf("stale sign-in resurrected disconnected account: %+v", st)
		}
		Shutdown(a, ctx)

		if persisted := reopenAuthStatus(t, dbPath); persisted.Connected {
			t.Fatalf("reopened DB shows connected after Disconnect: %+v", persisted)
		}
	})

	t.Run("ConfigReplacementInvalidatesPendingSignIn", func(t *testing.T) {
		dir := t.TempDir()
		dbPath := filepath.Join(dir, "oauth_cfg.db")
		srv := newFakeOAuthServer(t, map[string]string{"code-A": "tok-A"})
		defer srv.Close()

		a := setupOAuthApp(t, dbPath, srv.URL)
		defer Shutdown(a, ctx)

		entered := make(chan struct{})
		release := make(chan struct{})
		errCh := make(chan error, 1)
		go func() {
			_, err := a.signInWith(ctx, fakeBrowserWithCode("code-A"), fetcher, func() {
				close(entered)
				<-release
			})
			errCh <- err
		}()
		<-entered

		newCfg := fmt.Sprintf(`{"installed":{"client_id":"cid-2","client_secret":"csec-2","auth_uri":"http://127.0.0.1/auth","token_uri":"%s","redirect_uris":["http://127.0.0.1"]}}`, srv.URL)
		if err := a.ImportOAuthClientJSON(newCfg); err != nil {
			t.Fatalf("ImportOAuthClientJSON(replacement) = %v", err)
		}
		close(release)

		if err := <-errCh; !errors.Is(err, auth.ErrStaleSignIn) {
			t.Fatalf("stale sign-in after config replacement err = %v, want ErrStaleSignIn", err)
		}
		if st := a.GetAuthStatus(); st.Connected {
			t.Fatalf("stale sign-in committed after config replacement: %+v", st)
		}
		Shutdown(a, ctx)

		if persisted := reopenAuthStatus(t, dbPath); persisted.Connected {
			t.Fatalf("reopened DB shows connected after rejected sign-in: %+v", persisted)
		}
	})

	t.Run("InterveningAdmissionRejectsPendingSignIn", func(t *testing.T) {
		dir := t.TempDir()
		dbPath := filepath.Join(dir, "oauth_admit.db")
		srv := newFakeOAuthServer(t, map[string]string{"code-B": "tok-B"})
		defer srv.Close()

		a := setupOAuthApp(t, dbPath, srv.URL)
		defer Shutdown(a, ctx)

		if _, err := a.authSvc.PublishCredentials(ctx, &auth.Token{AccessToken: "tok-A", Expiry: time.Now().Add(time.Hour)}, &auth.Account{ID: "principal-A", DisplayEmail: "a@example.test"}); err != nil {
			t.Fatal(err)
		}

		// Replace manager with a blocking runner so we can keep a runnable job active deterministically.
		a.manager.Shutdown()
		runStarted := make(chan struct{})
		a.manager = transfer.NewPersistentManager(a.store, nil, func(rctx context.Context, _ *transfer.Job, _ func(int64)) error {
			select {
			case runStarted <- struct{}{}:
			default:
			}
			<-rctx.Done()
			return rctx.Err()
		}, nil)

		entered := make(chan struct{})
		release := make(chan struct{})
		errCh := make(chan error, 1)
		go func() {
			_, err := a.signInWith(ctx, fakeBrowserWithCode("code-B"), fetcher, func() {
				close(entered)
				<-release
			})
			errCh <- err
		}()
		<-entered

		// Admit a runnable job while sign-in B is pending.
		now := time.Now().UTC()
		job := &transfer.Job{
			ID: "j-run", Direction: transfer.DirectionUpload, AccountID: "principal-A",
			OriginalName: "f.bin", TotalBytes: 10, ChunkSize: 10, State: transfer.StateQueued,
			CreatedAt: now, UpdatedAt: now,
		}
		if err := a.manager.EnqueueWithCommit(job, func() error { return a.store.CreateJob(ctx, job) }); err != nil {
			t.Fatal(err)
		}
		<-runStarted
		close(release)

		if err := <-errCh; err == nil {
			t.Fatal("sign-in during active transfer = nil, want error")
		}
		if st := a.GetAuthStatus(); !st.Connected || st.AccountID != "principal-A" {
			t.Fatalf("live status = %+v, want principal-A preserved", st)
		}
		Shutdown(a, ctx)

		if persisted := reopenAuthStatus(t, dbPath); !persisted.Connected || persisted.AccountID != "principal-A" {
			t.Fatalf("reopened DB status = %+v, want principal-A preserved", persisted)
		}
	})

	t.Run("ForcedSecondWriteFailureRollsBackAtomically", func(t *testing.T) {
		dir := t.TempDir()
		dbPath := filepath.Join(dir, "oauth_fail.db")
		srv := newFakeOAuthServer(t, map[string]string{"code-B": "tok-B"})
		defer srv.Close()

		a := setupOAuthApp(t, dbPath, srv.URL)
		defer Shutdown(a, ctx)

		if _, err := a.authSvc.PublishCredentials(ctx, &auth.Token{AccessToken: "tok-A", Expiry: time.Now().Add(time.Hour)}, &auth.Account{ID: "principal-A", DisplayEmail: "a@example.test"}); err != nil {
			t.Fatal(err)
		}
		genBefore := a.authSvc.AccountGeneration()

		// Inject a SQLite trigger that fails writing oauth_account (second secret in SaveSecrets).
		rawDB, err := sql.Open("sqlite", dbPath)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := rawDB.ExecContext(ctx, `CREATE TRIGGER fail_acct_secret BEFORE INSERT ON secrets WHEN NEW.key = 'oauth_account' BEGIN SELECT RAISE(ABORT, 'injected second secret failure'); END;`); err != nil {
			_ = rawDB.Close()
			t.Fatal(err)
		}
		if _, err := rawDB.ExecContext(ctx, `CREATE TRIGGER fail_acct_secret_upd BEFORE UPDATE ON secrets WHEN NEW.key = 'oauth_account' BEGIN SELECT RAISE(ABORT, 'injected second secret failure'); END;`); err != nil {
			_ = rawDB.Close()
			t.Fatal(err)
		}
		_ = rawDB.Close()

		if _, err := a.signInWith(ctx, fakeBrowserWithCode("code-B"), fetcher, nil); err == nil {
			t.Fatal("signInWith with forced second-write failure = nil, want error")
		}
		if gotGen := a.authSvc.AccountGeneration(); gotGen != genBefore {
			t.Fatalf("accountGen changed on failed commit: got %d, want %d", gotGen, genBefore)
		}
		if st := a.GetAuthStatus(); !st.Connected || st.AccountID != "principal-A" {
			t.Fatalf("cache corrupted after failed commit: %+v", st)
		}
		Shutdown(a, ctx)

		if persisted := reopenAuthStatus(t, dbPath); !persisted.Connected || persisted.AccountID != "principal-A" {
			t.Fatalf("reopened DB corrupted after failed commit: %+v", persisted)
		}
	})
}
