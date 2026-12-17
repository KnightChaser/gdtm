// Package platform provides Windows-specific DPAPI secret protection, paths, and single-instance guards.
package platform

import "errors"

var (
	// ErrAlreadyRunning is returned when another instance already holds the named guard.
	ErrAlreadyRunning = errors.New("another instance is already running")
	// ErrUnsupportedPlatform is returned when a Windows-only primitive is called on another OS.
	ErrUnsupportedPlatform = errors.New("operation unsupported on this platform")
	// ErrEmptyInput is returned when a secret protection call receives empty input.
	ErrEmptyInput = errors.New("input must not be empty")
)

// SecretProtector encrypts and decrypts sensitive local data (e.g. via Windows DPAPI).
type SecretProtector interface {
	Protect(plaintext []byte) ([]byte, error)
	Unprotect(ciphertext []byte) ([]byte, error)
}

// InstanceGuard ensures exclusive application or worker ownership.
type InstanceGuard interface {
	Release() error
}
