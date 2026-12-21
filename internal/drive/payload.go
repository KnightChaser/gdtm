package drive

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strconv"
	"time"
)

var (
	ErrTransient    = errors.New("Drive request interrupted")
	ErrRateLimit    = errors.New("Drive rate limit exceeded")
	ErrUnauthorized = errors.New("Drive authentication required")
	ErrPermission   = errors.New("Drive permission denied")
	ErrQuota        = errors.New("Drive quota exhausted")
	ErrNotFound     = errors.New("Drive file not found")
	ErrRejected     = errors.New("Drive request rejected")
)

type tokenGenKey struct{}

type tokenGenPair struct {
	accountGen uint64
	tokenGen   uint64
}

type RequestError struct {
	Kind       error
	StatusCode int
	RetryAfter time.Duration
	AccountGen uint64
	TokenGen   uint64
}

func (e *RequestError) Error() string {
	return e.Kind.Error() + " (status " + strconv.Itoa(e.StatusCode) + ")"
}
func (e *RequestError) Unwrap() error { return e.Kind }

func (c *Client) authorizeRequest(ctx context.Context, req *http.Request) (*http.Request, error) {
	var (
		tok     string
		acctGen uint64
		tokGen  uint64
		err     error
	)
	if genSrc, ok := c.TokenSource.(interface {
		AccessTokenWithGeneration(context.Context) (string, uint64, uint64, error)
	}); ok {
		tok, acctGen, tokGen, err = genSrc.AccessTokenWithGeneration(ctx)
	} else {
		tok, err = c.TokenSource.AccessToken(ctx)
	}
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+tok)
	if acctGen != 0 || tokGen != 0 {
		req = req.WithContext(context.WithValue(req.Context(), tokenGenKey{}, tokenGenPair{
			accountGen: acctGen,
			tokenGen:   tokGen,
		}))
	}
	return req, nil
}

func responseError(resp *http.Response) error {
	e := &RequestError{StatusCode: resp.StatusCode, Kind: ErrRejected}
	switch {
	case resp.StatusCode == 401:
		e.Kind = ErrUnauthorized
		if resp.Request != nil {
			if pair, ok := resp.Request.Context().Value(tokenGenKey{}).(tokenGenPair); ok {
				e.AccountGen = pair.accountGen
				e.TokenGen = pair.tokenGen
			}
		}
	case resp.StatusCode == 404:
		e.Kind = ErrNotFound
	case resp.StatusCode == 429:
		e.Kind = ErrRateLimit
	case resp.StatusCode == 408 || resp.StatusCode >= 500:
		e.Kind = ErrTransient
	case resp.StatusCode == 403:
		e.Kind = ErrPermission
		var detail struct {
			Error struct{ Errors []struct{ Reason string } }
		}
		if json.NewDecoder(io.LimitReader(resp.Body, 16384)).Decode(&detail) == nil {
			for _, d := range detail.Error.Errors {
				switch d.Reason {
				case "userRateLimitExceeded", "rateLimitExceeded":
					e.Kind = ErrRateLimit
				case "storageQuotaExceeded", "quotaExceeded", "dailyLimitExceeded", "downloadQuotaExceeded":
					e.Kind = ErrQuota
					return e
				}
			}
		}
	}
	hint := resp.Header.Get("Retry-After")
	if seconds, err := strconv.ParseUint(hint, 10, 64); err == nil {
		e.RetryAfter = time.Duration(min(seconds, 86400)) * time.Second
	} else if date, err := http.ParseTime(hint); err == nil {
		if d := time.Until(date); d > 0 {
			e.RetryAfter = min(d, 24*time.Hour)
		}
	}
	return e
}

func (c *Client) classifyResponseError(resp *http.Response) error {
	err := responseError(resp)
	if c != nil && c.OnRateLimit != nil && errors.Is(err, ErrRateLimit) {
		var re *RequestError
		var retryAfter time.Duration
		if errors.As(err, &re) {
			retryAfter = re.RetryAfter
		}
		c.OnRateLimit(retryAfter)
	}
	return err
}

func (c *Client) RefreshAccessToken(ctx context.Context) error {
	source, ok := c.TokenSource.(interface{ RefreshAccessToken(context.Context) error })
	if !ok || source.RefreshAccessToken(ctx) != nil {
		return ErrUnauthorized
	}
	return nil
}

// RefreshUnauthorized propagates the opaque (accountGen, tokenGen) pair from a 401
// RequestError into TokenSource.RefreshGeneration so delayed 401s for an already-rotated
// token never trigger a second redundant refresh.
func (c *Client) RefreshUnauthorized(ctx context.Context, err error) error {
	var reqErr *RequestError
	if errors.As(err, &reqErr) && (reqErr.AccountGen != 0 || reqErr.TokenGen != 0) {
		if genSrc, ok := c.TokenSource.(interface {
			RefreshGeneration(context.Context, uint64, uint64) error
		}); ok {
			if rerr := genSrc.RefreshGeneration(ctx, reqErr.AccountGen, reqErr.TokenGen); rerr != nil {
				if ctx.Err() != nil {
					return ctx.Err()
				}
				return ErrUnauthorized
			}
			return nil
		}
	}
	return c.RefreshAccessToken(ctx)
}

type watchedBody struct {
	io.ReadCloser
	progress   func()
	closeWatch func()
}

func (b watchedBody) Read(p []byte) (int, error) {
	n, err := b.ReadCloser.Read(p)
	if n > 0 {
		b.progress()
	}
	// Only translate transport read errors. Preserve local source and disk errors.
	if b.closeWatch != nil && err != nil && !errors.Is(err, io.EOF) {
		err = ErrTransient
	}
	return n, err
}
func (b watchedBody) Close() error {
	if b.closeWatch != nil {
		b.closeWatch()
	}
	return b.ReadCloser.Close()
}

// Metadata retains the total timeout. Payloads renew the idle budget on body I/O.
func (c *Client) payload(req *http.Request) (*http.Response, error) {
	op, cost := "payload_estimated", 2
	if req.Method == http.MethodDelete {
		op, cost = "abort", 1
	}
	if err := c.admitRequest(req.Context(), op, cost); err != nil {
		return nil, err
	}
	client := *c.HTTPClient
	idle := client.Timeout
	if idle <= 0 {
		idle = 30 * time.Second
	}
	client.Timeout = 0
	if req.Method != http.MethodGet {
		client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	}
	parent := req.Context()
	ctx, cancel := context.WithCancel(parent)
	req = req.WithContext(ctx)
	pulse := make(chan struct{}, 1)
	progress := func() {
		select {
		case pulse <- struct{}{}:
		default:
		}
	}
	go func() {
		timer := time.NewTimer(idle)
		defer timer.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-timer.C:
				cancel()
				return
			case <-pulse:
				timer.Reset(idle)
			}
		}
	}()
	if req.Body != nil && req.Body != http.NoBody {
		req.Body = watchedBody{ReadCloser: req.Body, progress: progress}
	}
	resp, err := client.Do(req)
	if err != nil {
		cancel()
		if parent.Err() != nil {
			return nil, parent.Err()
		}
		if errors.Is(err, ErrCrossHostRedirect) {
			return nil, ErrCrossHostRedirect
		}
		return nil, ErrTransient
	}
	resp.Body = watchedBody{ReadCloser: resp.Body, progress: progress, closeWatch: cancel}
	return resp, nil
}
