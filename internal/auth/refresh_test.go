package auth

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type plainSecrets struct{}

func (plainSecrets) Protect(b []byte) ([]byte, error)   { return append([]byte(nil), b...), nil }
func (plainSecrets) Unprotect(b []byte) ([]byte, error) { return append([]byte(nil), b...), nil }

type refreshMemStore struct {
	mu sync.Mutex
	m  map[string][]byte
}

func (s *refreshMemStore) SaveSecret(_ context.Context, key string, ct []byte) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.m == nil {
		s.m = make(map[string][]byte)
	}
	s.m[key] = append([]byte(nil), ct...)
	return nil
}

func (s *refreshMemStore) GetSecret(_ context.Context, key string) ([]byte, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	v, ok := s.m[key]
	if !ok {
		return nil, context.DeadlineExceeded
	}
	return append([]byte(nil), v...), nil
}

func (s *refreshMemStore) DeleteSecret(_ context.Context, key string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.m, key)
	return nil
}

func TestConcurrentRefreshAccessTokenSharesSingleHTTPRefresh(t *testing.T) {
	ctx := context.Background()
	store := &refreshMemStore{}

	var calls atomic.Int32
	entered := make(chan struct{})
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if calls.Add(1) == 1 {
			close(entered)
			<-release
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"access_token": "fresh-tok",
			"expires_in":   3600,
			"token_type":   "Bearer",
		})
	}))
	defer srv.Close()

	svc := NewService(store, plainSecrets{})
	svc.httpClient = srv.Client()

	cfgJSON, _ := json.Marshal(&ClientConfig{
		ClientID: "cid", ClientSecret: "csec", AuthURI: srv.URL + "/auth", TokenURI: srv.URL + "/token",
	})
	tokJSON, _ := json.Marshal(&Token{
		AccessToken: "old-tok", RefreshToken: "ref-tok", Expiry: time.Now().Add(time.Hour),
	})
	_ = store.SaveSecret(ctx, "oauth_client_config", cfgJSON)
	_ = store.SaveSecret(ctx, "oauth_token", tokJSON)

	var wg sync.WaitGroup
	errs := make([]error, 2)
	wg.Add(1)
	go func() {
		defer wg.Done()
		errs[0] = svc.RefreshAccessToken(ctx)
	}()
	<-entered
	wg.Add(1)
	go func() {
		defer wg.Done()
		errs[1] = svc.RefreshAccessToken(ctx)
	}()
	time.Sleep(100 * time.Millisecond)
	close(release)
	wg.Wait()

	if errs[0] != nil || errs[1] != nil {
		t.Fatalf("RefreshAccessToken errors = %v", errs)
	}
	if calls.Load() != 1 {
		t.Fatalf("HTTP token refresh calls = %d, want 1", calls.Load())
	}
}
