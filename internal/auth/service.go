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
	// ErrStaleSignIn is returned when account or OAuth config state changed before a login committed.
	ErrStaleSignIn = errors.New("stale sign-in result rejected: account state changed during login")
)

// SignInResult holds verified OAuth credentials fetched outside application locks,
// ready for atomic generation-checked acceptance.
type SignInResult struct {
	Token   *Token
	Account *Account
}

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

// BatchSecretStore optionally persists or deletes multiple secrets in one atomic transaction.
type BatchSecretStore interface {
	SaveSecrets(ctx context.Context, items map[string][]byte) error
	DeleteSecrets(ctx context.Context, keys ...string) error
}

type accountBindingKey struct{}

type accountBinding struct {
	accountID  string
	accountGen uint64
}

// WithAccountBinding attaches an expected account ID and account generation to ctx.
func WithAccountBinding(ctx context.Context, accountID string, accountGen uint64) context.Context {
	return context.WithValue(ctx, accountBindingKey{}, accountBinding{accountID: accountID, accountGen: accountGen})
}

type refreshFlight struct {
	done       chan struct{}
	accountGen uint64
	tokenGen   uint64
	token      string
	newAcctGen uint64
	newTokGen  uint64
	err        error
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
	accountGen  uint64
	tokenGen    uint64
	cachedAcct  *Account
	flight      *refreshFlight
	closeCtx    context.Context
	closeCancel context.CancelFunc
	closed      bool
	refreshWG   sync.WaitGroup
}

// NewService creates a new OAuth Service backed by a SecretStore and SecretProtector.
func NewService(store SecretStore, protector platform.SecretProtector) *Service {
	closeCtx, closeCancel := context.WithCancel(context.Background())
	return &Service{
		store:       store,
		protector:   protector,
		httpClient:  &http.Client{Timeout: 30 * time.Second},
		now:         time.Now,
		accountGen:  1,
		tokenGen:    1,
		closeCtx:    closeCtx,
		closeCancel: closeCancel,
	}
}

// Close cancels any detached in-flight token refresh and waits for it to exit
// before the underlying secret store is closed.
func (s *Service) Close() {
	if s == nil {
		return
	}
	s.mu.Lock()
	if !s.closed {
		s.closed = true
		if s.closeCancel != nil {
			s.closeCancel()
		}
	}
	s.mu.Unlock()
	s.refreshWG.Wait()
}

// AccountGeneration returns the monotonic credential generation for account isolation.
func (s *Service) AccountGeneration() uint64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.accountGen
}

// CaptureAccount returns the active account ID, its monotonic generation, and a context
// bound to that exact (accountID, accountGen) snapshot in one synchronized lock acquisition.
func (s *Service) CaptureAccount(ctx context.Context) (*Account, uint64, context.Context, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	acct, err := s.loadAccountLocked(ctx)
	if err != nil {
		return nil, 0, nil, err
	}
	gen := s.accountGen
	cp := *acct
	return &cp, gen, WithAccountBinding(ctx, cp.ID, gen), nil
}

// ValidateAccountGeneration verifies that the active account and monotonic generation
// still match the snapshot captured before preflight. Even an A -> B -> A switch fails
// because accountGen has advanced.
func (s *Service) ValidateAccountGeneration(ctx context.Context, expectedAccountID string, expectedGen uint64) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if expectedGen != 0 && s.accountGen != expectedGen {
		return fmt.Errorf("%w: credential generation changed", ErrAccountMismatch)
	}
	acct, err := s.loadAccountLocked(ctx)
	if err != nil {
		return err
	}
	if acct.ID != expectedAccountID {
		return fmt.Errorf("%w: active=%s job=%s", ErrAccountMismatch, acct.ID, expectedAccountID)
	}
	return nil
}

// BindAccount verifies expectedAccountID against the active account and returns a context
// bound to both the account ID and current account generation in one synchronized check.
func (s *Service) BindAccount(ctx context.Context, expectedAccountID string) (context.Context, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	acct, err := s.loadAccountLocked(ctx)
	if err != nil {
		return nil, err
	}
	if acct.ID != expectedAccountID {
		return nil, fmt.Errorf("%w: active=%s job=%s", ErrAccountMismatch, acct.ID, expectedAccountID)
	}
	return WithAccountBinding(ctx, acct.ID, s.accountGen), nil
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
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.saveEncrypted(ctx, secretKeyClientConfig, encoded); err != nil {
		return nil, err
	}
	s.accountGen++
	return cfg, nil
}

