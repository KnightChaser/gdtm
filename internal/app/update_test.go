package app

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestIsNewerVersion(t *testing.T) {
	cases := []struct {
		current string
		latest  string
		want    bool
	}{
		{"1.0.0", "v1.1.0", true},
		{"1.0.0", "v1.0.0", false},
		{"1.1.0", "v1.0.0", false},
		{"1.0.0-rc1", "v1.0.0", true},
		{"1.0.0", "v1.0.0-rc1", false},
		{"bad", "v1.0.0", false},
	}
	for _, tc := range cases {
		if got := isNewerVersion(tc.current, tc.latest); got != tc.want {
			t.Errorf("isNewerVersion(%q, %q) = %v, want %v", tc.current, tc.latest, got, tc.want)
		}
	}
}

func TestCheckForUpdates(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/newer":
			_, _ = w.Write([]byte(`{"tag_name":"v1.1.0","html_url":"https://github.com/KnightChaser/gdtm/releases/tag/v1.1.0"}`))
		case "/same":
			_, _ = w.Write([]byte(`{"tag_name":"v1.0.0","html_url":"https://github.com/KnightChaser/gdtm/releases/tag/v1.0.0"}`))
		default:
			w.WriteHeader(http.StatusInternalServerError)
		}
	}))
	defer srv.Close()

	res, err := checkForUpdates(context.Background(), srv.Client(), srv.URL+"/newer", "1.0.0")
	if err != nil {
		t.Fatalf("checkForUpdates(newer) error = %v", err)
	}
	if !res.HasUpdate || res.LatestVersion != "1.1.0" {
		t.Fatalf("unexpected newer result: %+v", res)
	}

	res, err = checkForUpdates(context.Background(), srv.Client(), srv.URL+"/same", "1.0.0")
	if err != nil {
		t.Fatalf("checkForUpdates(same) error = %v", err)
	}
	if res.HasUpdate {
		t.Fatalf("expected HasUpdate=false, got %+v", res)
	}

	if _, err := checkForUpdates(context.Background(), srv.Client(), srv.URL+"/err", "1.0.0"); err == nil {
		t.Fatal("expected error for HTTP 500")
	}
}

func TestOpenExternalURLRejectsUntrustedHosts(t *testing.T) {
	a := NewApp()
	if err := a.OpenExternalURL("https://evil.example.com/phish"); err == nil {
		t.Fatal("expected error for untrusted host")
	}
	if err := a.OpenExternalURL(""); err == nil {
		t.Fatal("expected error for empty URL")
	}
}
