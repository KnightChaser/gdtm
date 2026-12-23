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

// DisplacedBackup is unsupported on non-Windows targets.
type DisplacedBackup struct {
	BackupPath string
	StableID   string
}

func (b *DisplacedBackup) Close()                              {}
func (b *DisplacedBackup) RestoreExclusive(_ string) error     { return ErrIdentityMismatch }
func PlanReplaceBackupPath(_, _ string) (string, error)        { return "", ErrIdentityMismatch }
func DisplaceApprovedTarget(_, _ string, _ *TargetIdentity) (*DisplacedBackup, error) {
	return nil, ErrIdentityMismatch
}
func RestoreBackupExclusive(_, _, _ string) error { return ErrIdentityMismatch }

// ProtectedPart on non-Windows targets holds an open read-only file descriptor;
// POSIX lacks Windows' mandatory share-mode locks against concurrent writers.
type ProtectedPart struct {
	file         *os.File
	path         string
	expectedSize int64
}

func OpenProtectedPart(partPath, _ string, expectedSize int64) (*ProtectedPart, error) {
	info, err := os.Lstat(partPath)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() || info.Size() != expectedSize {
		return nil, ErrIdentityMismatch
	}
	f, err := os.Open(partPath)
	if err != nil {
		return nil, err
	}
	return &ProtectedPart{file: f, path: partPath, expectedSize: expectedSize}, nil
}

func (p *ProtectedPart) Reader() *os.File {
	if p == nil {
		return nil
	}
	return p.file
}

func (p *ProtectedPart) Verify() error {
	if p == nil || p.file == nil {
		return ErrIdentityMismatch
	}
	info, err := p.file.Stat()
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() || info.Size() != p.expectedSize {
		return ErrIdentityMismatch
	}
	return nil
}

func (p *ProtectedPart) PublishExclusive(targetPath string) error {
	if err := p.Verify(); err != nil {
		return err
	}
	_ = p.Close()
	return PublishPartExclusive(p.path, targetPath, "")
}

func (p *ProtectedPart) Close() error {
	if p == nil || p.file == nil {
		return nil
	}
	f := p.file
	p.file = nil
	return f.Close()
}

// PublishPartExclusive moves partPath to targetPath using atomic no-overwrite semantics.
func PublishPartExclusive(partPath, targetPath, _ string) error {
	err := moveExclusive(partPath, targetPath)
	if errors.Is(err, os.ErrExist) {
		return fmt.Errorf("%w: %s", ErrTargetExists, targetPath)
	}
	return err
}

// FinalizePartFileConditional uses moveExclusive when approved is nil, and refuses
// conditional replacement on non-Windows targets where handle-bound identity checks are unsupported.
func FinalizePartFileConditional(partPath, targetPath, expectedPartID string, approved *TargetIdentity) error {
	if approved != nil {
		return ErrIdentityMismatch
	}
	return PublishPartExclusive(partPath, targetPath, expectedPartID)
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

// DeleteVerifiedBackup refuses automatic backup disposal on non-Windows targets where
// handle-bound share-mode locking and volume/file-ID verification are unavailable.
func DeleteVerifiedBackup(_, _ string, _, _ int64) error {
	return ErrIdentityMismatch
}
