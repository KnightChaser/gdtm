//go:build !windows

package platform

import (
	"errors"
	"fmt"
	"os"
)

// ErrIdentityMismatch indicates a file's stable OS identity does not match expected ownership
// or cannot be verified safely.
var ErrIdentityMismatch = errors.New("file identity mismatch or unverified ownership")

// TargetIdentity captures backend-owned stable identity and modification evidence
// for an existing regular file at a download destination.
type TargetIdentity struct {
	CanonicalPath string
	StableID      string
	Size          int64
	ModTimeUnix   int64
}

// CaptureTargetIdentity is unsupported on non-Windows targets and fails closed.
func CaptureTargetIdentity(_ string) (TargetIdentity, error) {
	return TargetIdentity{}, ErrIdentityMismatch
}

// FinalizePartFileConditional uses moveExclusive when approved is nil, and refuses
// conditional replacement on non-Windows targets where handle-bound identity checks are unsupported.
func FinalizePartFileConditional(partPath, targetPath, _ string, approved *TargetIdentity) error {
	if approved != nil {
		return ErrIdentityMismatch
	}
	err := moveExclusive(partPath, targetPath)
	if errors.Is(err, os.ErrExist) {
		return fmt.Errorf("%w: %s", ErrTargetExists, targetPath)
	}
	return err
}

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
