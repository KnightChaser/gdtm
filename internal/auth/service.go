package auth

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/KnightChaser/gdtm/internal/platform"
)

const (
	secretKeyClientConfig = "oauth_client_config"
	secretKeyToken        = "oauth_token"
	secretKeyAccount      = "oauth_account"
)

var (
	// ErrNotSignedIn is returned when no authenticated account is stored.
	ErrNotSignedIn = errors.New("not signed in")
	// ErrNoClientConfig is returned when OAuth client JSON has not been imported.
	ErrNoClientConfig = errors.New("oauth client configuration not imported")
	// ErrAccountMismatch is returned when a job's bound account differs from the active account.
	ErrAccountMismatch = errors.New("account mismatch: job belongs to a different Google account")
	// ErrOAuthDenied is returned when the user denies consent in the browser.
	ErrOAuthDenied = errors.New("oauth authorization denied")
	// ErrStateMismatch is returned when the OAuth callback state does not match.
	ErrStateMismatch = errors.New("oauth state mismatch")
)

// Token represents an OAuth 2.0 access/refresh token pair.
type Token struct {
	AccessToken  string    `json:"access_token"`
	RefreshToken string    `json:"refresh_token"`
	TokenType    string    `json:"token_type"`
	Expiry       time.Time `json:"expiry"`
}

// String redacts sensitive token fields for safe logging.
func (t Token) String() string {
	return fmt.Sprintf("Token{type=%s hasAccess=%t hasRefresh=%t expiry=%s}",
		t.TokenType, t.AccessToken != "", t.RefreshToken != "", t.Expiry.UTC().Format(time.RFC3339))
}

// Valid reports whether the access token is non-empty and not expired (with a 60s skew margin).
func (t *Token) Valid(now time.Time) bool {
	if t == nil || t.AccessToken == "" {
		return false
	}
	if t.Expiry.IsZero() {
		return true
	}
	return now.Add(60 * time.Second).Before(t.Expiry)
}

// SecretStore persists DPAPI-encrypted blobs.
type SecretStore interface {
	SaveSecret(ctx context.Context, key string, ciphertext []byte) error
	GetSecret(ctx context.Context, key string) ([]byte, error)
	DeleteSecret(ctx context.Context, key string) error
}

// UserInfoFetcher retrieves the authenticated Google Drive account identity.
type UserInfoFetcher interface {
	FetchUser(ctx context.Context, accessToken string) (*Account, error)
}

// BrowserOpener opens a URL in the user's system browser.
type BrowserOpener func(ctx context.Context, authURL string) error

// Service manages desktop OAuth PKCE sign-in, token refresh, account binding, and disconnect.
type Service struct {
	store       SecretStore
	protector   platform.SecretProtector
	httpClient  *http.Client
	now         func() time.Time

	mu          sync.Mutex
	refreshMu   sync.Mutex
	refreshDone chan struct{}
	refreshErr  error
}

// NewService creates a new OAuth Service backed by a SecretStore and SecretProtector.
func NewService(store SecretStore, protector platform.SecretProtector) *Service {
	return &Service{
		store:      store,
		protector:  protector,
		httpClient: &http.Client{Timeout: 30 * time.Second},
		now:        time.Now,
	}
}

// ImportClientConfig validates and stores the DPAPI-encrypted Desktop OAuth client config.
func (s *Service) ImportClientConfig(ctx context.Context, rawJSON []byte) (*ClientConfig, error) {
	cfg, err := ParseClientConfigJSON(rawJSON)
	if err != nil {
		return nil, err
	}
	encoded, err := json.Marshal(cfg)
	if err != nil {
		return nil, err
	}
	if err := s.saveEncrypted(ctx, secretKeyClientConfig, encoded); err != nil {
		return nil, err
	}
	return cfg, nil
}