// SignIn runs the Authorization Code + PKCE S256 loopback flow on 127.0.0.1:0.
func (s *Service) SignIn(ctx context.Context, openBrowser BrowserOpener, userFetcher UserInfoFetcher) (*Account, error) {
	return s.SignInWithGuard(ctx, openBrowser, userFetcher, nil)
}

// SignInWithGuard runs the OAuth flow and invokes beforeCommit (if non-nil) immediately
// before atomically publishing the encrypted token and account.
// Lock ordering: callers holding an outer admission guard (such as App.controlMu) must
// never hold it across Authenticate; only PublishCredentialsIfGeneration acquires Service.mu.
func (s *Service) SignInWithGuard(ctx context.Context, openBrowser BrowserOpener, userFetcher UserInfoFetcher, beforeCommit func() error) (*Account, error) {
	expectedGen := s.AccountGeneration()
	res, err := s.Authenticate(ctx, openBrowser, userFetcher)
	if err != nil {
		return nil, err
	}
	if beforeCommit != nil {
		if err := beforeCommit(); err != nil {
			return nil, err
		}
	}
	return s.PublishCredentialsIfGeneration(ctx, expectedGen, res.Token, res.Account)
}

// Authenticate runs the loopback PKCE OAuth flow, token exchange, and remote identity
// retrieval without holding Service.mu or any application lock.
func (s *Service) Authenticate(ctx context.Context, openBrowser BrowserOpener, userFetcher UserInfoFetcher) (*SignInResult, error) {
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

	return &SignInResult{Token: tok, Account: acct}, nil
}

// PublishCredentials atomically persists an encrypted token and account pair and advances accountGen.
func (s *Service) PublishCredentials(ctx context.Context, tok *Token, acct *Account) (*Account, error) {
	return s.PublishCredentialsIfGeneration(ctx, 0, tok, acct)
}

