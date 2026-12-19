package drive

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestRenameFileAndTrashFile(t *testing.T) {
	var lastMethod string
	var lastPath string
	var lastBody string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer test-tok" {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		lastMethod = r.Method
		lastPath = r.URL.Path
		b, _ := io.ReadAll(r.Body)
		lastBody = string(b)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"id":       "file-1",
			"name":     "renamed.txt",
			"mimeType": "text/plain",
			"size":     "123",
		})
	}))
	defer srv.Close()

	client := NewClient(staticTokenSource("test-tok"))
	client.BaseURL = srv.URL

	entry, err := client.RenameFile(context.Background(), "file-1", "  renamed.txt  ")
	if err != nil {
		t.Fatalf("RenameFile() error = %v", err)
	}
	if lastMethod != http.MethodPatch || lastPath != "/files/file-1" || lastBody != `{"name":"renamed.txt"}` {
		t.Fatalf("unexpected RenameFile request: %s %s %s", lastMethod, lastPath, lastBody)
	}
	if entry.Name != "renamed.txt" {
		t.Fatalf("entry.Name = %q, want renamed.txt", entry.Name)
	}

	if err := client.TrashFile(context.Background(), "file-1"); err != nil {
		t.Fatalf("TrashFile() error = %v", err)
	}
	if lastMethod != http.MethodPatch || lastPath != "/files/file-1" || lastBody != `{"trashed":true}` {
		t.Fatalf("unexpected TrashFile request: %s %s %s", lastMethod, lastPath, lastBody)
	}
}
