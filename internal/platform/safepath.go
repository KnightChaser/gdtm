package platform

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

var (
	// ErrInvalidFileName is returned when a remote or local filename is unsafe on Windows.
	ErrInvalidFileName = errors.New("invalid or unsafe Windows filename")
	// ErrTargetExists is returned when a target file already exists and overwrite is not authorized.
	ErrTargetExists = errors.New("target file already exists")
	// ErrInsufficientDiskSpace is returned when the destination volume lacks free space for a download.
	ErrInsufficientDiskSpace = errors.New("insufficient disk space")
	// ErrFileTooLargeForFS is returned when a file exceeds the destination filesystem's max file size (e.g., 4 GiB on FAT32).
	ErrFileTooLargeForFS = errors.New("file too large for destination filesystem")
)

var reservedWindowsNames = map[string]bool{
	"CON": true, "PRN": true, "AUX": true, "NUL": true,
	"COM1": true, "COM2": true, "COM3": true, "COM4": true, "COM5": true,
	"COM6": true, "COM7": true, "COM8": true, "COM9": true,
	"LPT1": true, "LPT2": true, "LPT3": true, "LPT4": true, "LPT5": true,
	"LPT6": true, "LPT7": true, "LPT8": true, "LPT9": true,
}

// ValidateWindowsFileName rejects empty names, path separators, traversal, reserved device names,
// invalid characters, control characters, and trailing dots or spaces.
func ValidateWindowsFileName(name string) error {
	if name == "" || name == "." || name == ".." {
		return fmt.Errorf("%w: %q", ErrInvalidFileName, name)
	}
	if strings.HasSuffix(name, " ") || strings.HasSuffix(name, ".") {
		return fmt.Errorf("%w: trailing space or dot in %q", ErrInvalidFileName, name)
	}
	for _, r := range name {
		if r < 0x20 {
			return fmt.Errorf("%w: control character in %q", ErrInvalidFileName, name)
		}
		switch r {
		case '<', '>', ':', '"', '/', '\\', '|', '?', '*':
			return fmt.Errorf("%w: illegal character %q in %q", ErrInvalidFileName, r, name)
		}
	}
	base := name
	if dot := strings.IndexByte(base, '.'); dot >= 0 {
		base = base[:dot]
	}
	if reservedWindowsNames[strings.ToUpper(base)] {
		return fmt.Errorf("%w: reserved device name %q", ErrInvalidFileName, name)
	}
	return nil
}

// SafeTargetPath joins destDir and remoteName after validating remoteName and preventing traversal.
func SafeTargetPath(destDir, remoteName string) (string, error) {
	if destDir == "" {
		return "", errors.New("destination directory must not be empty")
	}
	if err := ValidateWindowsFileName(remoteName); err != nil {
		return "", err
	}
	absDir, err := filepath.Abs(destDir)
	if err != nil {
		return "", err
	}
	target := filepath.Join(absDir, remoteName)
	rel, err := filepath.Rel(absDir, target)
	if err != nil || rel == "." || strings.HasPrefix(rel, "..") {
		return "", fmt.Errorf("%w: path escapes destination directory", ErrInvalidFileName)
	}
	return target, nil
}

// UniqueTargetPath returns a non-conflicting target path and filename in destDir
// by appending " (1)", " (2)", ... before the file extension when needed.
func UniqueTargetPath(destDir, remoteName string) (string, string, error) {
	target, err := SafeTargetPath(destDir, remoteName)
	if err != nil {
		return "", "", err
	}
	if _, err := os.Stat(target); errors.Is(err, os.ErrNotExist) {
		return target, remoteName, nil
	}
	ext := filepath.Ext(remoteName)
	stem := strings.TrimSuffix(remoteName, ext)
	for i := 1; i < 10000; i++ {
		candidateName := fmt.Sprintf("%s (%d)%s", stem, i, ext)
		candidatePath, err := SafeTargetPath(destDir, candidateName)
		if err != nil {
			return "", "", err
		}
		if _, err := os.Stat(candidatePath); errors.Is(err, os.ErrNotExist) {
			return candidatePath, candidateName, nil
		}
	}
	return "", "", fmt.Errorf("%w: could not find unique filename for %q", ErrTargetExists, remoteName)
}

// PartFilePath returns a same-directory unique .part path for targetPath.
func PartFilePath(targetPath, jobID string) string {
	return fmt.Sprintf("%s.%s.part", targetPath, jobID)
}

// FinalizePartFile atomically renames partPath to targetPath, refusing to overwrite unless allowReplace is true.
func FinalizePartFile(partPath, targetPath string, allowReplace bool) error {
	if allowReplace {
		return os.Rename(partPath, targetPath)
	}
	err := moveExclusive(partPath, targetPath)
	if errors.Is(err, os.ErrExist) {
		return fmt.Errorf("%w: %s", ErrTargetExists, targetPath)
	}
	return err
}
