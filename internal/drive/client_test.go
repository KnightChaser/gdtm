package drive

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
)

type staticTokenSource string

func (s staticTokenSource) AccessToken(context.Context) (string, error) {
	return string(s), nil
}

func TestListChildrenPaginationAndClassification(t *testing.T) {
	ctx := context.Background()

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer test-tok" {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		if got := r.URL.Query().Get("pageSize"); got != "1000" {
			t.Errorf("pageSize = %q, want 1000", got)
		}
		w.Header().Set("Content-Type", "application/json")
		pageToken := r.URL.Query().Get("pageToken")
		if pageToken == "" {
			_ = json.NewEncoder(w).Encode(map[string]any{
				"nextPageToken": "page-2",
				"files": []map[string]any{
					{
						"id":       "fld-1",
						"name":     "Backups",
						"mimeType": FolderMimeType,
					},
					{
						"id":       "bin-1",
						"name":     "backup.img",
						"mimeType": "application/octet-stream",
						"size":     "322122547200",
						"capabilities": map[string]any{
							"canDownload": true,
						},
					},
				},
			})
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"files": []map[string]any{
				{
					"id":       "doc-1",
					"name":     "Notes",
					"mimeType": "application/vnd.google-apps.document",
				},
				{
					"id":       "sc-1",
					"name":     "Link",
					"mimeType": ShortcutMimeType,
				},
			},
		})
	}))
	defer srv.Close()

	client := NewClient(staticTokenSource("test-tok"))
	client.BaseURL = srv.URL

	p1, next, err := client.ListChildren(ctx, "parent'with\\quote", "")
	if err != nil {
		t.Fatalf("ListChildren(p1) error = %v", err)
	}
	if next != "page-2" || len(p1) != 2 {
		t.Fatalf("page 1: len=%d next=%q, want 2 and page-2", len(p1), next)
	}
	if !p1[0].IsFolder || p1[1].Size != 322122547200 || !p1[1].CanDownload {
		t.Fatalf("unexpected page 1 entries: %+v", p1)
	}

	p2, next2, err := client.ListChildren(ctx, "root", next)
	if err != nil {
		t.Fatalf("ListChildren(p2) error = %v", err)
	}
	if next2 != "" || len(p2) != 2 {
		t.Fatalf("page 2: len=%d next=%q, want 2 and empty", len(p2), next2)
	}
	if !p2[0].IsGoogleNative || p2[0].UnsupportedReason == "" {
		t.Fatalf("expected Google-native doc to be flagged unsupported: %+v", p2[0])
	}
	if !p2[1].IsShortcut || p2[1].UnsupportedReason == "" {
		t.Fatalf("expected shortcut to be flagged unsupported: %+v", p2[1])
	}
}

func TestGenerateIDCreateFolderAndAboutUser(t *testing.T) {
	ctx := context.Background()

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/files/generateIds"):
			_ = json.NewEncoder(w).Encode(map[string]any{"ids": []string{"pre-gen-id-1"}})
		case r.Method == http.MethodPost && r.URL.Path == "/files":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"id":       "fld-new",
				"name":     "NewFolder",
				"mimeType": FolderMimeType,
			})
		case r.Method == http.MethodGet && r.URL.Path == "/about":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"user": map[string]any{
					"permissionId": "perm-99",
					"emailAddress": "owner@example.com",
				},
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	client := NewClient(staticTokenSource("tok"))
	client.BaseURL = srv.URL

	id, err := client.GenerateID(ctx)
	if err != nil || id != "pre-gen-id-1" {
		t.Fatalf("GenerateID() = %q, %v", id, err)
	}

	fld, err := client.CreateFolder(ctx, "root", "NewFolder")
	if err != nil || fld.ID != "fld-new" || !fld.IsFolder {
		t.Fatalf("CreateFolder() = %+v, %v", fld, err)
	}

	acct, err := client.GetAboutUser(ctx)
	if err != nil || acct.ID != "perm-99" || acct.DisplayEmail != "owner@example.com" {
		t.Fatalf("GetAboutUser() = %+v, %v", acct, err)
	}
}