// SignIn runs the Authorization Code + PKCE S256 loopback flow on 127.0.0.1:0.
func (s *Service) SignIn(ctx context.Context, openBrowser BrowserOpener, userFetcher UserInfoFetcher) (*Account, error) {
	if openBrowser == nil {
		return nil, errors.New("browser opener must not be nil")
	}
	if userFetcher == nil {
		return nil, errors.New("user info fetcher must not be nil")
	}

	cfg, err := s.loadClientConfig(ctx)
	if err != nil {
		return nil, err
	}

	pkce, err := GeneratePKCE()
	if err != nil {
		return nil, err
	}
	state, err := GenerateState()
	if err != nil {
		return nil, err
	}

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, fmt.Errorf("listen loopback: %w", err)
	}
	defer ln.Close()

	redirectURI := fmt.Sprintf("http://%s/callback", ln.Addr().String())

	type cbResult struct {
		code string
		err  error
	}
	cbCh := make(chan cbResult, 1)

	mux := http.NewServeMux()
	mux.HandleFunc("/callback", func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		if errParam := q.Get("error"); errParam != "" {
			http.Error(w, "Authorization denied. You may close this window.", http.StatusBadRequest)
			select {
			case cbCh <- cbResult{err: fmt.Errorf("%w: %s", ErrOAuthDenied, errParam)}:
			default:
			}
			return
		}
		if q.Get("state") != state {
			http.Error(w, "Invalid OAuth state. You may close this window.", http.StatusBadRequest)
			select {
			case cbCh <- cbResult{err: ErrStateMismatch}:
			default:
			}
			return
		}
		code := q.Get("code")
		if code == "" {
			http.Error(w, "Missing authorization code.", http.StatusBadRequest)
			select {
			case cbCh <- cbResult{err: errors.New("missing authorization code")}:
			default:
			}
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = io.WriteString(w, "<html><body><h3>Authorization complete.</h3><p>You may close this tab and return to gdtm.</p></body></html>")
		select {
		case cbCh <- cbResult{code: code}:
		default:
		}
	})

	srv := &http.Server{Handler: mux}
	go func() {
		_ = srv.Serve(ln)
	}()
	defer func() {
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_ = srv.Shutdown(shutdownCtx)
	}()

	authURL := buildAuthURL(cfg, redirectURI, state, pkce.Challenge)
	if err := openBrowser(ctx, authURL); err != nil {
		return nil, fmt.Errorf("open browser: %w", err)
	}

	var code string
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case res := <-cbCh:
		if res.err != nil {
			return nil, res.err
		}
		code = res.code
	}

	tok, err := s.exchangeCode(ctx, cfg, code, redirectURI, pkce.Verifier)
	if err != nil {
		return nil, err
	}

	acct, err := userFetcher.FetchUser(ctx, tok.AccessToken)
	if err != nil {
		return nil, fmt.Errorf("fetch user identity: %w", err)
	}
	if acct == nil || acct.ID == "" {
		return nil, errors.New("drive about.user returned empty account ID")
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.saveTokenLocked(ctx, tok); err != nil {
		return nil, err
	}
	if err := s.saveAccountLocked(ctx, acct); err != nil {
		return nil, err
	}
	return acct, nil
}

// AccessToken returns a valid access token, refreshing it if expired.
func (s *Service) AccessToken(ctx context.Context) (string, error) {
	return s.accessToken(ctx, false)
}

// RefreshAccessToken replaces a locally valid token rejected by Drive,
// sharing a single in-flight refresh across concurrent 401 callers.
func (s *Service) RefreshAccessToken(ctx context.Context) error {
	s.refreshMu.Lock()
	if done := s.refreshDone; done != nil {
		s.refreshMu.Unlock()
		select {
		case <-done:
			s.refreshMu.Lock()
			err := s.refreshErr
			s.refreshMu.Unlock()
			return err
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	done := make(chan struct{})
	s.refreshDone = done
	s.refreshMu.Unlock()

	_, err := s.accessToken(ctx, true)

	s.refreshMu.Lock()
	s.refreshErr = err
	s.refreshDone = nil
	close(done)
	s.refreshMu.Unlock()
	return err
}

func (s *Service) accessToken(ctx context.Context, force bool) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	tok, err := s.loadTokenLocked(ctx)
	if err != nil {
		return "", err
	}
	if !force && tok.Valid(s.now()) {
		return tok.AccessToken, nil
	}
	if tok.RefreshToken == "" {
		return "", ErrNotSignedIn
	}

	cfg, err := s.loadClientConfig(ctx)
	if err != nil {
		return "", err
	}

	refreshed, err := s.refreshToken(ctx, cfg, tok.RefreshToken)
	if err != nil {
		return "", err
	}
	// Preserve existing refresh token if the server omits it on refresh.
	if refreshed.RefreshToken == "" {
		refreshed.RefreshToken = tok.RefreshToken
	}
	if err := s.saveTokenLocked(ctx, refreshed); err != nil {
		return "", err
	}
	return refreshed.AccessToken, nil
}

// CurrentAccount returns the currently bound Google Drive account.
func (s *Service) CurrentAccount(ctx context.Context) (*Account, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	raw, err := s.loadDecrypted(ctx, secretKeyAccount)
	if err != nil {
		if errors.Is(err, platform.ErrEmptyInput) || strings.Contains(err.Error(), "not found") {
			return nil, ErrNotSignedIn
		}
		return nil, err
	}
	var acct Account
	if err := json.Unmarshal(raw, &acct); err != nil {
		return nil, err
	}
	if acct.ID == "" {
		return nil, ErrNotSignedIn
	}
	return &acct, nil
}

// ValidateAccount ensures the currently signed-in account matches jobAccountID.
func (s *Service) ValidateAccount(ctx context.Context, jobAccountID string) error {
	acct, err := s.CurrentAccount(ctx)
	if err != nil {
		return err
	}
	if acct.ID != jobAccountID {
		return fmt.Errorf("%w: active=%s job=%s", ErrAccountMismatch, acct.ID, jobAccountID)
	}
	return nil
}

// Disconnect removes stored tokens and account identity while preserving job checkpoints.
func (s *Service) Disconnect(ctx context.Context) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	if err := s.store.DeleteSecret(ctx, secretKeyToken); err != nil {
		return err
	}
	return s.store.DeleteSecret(ctx, secretKeyAccount)
}

