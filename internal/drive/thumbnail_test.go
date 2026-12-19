package drive

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestFetchThumbnailSuccessAndUpgradesSize(t *testing.T) {
	var requestedPath string
	var srvURL string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer test-tok" {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		if strings.HasPrefix(r.URL.Path, "/files/") {
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"id":            "img-1",
				"name":          "photo.png",
				"mimeType":      "image/png",
				"size":          "1024",
				"hasThumbnail":  true,
				"thumbnailLink": srvURL + "/thumb/img-1=s220",
			})
			return
		}
		requestedPath = r.URL.Path
		w.Header().Set("Content-Type", "image/png; charset=binary")
		_, _ = w.Write([]byte("PNGDATA"))
	}))
	defer srv.Close()
	srvURL = srv.URL

	client := NewClient(staticTokenSource("test-tok"))
	client.BaseURL = srv.URL

	res, err := client.FetchThumbnail(context.Background(), "img-1")
	if err != nil {
		t.Fatalf("FetchThumbnail() error = %v", err)
	}
	if requestedPath != "/thumb/img-1=s1024" {
		t.Fatalf("requestedPath = %q, want /thumb/img-1=s1024", requestedPath)
	}
	if res.MimeType != "image/png" || !strings.HasPrefix(res.DataURL, "data:image/png;base64,") {
		t.Fatalf("unexpected ThumbnailResult: %+v", res)
	}
}

func TestFetchThumbnailRejectsDisallowedHostAndNonImage(t *testing.T) {
	var thumbURL string
	var contentType string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/files/") {
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"id":            "img-2",
				"name":          "bad.png",
				"mimeType":      "image/png",
				"size":          "100",
				"hasThumbnail":  true,
				"thumbnailLink": thumbURL,
			})
			return
		}
		w.Header().Set("Content-Type", contentType)
		_, _ = w.Write([]byte("<html>nope</html>"))
	}))
	defer srv.Close()

	client := NewClient(staticTokenSource("test-tok"))
	client.BaseURL = srv.URL

	thumbURL = "https://evil.example.com/thumb=s220"
	if _, err := client.FetchThumbnail(context.Background(), "img-2"); err == nil {
		t.Fatal("expected disallowed host error, got nil")
	}

	thumbURL = srv.URL + "/thumb/bad=s220"
	contentType = "text/html"
	if _, err := client.FetchThumbnail(context.Background(), "img-2"); err == nil {
		t.Fatal("expected non-image content-type error, got nil")
	}
}
