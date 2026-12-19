package platform

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestValidateWindowsFileName(t *testing.T) {
	invalid := []string{
		"", ".", "..", "CON", "nul.txt", "COM1", "LPT9.log",
		"foo/bar", `foo\bar`, "bad:name", "bad*name", "trailing.", "trailing ",
		"ctrl\x01char",
	}
	for _, name := range invalid {
		if err := ValidateWindowsFileName(name); !errors.Is(err, ErrInvalidFileName) {
			t.Errorf("ValidateWindowsFileName(%q) = %v, want ErrInvalidFileName", name, err)
		}
	}

	valid := []string{"backup.img", "my file (2026).tar.zst", "한글파일.bin"}
	for _, name := range valid {
		if err := ValidateWindowsFileName(name); err != nil {
			t.Errorf("ValidateWindowsFileName(%q) = %v, want nil", name, err)
		}
	}
}

func TestFinalizePartFileNoOverwrite(t *testing.T) {
	dir := t.TempDir()
	part := filepath.Join(dir, "file.bin.j1.part")
	target := filepath.Join(dir, "file.bin")

	if err := os.WriteFile(part, []byte("new"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(target, []byte("existing"), 0o600); err != nil {
		t.Fatal(err)
	}

	if err := FinalizePartFile(part, target, false); !errors.Is(err, ErrTargetExists) {
		t.Fatalf("FinalizePartFile(allowReplace=false) = %v, want ErrTargetExists", err)
	}
}

func TestUniqueTargetPath(t *testing.T) {
	dir := t.TempDir()
	p, name, err := UniqueTargetPath(dir, "photo.jpeg")
	if err != nil || name != "photo.jpeg" || p == "" {
		t.Fatalf("expected unchanged photo.jpeg, got %q %q %v", p, name, err)
	}
	if err := os.WriteFile(p, []byte("x"), 0o600); err != nil {
		t.Fatalf("WriteFile() error = %v", err)
	}
	_, name2, err := UniqueTargetPath(dir, "photo.jpeg")
	if err != nil || name2 != "photo (1).jpeg" {
		t.Fatalf("expected photo (1).jpeg, got %q %v", name2, err)
	}
}
