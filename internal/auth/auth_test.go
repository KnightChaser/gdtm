package auth

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"
)

type memSecretStore struct {
	mu   sync.Mutex
	data map[string][]byte
}

func newMemSecretStore() *memSecretStore {
	return &memSecretStore{data: make(map[string][]byte)}
}

func (m *memSecretStore) SaveSecret(_ context.Context, key string, ciphertext []byte) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.data[key] = append([]byte(nil), ciphertext...)
	return nil
}

func (m *memSecretStore) GetSecret(_ context.Context, key string) ([]byte, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	v, ok := m.data[key]
	if !ok {
		return nil, errors.New("record not found")
	}
	return append([]byte(nil), v...), nil
}

func (m *memSecretStore) DeleteSecret(_ context.Context, key string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.data, key)
	return nil
}

type xorProtector struct{}

func (xorProtector) Protect(p []byte) ([]byte, error) {
	out := make([]byte, len(p))
	for i, b := range p {
		out[i] = b ^ 0x5A
	}
	return out, nil
}

func (xorProtector) Unprotect(c []byte) ([]byte, error) {
	return xorProtector{}.Protect(c)
}

type mockUserFetcher struct {
	acct *Account
}

func (m mockUserFetcher) FetchUser(_ context.Context, _ string) (*Account, error) {
	return m.acct, nil
}

func importTestConfig(t *testing.T, svc *Service, tokenURI string) {
	t.Helper()
	raw := fmt.Sprintf(`{"installed":{"client_id":"cid-123","client_secret":"csec-456","auth_uri":"https://accounts.example.test/auth","token_uri":%q}}`, tokenURI)
	if _, err := svc.ImportClientConfig(context.Background(), []byte(raw)); err != nil {
		t.Fatalf("ImportClientConfig() error = %v", err)
	}
}

func TestSignInPKCEAndRefreshPreservesRefreshToken(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	var refreshCalls int
	tokenSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		w.Header().Set("Content-Type", "application/json")
		switch r.Form.Get("grant_type") {
		case "authorization_code":
			if r.Form.Get("code_verifier") == "" {
				t.Error("expected code_verifier in token exchange")
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"access_token":  "access-1",
				"refresh_token": "refresh-original",
				"token_type":    "Bearer",
				"expires_in":    10, // will be expired relative to 60s skew
			})
		case "refresh_token":
			refreshCalls++
			if r.Form.Get("refresh_token") != "refresh-original" {
				t.Errorf("unexpected refresh_token: %s", r.Form.Get("refresh_token"))
			}
			// Omit refresh_token in response to verify preservation.
			_ = json.NewEncoder(w).Encode(map[string]any{
				"access_token": "access-2",
				"token_type":   "Bearer",
				"expires_in":   3600,
			})
		default:
			http.Error(w, "bad grant", http.StatusBadRequest)
		}
	}))
	defer tokenSrv.Close()

	svc := NewService(newMemSecretStore(), xorProtector{})
	importTestConfig(t, svc, tokenSrv.URL)

	acct, err := svc.SignIn(ctx, func(_ context.Context, authURL string) error {
		u, err := url.Parse(authURL)
		if err != nil {
			return err
		}
		cb := u.Query().Get("redirect_uri") + "?code=auth-code-1&state=" + url.QueryEscape(u.Query().Get("state"))
		go func() {
			resp, err := http.Get(cb)
			if err == nil {
				_ = resp.Body.Close()
			}
		}()
		return nil
	}, mockUserFetcher{acct: &Account{ID: "perm-1", DisplayEmail: "user@example.com"}})
	if err != nil {
		t.Fatalf("SignIn() error = %v", err)
	}
	if acct.ID != "perm-1" {
		t.Fatalf("Account.ID = %q, want perm-1", acct.ID)
	}

	// AccessToken should refresh because expires_in=10 is within 60s skew.
	tok, err := svc.AccessToken(ctx)
	if err != nil {
		t.Fatalf("AccessToken() error = %v", err)
	}
	if tok != "access-2" || refreshCalls != 1 {
		t.Fatalf("tok=%q refreshCalls=%d, want access-2 and 1", tok, refreshCalls)
	}

	// Wrong-account resume must be rejected.
	if err := svc.ValidateAccount(ctx, "perm-other"); !errors.Is(err, ErrAccountMismatch) {
		t.Fatalf("ValidateAccount() error = %v, want ErrAccountMismatch", err)
	}

	// Disconnect clears token and account.
	if err := svc.Disconnect(ctx); err != nil {
		t.Fatalf("Disconnect() error = %v", err)
	}
	if _, err := svc.CurrentAccount(ctx); !errors.Is(err, ErrNotSignedIn) {
		t.Fatalf("CurrentAccount() after Disconnect error = %v, want ErrNotSignedIn", err)
	}
}

func TestSignInStateMismatchAndDenial(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	svc := NewService(newMemSecretStore(), xorProtector{})
	importTestConfig(t, svc, "https://oauth.example.test/token")

	// State mismatch.
	_, err := svc.SignIn(ctx, func(_ context.Context, authURL string) error {
		u, _ := url.Parse(authURL)
		cb := u.Query().Get("redirect_uri") + "?code=c1&state=wrong-state"
		go func() {
			resp, err := http.Get(cb)
			if err == nil {
				_ = resp.Body.Close()
			}
		}()
		return nil
	}, mockUserFetcher{acct: &Account{ID: "perm-1"}})
	if !errors.Is(err, ErrStateMismatch) {
		t.Fatalf("expected ErrStateMismatch, got %v", err)
	}

	// User denial.
	_, err = svc.SignIn(ctx, func(_ context.Context, authURL string) error {
		u, _ := url.Parse(authURL)
		cb := u.Query().Get("redirect_uri") + "?error=access_denied"
		go func() {
			resp, err := http.Get(cb)
			if err == nil {
				_ = resp.Body.Close()
			}
		}()
		return nil
	}, mockUserFetcher{acct: &Account{ID: "perm-1"}})
	if !errors.Is(err, ErrOAuthDenied) {
		t.Fatalf("expected ErrOAuthDenied, got %v", err)
	}
}

func TestTokenStringRedactsSecrets(t *testing.T) {
	tok := Token{
		AccessToken:  "ya29.super-secret-access",
		RefreshToken: "1//super-secret-refresh",
		TokenType:    "Bearer",
	}
	s := tok.String()
	if strings.Contains(s, "ya29.super-secret-access") || strings.Contains(s, "1//super-secret-refresh") {
		t.Fatalf("Token.String() leaked secret: %s", s)
	}
}
