package platform

import (
	"errors"
	"testing"
)

func TestCheckDestinationSpaceAllowsSmallAndZeroFiles(t *testing.T) {
	dir := t.TempDir()
	if err := CheckDestinationSpace(dir, 0); err != nil {
		t.Fatalf("expected nil for 0 bytes, got %v", err)
	}
	if err := CheckDestinationSpace(dir, 1024); err != nil {
		t.Fatalf("expected nil for 1024 bytes, got %v", err)
	}
}

func TestCheckDestinationSpaceRejectsExcessiveSize(t *testing.T) {
	dir := t.TempDir()
	const oneExabyte = int64(1) << 60
	err := CheckDestinationSpace(dir, oneExabyte)
	if err == nil {
		t.Fatal("expected error for 1 EiB download, got nil")
	}
	if !errors.Is(err, ErrInsufficientDiskSpace) && !errors.Is(err, ErrFileTooLargeForFS) {
		t.Fatalf("expected ErrInsufficientDiskSpace or ErrFileTooLargeForFS, got %v", err)
	}
}