func TestCrossHostRedirectRefused(t *testing.T) {
	evil := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Fatal("evil host must never receive redirected request")
	}))
	defer evil.Close()

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, evil.URL, http.StatusFound)
	}))
	defer srv.Close()

	client := NewClient(staticTokenSource("secret-tok"))
	client.BaseURL = srv.URL

	_, err := client.GenerateID(context.Background())
	if !errors.Is(err, ErrCrossHostRedirect) {
		t.Fatalf("expected ErrCrossHostRedirect, got %v", err)
	}
}

func TestRealDriveSmoke(t *testing.T) {
	if os.Getenv("GDTM_REAL_DRIVE_SMOKE") != "1" {
		t.Skip("set GDTM_REAL_DRIVE_SMOKE=1 to run real Google Drive smoke test")
	}
	t.Log("Real Drive smoke test requires interactive OAuth token; wire via T08/T09 harness.")
}

func TestValidateFolderAncestorAndTrashedChecks(t *testing.T) {
	ctx := context.Background()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/files/ok-child":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"id": "ok-child", "name": "child", "mimeType": FolderMimeType, "trashed": false, "parents": []string{"ok-parent"},
			})
		case "/files/ok-parent":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"id": "ok-parent", "name": "parent", "mimeType": FolderMimeType, "trashed": false, "parents": []string{"root"},
			})
		case "/files/root":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"id": "root", "name": "My Drive", "mimeType": FolderMimeType, "trashed": false,
			})
		case "/files/trashed-direct":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"id": "trashed-direct", "name": "gone", "mimeType": FolderMimeType, "trashed": true,
			})
		case "/files/child-of-trashed":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"id": "child-of-trashed", "name": "sub", "mimeType": FolderMimeType, "trashed": false, "parents": []string{"trashed-direct"},
			})
		case "/files/not-a-folder":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"id": "not-a-folder", "name": "file.bin", "mimeType": "application/octet-stream", "trashed": false,
			})
		default:
			http.Error(w, `{"error":{"code":404,"message":"File not found"}}`, http.StatusNotFound)
		}
	}))
	defer srv.Close()

	client := NewClient(staticTokenSource("test-tok"))
	client.BaseURL = srv.URL

	if entry, err := client.ValidateFolder(ctx, "ok-child"); err != nil || entry == nil || entry.ID != "ok-child" {
		t.Fatalf("ValidateFolder(ok-child) = (%v, %v), want ok-child", entry, err)
	}
	if _, err := client.ValidateFolder(ctx, "trashed-direct"); !errors.Is(err, ErrInvalidDestination) {
		t.Fatalf("ValidateFolder(trashed-direct) = %v, want ErrInvalidDestination", err)
	}
	if _, err := client.ValidateFolder(ctx, "child-of-trashed"); !errors.Is(err, ErrInvalidDestination) {
		t.Fatalf("ValidateFolder(child-of-trashed) = %v, want ErrInvalidDestination", err)
	}
	if _, err := client.ValidateFolder(ctx, "not-a-folder"); !errors.Is(err, ErrInvalidDestination) {
		t.Fatalf("ValidateFolder(not-a-folder) = %v, want ErrInvalidDestination", err)
	}
	if _, err := client.ValidateFolder(ctx, "missing-id"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("ValidateFolder(missing-id) = %v, want ErrNotFound", err)
	}
}

func TestListChildrenParsesCapabilities(t *testing.T) {
	ctx := context.Background()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"files": []map[string]any{
				{
					"id":       "ro-fld",
					"name":     "ReadOnly",
					"mimeType": FolderMimeType,
					"capabilities": map[string]bool{
						"canDownload":    false,
						"canAddChildren": false,
						"canRename":      false,
						"canTrash":       false,
					},
				},
			},
		})
	}))
	defer srv.Close()

	client := NewClient(staticTokenSource("test-tok"))
	client.BaseURL = srv.URL
	entries, _, err := client.ListChildren(ctx, "root", "")
	if err != nil {
		t.Fatalf("ListChildren() = %v", err)
	}
	if len(entries) != 1 {
		t.Fatalf("len(entries) = %d, want 1", len(entries))
	}
	e := entries[0]
	if e.CanAddChildren == nil || *e.CanAddChildren || e.CanRename == nil || *e.CanRename || e.CanTrash == nil || *e.CanTrash {
		t.Fatalf("capabilities = (%v, %v, %v), want all false", e.CanAddChildren, e.CanRename, e.CanTrash)
	}
}
