package auth

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type switchSecretStore struct {
	mu          sync.Mutex
	secrets     map[string][]byte
	failKey     string
	failBatch   error
}

func newSwitchSecretStore() *switchSecretStore {
	return &switchSecretStore{secrets: make(map[string][]byte)}
}

func (s *switchSecretStore) SaveSecret(_ context.Context, key string, ct []byte) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.failKey != "" && key == s.failKey {
		return errors.New("injected secret write failure")
	}
	s.secrets[key] = append([]byte(nil), ct...)
	return nil
}

func (s *switchSecretStore) GetSecret(_ context.Context, key string) ([]byte, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	v, ok := s.secrets[key]
	if !ok {
		return nil, errors.New("record not found")
	}
	return append([]byte(nil), v...), nil
}

func (s *switchSecretStore) DeleteSecret(_ context.Context, key string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.secrets, key)
	return nil
}

type switchNoopProtector struct{}

func (switchNoopProtector) Protect(b []byte) ([]byte, error)   { return append([]byte(nil), b...), nil }
func (switchNoopProtector) Unprotect(b []byte) ([]byte, error) { return append([]byte(nil), b...), nil }

func TestAccountSwitchDuringTransfer(t *testing.T) {
	ctx := context.Background()

	// 1. Account switch between BindAccount and AccessToken rejects request with ErrAccountMismatch.
	t.Run("SwitchBetweenBindAndTokenRetrieval", func(t *testing.T) {
		store := newSwitchSecretStore()
		svc := NewService(store, switchNoopProtector{})

		if _, err := svc.PublishCredentials(ctx,
			&Token{AccessToken: "opaque-a-1", RefreshToken: "opaque-ref-a", Expiry: time.Now().Add(time.Hour)},
			&Account{ID: "acct-A", DisplayEmail: "a@example.invalid"},
		); err != nil {
			t.Fatal(err)
		}

		boundCtx, err := svc.BindAccount(ctx, "acct-A")
		if err != nil {
			t.Fatalf("BindAccount(acct-A) = %v", err)
		}

		// Rotate credentials to acct-B before the bound worker retrieves its token.
		if _, err := svc.PublishCredentials(ctx,
			&Token{AccessToken: "opaque-b-1", RefreshToken: "opaque-ref-b", Expiry: time.Now().Add(time.Hour)},
			&Account{ID: "acct-B", DisplayEmail: "b@example.invalid"},
		); err != nil {
			t.Fatal(err)
		}

		if _, err := svc.AccessToken(boundCtx); !errors.Is(err, ErrAccountMismatch) {
			t.Fatalf("AccessToken(stale boundCtx) = %v, want ErrAccountMismatch", err)
		}
		if err := svc.RefreshAccessToken(boundCtx); !errors.Is(err, ErrAccountMismatch) {
			t.Fatalf("RefreshAccessToken(stale boundCtx) = %v, want ErrAccountMismatch", err)
		}

		// Disconnect also invalidates any bound context for acct-B.
		boundB, err := svc.BindAccount(ctx, "acct-B")
		if err != nil {
			t.Fatal(err)
		}
		if err := svc.Disconnect(ctx); err != nil {
			t.Fatal(err)
		}
		if _, err := svc.AccessToken(boundB); !errors.Is(err, ErrAccountMismatch) {
			t.Fatalf("AccessToken(after Disconnect) = %v, want ErrAccountMismatch", err)
		}
	})

	// 2. Concurrent stale 401s share one refresh flight; cancelled waiter does not cancel live waiters;
	//    delayed 401 for old token does not trigger a second refresh.
	t.Run("SingleFlightRefreshAndCancelledWaiter", func(t *testing.T) {
		var refreshCalls atomic.Int32
		refreshStarted := make(chan struct{})
		releaseRefresh := make(chan struct{})

		tokSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			n := refreshCalls.Add(1)
			if n == 1 {
				close(refreshStarted)
				<-releaseRefresh
			}
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"access_token": "opaque-a-refreshed",
				"token_type":   "Bearer",
				"expires_in":   3600,
			})
		}))
		defer tokSrv.Close()

		store := newSwitchSecretStore()
		svc := NewService(store, switchNoopProtector{})
		cfgJSON, _ := json.Marshal(map[string]any{
			"installed": map[string]any{
				"client_id":     "cid",
				"client_secret": "csec",
				"auth_uri":      tokSrv.URL + "/auth",
				"token_uri":     tokSrv.URL + "/token",
				"redirect_uris": []string{"http://localhost"},
			},
		})
		if _, err := svc.ImportClientConfig(ctx, cfgJSON); err != nil {
			t.Fatal(err)
		}
		if _, err := svc.PublishCredentials(ctx,
			&Token{AccessToken: "opaque-a-old", RefreshToken: "opaque-ref-a", Expiry: time.Now().Add(time.Hour)},
			&Account{ID: "acct-A", DisplayEmail: "a@example.invalid"},
		); err != nil {
			t.Fatal(err)
		}

		waiterCtx, cancelWaiter := context.WithCancel(ctx)
		var wg sync.WaitGroup
		err1 := make(chan error, 1)
		err2 := make(chan error, 1)
		err3 := make(chan error, 1)

		wg.Add(3)
		go func() { defer wg.Done(); err1 <- svc.RefreshIfStale(ctx, "opaque-a-old") }()
		<-refreshStarted
		go func() { defer wg.Done(); err2 <- svc.RefreshIfStale(waiterCtx, "opaque-a-old") }()
		go func() { defer wg.Done(); err3 <- svc.RefreshIfStale(ctx, "opaque-a-old") }()

		// Cancel waiter 2 while the shared refresh is in flight.
		cancelWaiter()
		if err := <-err2; !errors.Is(err, context.Canceled) {
			close(releaseRefresh)
			t.Fatalf("cancelled waiter err = %v, want context.Canceled", err)
		}
		close(releaseRefresh)
		wg.Wait()

		if e1, e3 := <-err1, <-err3; e1 != nil || e3 != nil {
			t.Fatalf("live waiters failed after sibling cancel: e1=%v e3=%v", e1, e3)
		}
		if refreshCalls.Load() != 1 {
			t.Fatalf("refresh HTTP calls = %d, want 1", refreshCalls.Load())
		}

		// Delayed 401 for the already-replaced old token must NOT trigger a second refresh.
		if err := svc.RefreshIfStale(ctx, "opaque-a-old"); err != nil {
			t.Fatalf("delayed stale RefreshIfStale() = %v, want nil", err)
		}
		if refreshCalls.Load() != 1 {
			t.Fatalf("refresh HTTP calls after delayed stale 401 = %d, want 1", refreshCalls.Load())
		}
	})

	// 3. Failed second secret write rolls back token so credentials never split across accounts.
	t.Run("FailedCredentialTransactionRollsBack", func(t *testing.T) {
		store := newSwitchSecretStore()
		svc := NewService(store, switchNoopProtector{})

		if _, err := svc.PublishCredentials(ctx,
			&Token{AccessToken: "opaque-a-orig", RefreshToken: "opaque-ref-a", Expiry: time.Now().Add(time.Hour)},
			&Account{ID: "acct-A", DisplayEmail: "a@example.invalid"},
		); err != nil {
			t.Fatal(err)
		}

		store.mu.Lock()
		store.failKey = secretKeyAccount
		store.mu.Unlock()

		if _, err := svc.PublishCredentials(ctx,
			&Token{AccessToken: "opaque-b-new", RefreshToken: "opaque-ref-b", Expiry: time.Now().Add(time.Hour)},
			&Account{ID: "acct-B", DisplayEmail: "b@example.invalid"},
		); err == nil {
			t.Fatal("PublishCredentials with failed account write = nil, want error")
		}

		store.mu.Lock()
		store.failKey = ""
		store.mu.Unlock()

		acct, err := svc.CurrentAccount(ctx)
		if err != nil || acct.ID != "acct-A" {
			t.Fatalf("account after rollback = %+v (err=%v), want acct-A", acct, err)
		}
		tok, err := svc.AccessToken(ctx)
		if err != nil || tok != "opaque-a-orig" {
			t.Fatalf("token after rollback was not restored (err=%v, matched=%t)", err, tok == "opaque-a-orig")
		}
	})
}
