package drive

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestParseRangeHeader(t *testing.T) {
	cases := []struct {
		hdr   string
		total int64
		want  int64
		err   bool
	}{
		{"", 1000, 0, false},
		{"bytes=0-0", 1000, 1, false},
		{"bytes=0-262143", 1000000, 262144, false},
		{"bytes=0-322122547199", 322122547200, 322122547200, false},
		{"bytes=10-20", 1000, 0, true},
		{"bytes=0-1000", 1000, 0, true},
		{"invalid", 1000, 0, true},
	}

	for _, tc := range cases {
		got, err := ParseRangeHeader(tc.hdr, tc.total)
		if tc.err && err == nil {
			t.Errorf("ParseRangeHeader(%q) expected error", tc.hdr)
		}
		if !tc.err && (err != nil || got != tc.want) {
			t.Errorf("ParseRangeHeader(%q) = (%d, %v), want (%d, nil)", tc.hdr, got, err, tc.want)
		}
	}
}

func TestUploadChunk308And404And300GiBHeaders(t *testing.T) {
	ctx := context.Background()
	var gotContentRange string

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotContentRange = r.Header.Get("Content-Range")
		switch r.URL.Path {
		case "/upload-308-empty":
			w.WriteHeader(http.StatusPermanentRedirect)
		case "/upload-308-partial":
			w.Header().Set("Range", "bytes=0-3")
			w.WriteHeader(http.StatusPermanentRedirect)
		case "/upload-expired":
			w.WriteHeader(http.StatusNotFound)
		default:
			w.WriteHeader(http.StatusOK)
		}
	}))
	defer srv.Close()

	client := NewClient(staticTokenSource("tok"))

	res, err := client.UploadChunk(ctx, srv.URL+"/upload-308-empty", bytes.NewReader([]byte("abcdefgh")), 0, 8, 16)
	if err != nil || res.Completed || res.ConfirmedBytes != 0 {
		t.Fatalf("308 empty Range = (%+v, %v)", res, err)
	}

	res, err = client.UploadChunk(ctx, srv.URL+"/upload-308-partial", bytes.NewReader([]byte("abcdefgh")), 0, 8, 322122547200)
	if err != nil || res.Completed || res.ConfirmedBytes != 4 {
		t.Fatalf("308 partial Range = (%+v, %v)", res, err)
	}
	if gotContentRange != "bytes 0-7/322122547200" {
		t.Fatalf("Content-Range = %q, want bytes 0-7/322122547200", gotContentRange)
	}

	_, err = client.ProbeUploadSession(ctx, srv.URL+"/upload-expired", 322122547200)
	if !errors.Is(err, ErrSessionExpired) {
		t.Fatalf("expected ErrSessionExpired, got %v", err)
	}
	if gotContentRange != "bytes */322122547200" {
		t.Fatalf("probe Content-Range = %q, want bytes */322122547200", gotContentRange)
	}
}

func TestAbortUploadSession(t *testing.T) {
	ctx := context.Background()
	var deleted bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodDelete {
			deleted = true
			w.WriteHeader(499)
			return
		}
		w.WriteHeader(http.StatusMethodNotAllowed)
	}))
	defer srv.Close()

	client := NewClient(staticTokenSource("tok"))
	if err := client.AbortUploadSession(ctx, srv.URL+"/session/1"); err != nil {
		t.Fatalf("AbortUploadSession() error = %v", err)
	}
	if !deleted {
		t.Fatal("expected DELETE request to session URI")
	}
}
