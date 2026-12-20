//go:build !windows

package platform

import (
	"errors"
	"os"
)

// ErrIdentityMismatch indicates a file's stable OS identity does not match expected ownership
// or cannot be verified safely.
var ErrIdentityMismatch = errors.New("file identity mismatch or unverified ownership")

// StableFileIdentity is unsupported on non-Windows targets.
func StableFileIdentity(_ *os.File) (string, error) {
	return "", ErrIdentityMismatch
}

// StablePathIdentity is unsupported on non-Windows targets.
func StablePathIdentity(_ string) (string, error) {
	return "", ErrIdentityMismatch
}

// DeleteOwnedFile refuses automatic deletion when handle-bound identity verification is unsupported.
func DeleteOwnedFile(_, _ string) error {
	return ErrIdentityMismatch
}
