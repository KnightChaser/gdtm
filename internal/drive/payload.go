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

type RequestError struct {
	Kind       error
	StatusCode int
	RetryAfter time.Duration
}

func (e *RequestError) Error() string {
	return e.Kind.Error() + " (status " + strconv.Itoa(e.StatusCode) + ")"
}
func (e *RequestError) Unwrap() error { return e.Kind }

func responseError(resp *http.Response) error {
	e := &RequestError{StatusCode: resp.StatusCode, Kind: ErrRejected}
	switch {
	case resp.StatusCode == 401:
		e.Kind = ErrUnauthorized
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

func (c *Client) RefreshAccessToken(ctx context.Context) error {
	source, ok := c.TokenSource.(interface{ RefreshAccessToken(context.Context) error })
	if !ok || source.RefreshAccessToken(ctx) != nil {
		return ErrUnauthorized
	}
	return nil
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
