package drive

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestDownloadRangeValidation(t *testing.T) {
	ctx := context.Background()

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/files/ok":
			w.Header().Set("Content-Range", "bytes 4-7/10")
			w.WriteHeader(http.StatusPartialContent)
			_, _ = w.Write([]byte("4567"))
		case "/files/bad-range":
			w.Header().Set("Content-Range", "bytes 0-3/10")
			w.WriteHeader(http.StatusPartialContent)
			_, _ = w.Write([]byte("0123"))
		case "/files/full-200":
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte("0123456789"))
		case "/files/r416":
			w.WriteHeader(http.StatusRequestedRangeNotSatisfiable)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	client := NewClient(staticTokenSource("tok"))
	client.BaseURL = srv.URL

	var buf bytes.Buffer
	n, err := client.DownloadRange(ctx, "ok", 4, 7, 10, &buf)
	if err != nil || n != 4 || buf.String() != "4567" {
		t.Fatalf("valid 206 = (%d, %q, %v)", n, buf.String(), err)
	}

	buf.Reset()
	if _, err := client.DownloadRange(ctx, "bad-range", 4, 7, 10, &buf); !errors.Is(err, ErrInvalidRange) {
		t.Fatalf("expected ErrInvalidRange, got %v", err)
	}

	buf.Reset()
	if _, err := client.DownloadRange(ctx, "full-200", 4, 7, 10, &buf); !errors.Is(err, ErrUnexpectedFullResponse) {
		t.Fatalf("expected ErrUnexpectedFullResponse, got %v", err)
	}

	buf.Reset()
	if _, err := client.DownloadRange(ctx, "r416", 4, 7, 10, &buf); !errors.Is(err, ErrRangeNotSatisfiable) {
		t.Fatalf("expected ErrRangeNotSatisfiable, got %v", err)
	}
}
