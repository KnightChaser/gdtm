package app

import (
	"os"
	"path/filepath"
	"testing"
)

func TestCheckDownloadConflict(t *testing.T) {
	a := NewApp()
	dir := t.TempDir()

	res, err := a.CheckDownloadConflict(dir, "photo.jpeg")
	if err != nil {
		t.Fatalf("CheckDownloadConflict(new) error = %v", err)
	}
	if res.Exists {
		t.Fatalf("expected Exists=false, got %+v", res)
	}

	if err := os.WriteFile(filepath.Join(dir, "photo.jpeg"), []byte("existing"), 0o600); err != nil {
		t.Fatalf("WriteFile() error = %v", err)
	}
	res, err = a.CheckDownloadConflict(dir, "photo.jpeg")
	if err != nil {
		t.Fatalf("CheckDownloadConflict(existing) error = %v", err)
	}
	if !res.Exists || res.SuggestedName != "photo (1).jpeg" {
		t.Fatalf("expected Exists=true and SuggestedName='photo (1).jpeg', got %+v", res)
	}
}
