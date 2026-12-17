package integrity

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestVerifyContentAndHashFile(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "sample.bin")
	if err := os.WriteFile(p, []byte("hello-gdtm"), 0o600); err != nil {
		t.Fatal(err)
	}

	v := NewStreamingVerifier()
	s256, m5, err := v.HashFile(context.Background(), p)
	if err != nil {
		t.Fatalf("HashFile() error = %v", err)
	}

	out, err := VerifyContent(s256, m5, s256, "")
	if err != nil || out.Level != "sha256" || out.Result != "matched" {
		t.Fatalf("SHA-256 verify = (%+v, %v)", out, err)
	}

	out, err = VerifyContent(s256, m5, "", m5)
	if err != nil || out.Level != "md5" || out.Result != "matched" {
		t.Fatalf("MD5 verify = (%+v, %v)", out, err)
	}

	out, err = VerifyContent(s256, m5, "", "")
	if err != nil || out.Level != "size_only" {
		t.Fatalf("size-only verify = (%+v, %v)", out, err)
	}

	if _, err := VerifyContent(s256, m5, "0000", ""); !errors.Is(err, ErrChecksumMismatch) {
		t.Fatalf("expected ErrChecksumMismatch, got %v", err)
	}
}

func TestRedactSecrets(t *testing.T) {
	raw := "Authorization: Bearer ya29.secret-tok upload_id=abc123 https://www.googleapis.com/upload/drive/v3/files?uploadType=resumable&upload_id=xyz"
	redacted := Redact(raw)
	if strings.Contains(redacted, "ya29.secret-tok") || strings.Contains(redacted, "abc123") || strings.Contains(redacted, "xyz") {
		t.Fatalf("Redact() leaked secret: %s", redacted)
	}
}
