package drive

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestPayloadSteadyBeyondThirtySeconds(t *testing.T) {
	t.Parallel()
	testContinuousBody(t, time.Second, 30*time.Second, 32)
}

func TestPayloadScaledDeadlines(t *testing.T) {
	testContinuousBody(t, 40*time.Millisecond, 200*time.Millisecond, 9)
}

func testContinuousBody(t *testing.T, step, limit time.Duration, count int) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Range", fmt.Sprintf("bytes 0-%d/%d", count-1, count))
		w.WriteHeader(206)
		for i := 0; i < count; i++ {
			if i > 0 {
				select {
				case <-time.After(step):
				case <-r.Context().Done():
					return
				}
			}
			fmt.Fprint(w, "x")
			w.(http.Flusher).Flush()
		}
	}))
	defer srv.Close()
	c := NewClient(staticTokenSource("test"))
	c.BaseURL = srv.URL
	c.HTTPClient.Timeout = limit
	ctx, cancel := context.WithTimeout(context.Background(), limit+10*time.Second)
	defer cancel()
	start := time.Now()
	n, err := c.DownloadRange(ctx, "f", 0, int64(count-1), int64(count), io.Discard)
	if err != nil || n != int64(count) || time.Since(start) <= limit {
		t.Fatalf("steady body stopped after %s: %d of %d bytes", time.Since(start), n, count)
	}
}

func TestPayloadStallAndRedaction(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.Copy(io.Discard, r.Body)
		if r.URL.Query().Has("fail") {
			http.Error(w, "private-marker", 503)
			return
		}
		w.WriteHeader(200)
		w.(http.Flusher).Flush()
		select {
		case <-r.Context().Done():
		case <-time.After(3 * time.Second):
			t.Error("transport remained active")
		}
	}))
	defer srv.Close()
	c := NewClient(staticTokenSource("test"))
	c.HTTPClient.Timeout = 150 * time.Millisecond
	for _, suffix := range []string{"", "?fail=yes"} {
		start := time.Now()
		_, err := c.UploadChunk(context.Background(), srv.URL+"/private-marker"+suffix, strings.NewReader("x"), 0, 1, 1)
		if err == nil || strings.Contains(err.Error(), "private-marker") || time.Since(start) > 2*time.Second {
			t.Error("expected bounded, sanitized PUT failure")
		}
	}
	_, err := c.ProbeUploadSession(context.Background(), ":private-marker", 5)
	if err == nil || strings.Contains(err.Error(), "private-marker") {
		t.Error("invalid session leaked")
	}
}

func TestPayloadRangeValidation(t *testing.T) {
	for _, value := range []string{"bytes=0-+2", "bytes=+0-2", "bytes=0-9223372036854775807"} {
		if _, err := ParseRangeHeader(value, 0); !errors.Is(err, ErrInvalidRange) {
			t.Errorf("accepted %s", value)
		}
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Range", "bytes=0-7")
		w.WriteHeader(308)
	}))
	defer srv.Close()
	c := NewClient(staticTokenSource("test"))
	_, err := c.UploadChunk(context.Background(), srv.URL, strings.NewReader("abcd"), 0, 4, 12)
	if !errors.Is(err, ErrInvalidRange) {
		t.Error("accepted acknowledgement beyond request")
	}
}

func TestDownloadStallCancelsBody(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Range", "bytes 0-2/3")
		w.WriteHeader(206)
		fmt.Fprint(w, "a")
		w.(http.Flusher).Flush()
		select {
		case <-r.Context().Done():
		case <-time.After(3 * time.Second):
			t.Error("download remained active")
		}
	}))
	defer srv.Close()
	c := NewClient(staticTokenSource("test"))
	c.BaseURL = srv.URL
	c.HTTPClient.Timeout = 150 * time.Millisecond
	n, err := c.DownloadRange(context.Background(), "f", 0, 2, 3, io.Discard)
	if n != 1 || !errors.Is(err, ErrTransient) {
		t.Fatalf("stalled response must be retryable, n=%d err=%v", n, err)
	}
}

type pacedReader struct{ remaining int }

func (r *pacedReader) Read(p []byte) (int, error) {
	if r.remaining == 0 {
		return 0, io.EOF
	}
	time.Sleep(40 * time.Millisecond)
	p[0] = 'x'
	r.remaining--
	return 1, nil
}

func TestUploadScaledIdleTimeout(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil || string(body) != "xxxxxxxxx" {
			t.Errorf("upload interrupted, body=%q err=%v", body, err)
		}
		fmt.Fprint(w, `{"id":"f","size":"9"}`)
	}))
	defer srv.Close()
	c := NewClient(staticTokenSource("test"))
	c.HTTPClient.Timeout = 200 * time.Millisecond
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	result, err := c.UploadChunk(ctx, srv.URL, &pacedReader{remaining: 9}, 0, 9, 9)
	if err != nil || !result.Completed || result.ConfirmedBytes != 9 {
		t.Fatalf("continuous PUT failed, result=%+v err=%v", result, err)
	}
}

func TestResponseErrorRetryAfterAnd403Reasons(t *testing.T) {
	makeResp := func(status int, retryAfter, body string) *http.Response {
		h := http.Header{}
		if retryAfter != "" {
			h.Set("Retry-After", retryAfter)
		}
		return &http.Response{
			StatusCode: status,
			Header:     h,
			Body:       io.NopCloser(strings.NewReader(body)),
		}
	}

	// Seconds Retry-After
	var reqErr *RequestError
	err := responseError(makeResp(429, "12", ""))
	if !errors.As(err, &reqErr) || !errors.Is(err, ErrRateLimit) || reqErr.RetryAfter != 12*time.Second {
		t.Fatalf("429 seconds: %v (%+v)", err, reqErr)
	}

	// Future HTTP-Date Retry-After
	future := time.Now().Add(30 * time.Second).UTC().Format(http.TimeFormat)
	err = responseError(makeResp(503, future, ""))
	if !errors.As(err, &reqErr) || !errors.Is(err, ErrTransient) || reqErr.RetryAfter <= 0 {
		t.Fatalf("503 future date: %v (%+v)", err, reqErr)
	}

	// Past HTTP-Date Retry-After ignored (<= 0)
	past := time.Now().Add(-30 * time.Second).UTC().Format(http.TimeFormat)
	err = responseError(makeResp(503, past, ""))
	if !errors.As(err, &reqErr) || reqErr.RetryAfter != 0 {
		t.Fatalf("503 past date: RetryAfter=%v, want 0", reqErr.RetryAfter)
	}

	// 403 reasons
	if err := responseError(makeResp(403, "", `{"error":{"errors":[{"reason":"rateLimitExceeded"}]}}`)); !errors.Is(err, ErrRateLimit) {
		t.Fatalf("403 rateLimitExceeded = %v", err)
	}
	if err := responseError(makeResp(403, "", `{"error":{"errors":[{"reason":"storageQuotaExceeded"}]}}`)); !errors.Is(err, ErrQuota) {
		t.Fatalf("403 storageQuotaExceeded = %v", err)
	}
	if err := responseError(makeResp(403, "", `{"error":{"errors":[{"reason":"insufficientPermissions"}]}}`)); !errors.Is(err, ErrPermission) {
		t.Fatalf("403 insufficientPermissions = %v", err)
	}
}
