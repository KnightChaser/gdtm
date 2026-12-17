//go:build windows

package platform

import (
	"bytes"
	"errors"
	"fmt"
	"testing"
	"time"
)

func TestDPAPIRoundTrip(t *testing.T) {
	protector := NewDPAPIProtector()
	plaintext := []byte("https://www.googleapis.com/upload/drive/v3/files?uploadType=resumable&upload_id=secret-123")

	ciphertext, err := protector.Protect(plaintext)
	if err != nil {
		t.Fatalf("Protect() error = %v", err)
	}
	if bytes.Equal(ciphertext, plaintext) {
		t.Fatal("ciphertext must not equal plaintext")
	}

	decrypted, err := protector.Unprotect(ciphertext)
	if err != nil {
		t.Fatalf("Unprotect() error = %v", err)
	}
	if !bytes.Equal(decrypted, plaintext) {
		t.Fatalf("Unprotect() = %q, want %q", decrypted, plaintext)
	}

	// Tampered ciphertext must fail.
	tampered := append([]byte(nil), ciphertext...)
	tampered[len(tampered)-1] ^= 0xFF
	if _, err := protector.Unprotect(tampered); err == nil {
		t.Fatal("expected Unprotect() to fail on tampered ciphertext")
	}
}

func TestSingleInstanceGuard(t *testing.T) {
	mutexName := fmt.Sprintf("Local\\gdtm-test-%d", time.Now().UnixNano())

	g1, err := AcquireInstanceGuard(mutexName)
	if err != nil {
		t.Fatalf("first AcquireInstanceGuard() error = %v", err)
	}

	if _, err := AcquireInstanceGuard(mutexName); !errors.Is(err, ErrAlreadyRunning) {
		_ = g1.Release()
		t.Fatalf("second AcquireInstanceGuard() error = %v, want ErrAlreadyRunning", err)
	}

	if err := g1.Release(); err != nil {
		t.Fatalf("Release() error = %v", err)
	}

	g2, err := AcquireInstanceGuard(mutexName)
	if err != nil {
		t.Fatalf("re-acquire after Release() error = %v", err)
	}
	_ = g2.Release()
}

func TestAppDataDir(t *testing.T) {
	dir, err := AppDataDir()
	if err != nil {
		t.Fatalf("AppDataDir() error = %v", err)
	}
	if len(dir) == 0 || dir[len(dir)-len("gdtm"):] != "gdtm" {
		t.Fatalf("AppDataDir() = %q, want suffix %q", dir, "gdtm")
	}
}