// PublishCredentialsIfGeneration atomically verifies expectedGen (when non-zero),
// persists the encrypted token/account pair in one transaction under Service.mu,
// and advances accountGen/tokenGen and cache only on success.
func (s *Service) PublishCredentialsIfGeneration(ctx context.Context, expectedGen uint64, tok *Token, acct *Account) (*Account, error) {
	if tok == nil || acct == nil || acct.ID == "" {
		return nil, errors.New("invalid credentials")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if expectedGen != 0 && s.accountGen != expectedGen {
		return nil, ErrStaleSignIn
	}
	if err := s.saveCredentialsLocked(ctx, tok, acct); err != nil {
		return nil, err
	}
	s.accountGen++
	s.tokenGen++
	s.flight = nil
	cp := *acct
	s.cachedAcct = &cp
	return &cp, nil
}

// AccessToken returns a valid access token, refreshing it if expired through the shared coordinator.
func (s *Service) AccessToken(ctx context.Context) (string, error) {
	tok, _, _, err := s.AccessTokenWithGeneration(ctx)
	return tok, err
}

// AccessTokenWithGeneration returns a valid access token together with its opaque
// (accountGen, tokenGen) pair, coordinating expiry refreshes through the shared flight.
func (s *Service) AccessTokenWithGeneration(ctx context.Context) (string, uint64, uint64, error) {
	s.mu.Lock()
	if err := s.checkBindingLocked(ctx); err != nil {
		s.mu.Unlock()
		return "", 0, 0, err
	}
	tok, err := s.loadTokenLocked(ctx)
	if err != nil {
		s.mu.Unlock()
		return "", 0, 0, err
	}
	if tok.Valid(s.now()) {
		acctGen, tokGen := s.accountGen, s.tokenGen
		s.mu.Unlock()
		return tok.AccessToken, acctGen, tokGen, nil
	}
	acctGen, tokGen := s.accountGen, s.tokenGen
	s.mu.Unlock()
	return s.coordinateRefresh(ctx, acctGen, tokGen, false)
}

// RefreshAccessToken replaces a locally valid token rejected by Drive,
// sharing a single in-flight refresh per token generation across concurrent callers.
func (s *Service) RefreshAccessToken(ctx context.Context) error {
	return s.RefreshGeneration(ctx, 0, 0)
}

// RefreshGeneration refreshes the active access token unless it has already rotated
// past rejectedTokGen, sharing a single coordinator with expiry refreshes.
func (s *Service) RefreshGeneration(ctx context.Context, rejectedAcctGen, rejectedTokGen uint64) error {
	_, _, _, err := s.coordinateRefresh(ctx, rejectedAcctGen, rejectedTokGen, true)
	return err
}

// RefreshIfStale refreshes the active access token unless it has already rotated past rejectedToken.
func (s *Service) RefreshIfStale(ctx context.Context, rejectedToken string) error {
	s.mu.Lock()
	if err := s.checkBindingLocked(ctx); err != nil {
		s.mu.Unlock()
		return err
	}
	if rejectedToken != "" {
		if tok, err := s.loadTokenLocked(ctx); err == nil && tok.AccessToken != "" && tok.AccessToken != rejectedToken {
			s.mu.Unlock()
			return nil
		}
	}
	acctGen, tokGen := s.accountGen, s.tokenGen
	s.mu.Unlock()
	return s.RefreshGeneration(ctx, acctGen, tokGen)
}

func (s *Service) coordinateRefresh(ctx context.Context, rejectedAcctGen, rejectedTokGen uint64, force bool) (string, uint64, uint64, error) {
	s.mu.Lock()
	if err := s.checkBindingLocked(ctx); err != nil {
		s.mu.Unlock()
		return "", 0, 0, err
	}
	if rejectedAcctGen != 0 && s.accountGen != rejectedAcctGen {
		s.mu.Unlock()
		return "", 0, 0, fmt.Errorf("%w: account changed before refresh", ErrAccountMismatch)
	}
	if rejectedTokGen != 0 && s.tokenGen != rejectedTokGen {
		// Token has already rotated past the rejected generation; reuse it without another refresh.
		tok, err := s.loadTokenLocked(ctx)
		if err != nil {
			s.mu.Unlock()
			return "", 0, 0, err
		}
		acctGen, tokGen := s.accountGen, s.tokenGen
		s.mu.Unlock()
		return tok.AccessToken, acctGen, tokGen, nil
	}
	tok, err := s.loadTokenLocked(ctx)
	if err != nil {
		s.mu.Unlock()
		return "", 0, 0, err
	}
	if !force && tok.Valid(s.now()) {
		acctGen, tokGen := s.accountGen, s.tokenGen
		s.mu.Unlock()
		return tok.AccessToken, acctGen, tokGen, nil
	}

	if f := s.flight; f != nil && f.accountGen == s.accountGen && f.tokenGen == s.tokenGen {
		s.mu.Unlock()
		select {
		case <-f.done:
			if f.err != nil {
				return "", 0, 0, f.err
			}
			return f.token, f.newAcctGen, f.newTokGen, nil
		case <-ctx.Done():
			return "", 0, 0, ctx.Err()
		}
	}

	if tok.RefreshToken == "" {
		s.mu.Unlock()
		return "", 0, 0, ErrNotSignedIn
	}
	cfg, err := s.loadClientConfig(ctx)
	if err != nil {
		s.mu.Unlock()
		return "", 0, 0, err
	}
	if s.closed {
		s.mu.Unlock()
		return "", 0, 0, context.Canceled
	}
	startAcctGen := s.accountGen
	startTokGen := s.tokenGen
	refreshTok := tok.RefreshToken
	baseCtx := s.closeCtx
	if baseCtx == nil {
		baseCtx = context.Background()
	}
	f := &refreshFlight{
		done:       make(chan struct{}),
		accountGen: startAcctGen,
		tokenGen:   startTokGen,
	}
	s.flight = f
	s.refreshWG.Add(1)
	s.mu.Unlock()

	// Run the HTTP refresh in a service-scoped bounded context so cancelling one caller
	// (leader or follower) lets it exit immediately without aborting live joined callers,
	// while Service.Close() cancels and joins the goroutine before storage closes.
	go func() {
		defer s.refreshWG.Done()
		refreshCtx, cancel := context.WithTimeout(baseCtx, 30*time.Second)
		defer cancel()
		refreshed, rerr := s.refreshToken(refreshCtx, cfg, refreshTok)
		if rerr == nil && refreshed.RefreshToken == "" {
			refreshed.RefreshToken = refreshTok
		}

		s.mu.Lock()
		if s.flight == f {
			s.flight = nil
		}
		if s.closed {
			f.err = context.Canceled
		} else if rerr != nil {
			f.err = rerr
		} else if s.accountGen != startAcctGen {
			f.err = fmt.Errorf("%w: account changed during token refresh", ErrAccountMismatch)
		} else if s.tokenGen != startTokGen {
			// Already rotated by a newer operation; never overwrite newer credentials.
			if curTok, lerr := s.loadTokenLocked(refreshCtx); lerr == nil {
				f.token = curTok.AccessToken
				f.newAcctGen = s.accountGen
				f.newTokGen = s.tokenGen
			} else {
				f.err = lerr
			}
		} else if serr := s.saveTokenLocked(refreshCtx, refreshed); serr != nil {
			f.err = serr
		} else {
			s.tokenGen++
			f.token = refreshed.AccessToken
			f.newAcctGen = s.accountGen
			f.newTokGen = s.tokenGen
		}
		close(f.done)
		s.mu.Unlock()
	}()

	select {
	case <-f.done:
		if f.err != nil {
			return "", 0, 0, f.err
		}
		return f.token, f.newAcctGen, f.newTokGen, nil
	case <-ctx.Done():
		return "", 0, 0, ctx.Err()
	}
}

func (s *Service) checkBindingLocked(ctx context.Context) error {
	bp, ok := ctx.Value(accountBindingKey{}).(accountBinding)
	if !ok {
		return nil
	}
	if bp.accountGen != 0 && s.accountGen != bp.accountGen {
		return fmt.Errorf("%w: credential generation changed", ErrAccountMismatch)
	}
	if s.cachedAcct != nil {
		if s.cachedAcct.ID != bp.accountID {
			return fmt.Errorf("%w: active=%s job=%s", ErrAccountMismatch, s.cachedAcct.ID, bp.accountID)
		}
		return nil
	}
	acct, err := s.loadAccountLocked(ctx)
	if err != nil {
		return err
	}
	if acct.ID != bp.accountID {
		return fmt.Errorf("%w: active=%s job=%s", ErrAccountMismatch, acct.ID, bp.accountID)
	}
	return nil
}

// CurrentAccount returns the currently bound Google Drive account.
func (s *Service) CurrentAccount(ctx context.Context) (*Account, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.loadAccountLocked(ctx)
}

func (s *Service) loadAccountLocked(ctx context.Context) (*Account, error) {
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
	cp := acct
	s.cachedAcct = &cp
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

// Disconnect removes stored tokens and account identity atomically while preserving job checkpoints.
func (s *Service) Disconnect(ctx context.Context) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	if batch, ok := s.store.(BatchSecretStore); ok {
		if err := batch.DeleteSecrets(ctx, secretKeyToken, secretKeyAccount); err != nil {
			return err
		}
	} else {
		if err := s.store.DeleteSecret(ctx, secretKeyToken); err != nil {
			return err
		}
		if err := s.store.DeleteSecret(ctx, secretKeyAccount); err != nil {
			return err
		}
	}
	s.accountGen++
	s.tokenGen++
	s.flight = nil
	s.cachedAcct = nil
	return nil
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

func (s *Service) saveCredentialsLocked(ctx context.Context, tok *Token, acct *Account) error {
	tokRaw, err := json.Marshal(tok)
	if err != nil {
		return err
	}
	acctRaw, err := json.Marshal(acct)
	if err != nil {
		return err
	}
	tokCT, err := s.protector.Protect(tokRaw)
	if err != nil {
		return err
	}
	acctCT, err := s.protector.Protect(acctRaw)
	if err != nil {
		return err
	}
	if batch, ok := s.store.(BatchSecretStore); ok {
		return batch.SaveSecrets(ctx, map[string][]byte{
			secretKeyToken:   tokCT,
			secretKeyAccount: acctCT,
		})
	}
	prevTok, prevErr := s.store.GetSecret(ctx, secretKeyToken)
	if err := s.store.SaveSecret(ctx, secretKeyToken, tokCT); err != nil {
		return err
	}
	if err := s.store.SaveSecret(ctx, secretKeyAccount, acctCT); err != nil {
		if prevErr == nil {
			_ = s.store.SaveSecret(ctx, secretKeyToken, prevTok)
		} else {
			_ = s.store.DeleteSecret(ctx, secretKeyToken)
		}
		return err
	}
	return nil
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