func buildAuthURL(cfg *ClientConfig, redirectURI, state, codeChallenge string) string {
	v := url.Values{}
	v.Set("client_id", cfg.ClientID)
	v.Set("redirect_uri", redirectURI)
	v.Set("response_type", "code")
	v.Set("scope", DriveScope)
	v.Set("access_type", "offline")
	v.Set("prompt", "consent")
	v.Set("state", state)
	v.Set("code_challenge", codeChallenge)
	v.Set("code_challenge_method", "S256")
	return cfg.AuthURI + "?" + v.Encode()
}

type tokenResponse struct {
	AccessToken  string `json:"access_token"`
	RefreshToken string `json:"refresh_token"`
	TokenType    string `json:"token_type"`
	ExpiresIn    int64  `json:"expires_in"`
	Error        string `json:"error"`
	ErrorDesc    string `json:"error_description"`
}

func (s *Service) exchangeCode(ctx context.Context, cfg *ClientConfig, code, redirectURI, verifier string) (*Token, error) {
	form := url.Values{}
	form.Set("client_id", cfg.ClientID)
	if cfg.ClientSecret != "" {
		form.Set("client_secret", cfg.ClientSecret)
	}
	form.Set("code", code)
	form.Set("code_verifier", verifier)
	form.Set("redirect_uri", redirectURI)
	form.Set("grant_type", "authorization_code")

	return s.postTokenForm(ctx, cfg.TokenURI, form)
}

func (s *Service) refreshToken(ctx context.Context, cfg *ClientConfig, refreshTok string) (*Token, error) {
	form := url.Values{}
	form.Set("client_id", cfg.ClientID)
	if cfg.ClientSecret != "" {
		form.Set("client_secret", cfg.ClientSecret)
	}
	form.Set("refresh_token", refreshTok)
	form.Set("grant_type", "refresh_token")

	return s.postTokenForm(ctx, cfg.TokenURI, form)
}

func (s *Service) postTokenForm(ctx context.Context, tokenURI string, form url.Values) (*Token, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, tokenURI, strings.NewReader(form.Encode()))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")

	resp, err := s.httpClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("token request: %w", err)
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return nil, fmt.Errorf("read token response: %w", err)
	}

	var tr tokenResponse
	if err := json.Unmarshal(body, &tr); err != nil {
		return nil, fmt.Errorf("decode token response (status %d): %w", resp.StatusCode, err)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 || tr.Error != "" {
		return nil, fmt.Errorf("oauth token error (status %d): %s", resp.StatusCode, tr.Error)
	}

	var expiry time.Time
	if tr.ExpiresIn > 0 {
		expiry = s.now().Add(time.Duration(tr.ExpiresIn) * time.Second)
	}
	return &Token{
		AccessToken:  tr.AccessToken,
		RefreshToken: tr.RefreshToken,
		TokenType:    tr.TokenType,
		Expiry:       expiry,
	}, nil
}

func (s *Service) loadClientConfig(ctx context.Context) (*ClientConfig, error) {
	raw, err := s.loadDecrypted(ctx, secretKeyClientConfig)
	if err != nil {
		if strings.Contains(err.Error(), "not found") {
			return nil, ErrNoClientConfig
		}
		return nil, err
	}
	var cfg ClientConfig
	if err := json.Unmarshal(raw, &cfg); err != nil {
		return nil, err
	}
	return &cfg, nil
}

func (s *Service) saveTokenLocked(ctx context.Context, tok *Token) error {
	raw, err := json.Marshal(tok)
	if err != nil {
		return err
	}
	return s.saveEncrypted(ctx, secretKeyToken, raw)
}

func (s *Service) loadTokenLocked(ctx context.Context) (*Token, error) {
	raw, err := s.loadDecrypted(ctx, secretKeyToken)
	if err != nil {
		if strings.Contains(err.Error(), "not found") {
			return nil, ErrNotSignedIn
		}
		return nil, err
	}
	var tok Token
	if err := json.Unmarshal(raw, &tok); err != nil {
		return nil, err
	}
	return &tok, nil
}

func (s *Service) saveAccountLocked(ctx context.Context, acct *Account) error {
	raw, err := json.Marshal(acct)
	if err != nil {
		return err
	}
	return s.saveEncrypted(ctx, secretKeyAccount, raw)
}

func (s *Service) saveEncrypted(ctx context.Context, key string, plaintext []byte) error {
	ct, err := s.protector.Protect(plaintext)
	if err != nil {
		return err
	}
	return s.store.SaveSecret(ctx, key, ct)
}

func (s *Service) loadDecrypted(ctx context.Context, key string) ([]byte, error) {
	ct, err := s.store.GetSecret(ctx, key)
	if err != nil {
		return nil, err
	}
	return s.protector.Unprotect(ct)
}
