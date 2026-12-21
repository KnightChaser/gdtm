//go:build windows

package platform

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"unsafe"

	"golang.org/x/sys/windows"
)

// ErrIdentityMismatch indicates a file's stable OS identity does not match expected ownership
// or cannot be verified safely (e.g. reparse point, directory, or multiple hard links).
var ErrIdentityMismatch = errors.New("file identity mismatch or unverified ownership")

// TargetIdentity captures backend-owned stable identity and modification evidence
// for an existing regular file at a download destination.
type TargetIdentity struct {
	CanonicalPath string
	StableID      string
	Size          int64
	ModTimeUnix   int64
}

func normalizeWinCanonical(path string) (string, error) {
	abs, err := filepath.Abs(path)
	if err != nil {
		return "", err
	}
	real, err := filepath.EvalSymlinks(abs)
	if err != nil {
		return "", err
	}
	return strings.ToLower(filepath.Clean(real)), nil
}

// CaptureTargetIdentity opens path without following reparse points and captures
// its canonical path, stable NTFS volume/file ID, size, and last-write timestamp.
// Returns os.ErrNotExist if absent, or ErrIdentityMismatch for directories,
// reparse points, hard-linked files (nlink != 1), or ambiguous aliases.
func CaptureTargetIdentity(path string) (TargetIdentity, error) {
	if path == "" {
		return TargetIdentity{}, ErrIdentityMismatch
	}
	ptr, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return TargetIdentity{}, err
	}
	h, err := windows.CreateFile(
		ptr,
		windows.FILE_READ_ATTRIBUTES,
		windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE,
		nil,
		windows.OPEN_EXISTING,
		windows.FILE_FLAG_OPEN_REPARSE_POINT,
		0,
	)
	if err != nil {
		if errors.Is(err, windows.ERROR_FILE_NOT_FOUND) || errors.Is(err, windows.ERROR_PATH_NOT_FOUND) {
			return TargetIdentity{}, os.ErrNotExist
		}
		return TargetIdentity{}, err
	}
	defer windows.CloseHandle(h)

	var info windows.ByHandleFileInformation
	if err := windows.GetFileInformationByHandle(h, &info); err != nil {
		return TargetIdentity{}, err
	}
	if info.FileAttributes&windows.FILE_ATTRIBUTE_DIRECTORY != 0 ||
		info.FileAttributes&windows.FILE_ATTRIBUTE_REPARSE_POINT != 0 ||
		info.NumberOfLinks != 1 {
		return TargetIdentity{}, ErrIdentityMismatch
	}
	canon, err := normalizeWinCanonical(path)
	if err != nil {
		return TargetIdentity{}, ErrIdentityMismatch
	}
	return TargetIdentity{
		CanonicalPath: canon,
		StableID:      fmt.Sprintf("win:%08x:%08x:%08x", info.VolumeSerialNumber, info.FileIndexHigh, info.FileIndexLow),
		Size:          (int64(info.FileSizeHigh) << 32) | int64(info.FileSizeLow),
		ModTimeUnix:   info.LastWriteTime.Nanoseconds(),
	}, nil
}

func renameHandleWindows(h windows.Handle, newPath string) error {
	utf16Path, err := windows.UTF16FromString(newPath)
	if err != nil {
		return err
	}
	nameChars := len(utf16Path) - 1 // exclude trailing NUL
	if nameChars <= 0 {
		return ErrInvalidFileName
	}
	nameBytes := nameChars * 2

	type fileRenameInfoPrefix struct {
		ReplaceIfExists bool
		RootDirectory   windows.Handle
		FileNameLength  uint32
		FileName        [1]uint16
	}
	nameOffset := int(unsafe.Offsetof(fileRenameInfoPrefix{}.FileName))
	bufLen := nameOffset + nameBytes
	if minLen := int(unsafe.Sizeof(fileRenameInfoPrefix{})); bufLen < minLen {
		bufLen = minLen
	}
	buf := make([]byte, bufLen)
	hdr := (*fileRenameInfoPrefix)(unsafe.Pointer(&buf[0]))
	hdr.ReplaceIfExists = false
	hdr.RootDirectory = 0
	hdr.FileNameLength = uint32(nameBytes)
	dst := unsafe.Slice((*uint16)(unsafe.Pointer(&buf[nameOffset])), nameChars)
	copy(dst, utf16Path[:nameChars])

	return windows.SetFileInformationByHandle(h, windows.FileRenameInfo, &buf[0], uint32(bufLen))
}

func randomBackupSuffix() string {
	var b [8]byte
	_, _ = rand.Read(b[:])
	return hex.EncodeToString(b[:])
}

// FinalizePartFileConditional publishes partPath to targetPath.
// When approved is nil, it uses moveExclusive (atomic no-overwrite).
// When approved is non-nil, it opens targetPath without write/delete sharing,
// verifies on that locked handle that the occupant's canonical path, stable NTFS ID,
// link count, size, and last-write time still match *approved, renames that exact
// handle to a same-directory backup, publishes partPath via atomic moveExclusive
// (so any concurrent third-party occupant at targetPath is never overwritten),
// and only deletes the backup handle after publication succeeds.
func FinalizePartFileConditional(partPath, targetPath, expectedPartID string, approved *TargetIdentity) error {
	if expectedPartID != "" {
		actualPartID, err := StablePathIdentity(partPath)
		if err != nil || actualPartID != expectedPartID {
			return ErrIdentityMismatch
		}
	}
	if approved == nil {
		err := moveExclusive(partPath, targetPath)
		if errors.Is(err, os.ErrExist) {
			return fmt.Errorf("%w: %s", ErrTargetExists, targetPath)
		}
		return err
	}
	if approved.StableID == "" || approved.CanonicalPath == "" {
		return ErrIdentityMismatch
	}
	canonTarget, err := normalizeWinCanonical(targetPath)
	if err != nil || canonTarget != approved.CanonicalPath {
		return ErrIdentityMismatch
	}

	targetPtr, err := windows.UTF16PtrFromString(targetPath)
	if err != nil {
		return err
	}
	// Omit FILE_SHARE_WRITE and FILE_SHARE_DELETE so no other process can modify,
	// delete, or swap the approved destination while we verify and move it aside.
	hTarget, err := windows.CreateFile(
		targetPtr,
		windows.DELETE|windows.FILE_READ_ATTRIBUTES,
		windows.FILE_SHARE_READ,
		nil,
		windows.OPEN_EXISTING,
		windows.FILE_FLAG_OPEN_REPARSE_POINT,
		0,
	)
	if err != nil {
		if errors.Is(err, windows.ERROR_FILE_NOT_FOUND) || errors.Is(err, windows.ERROR_PATH_NOT_FOUND) {
			return ErrIdentityMismatch
		}
		return err
	}
	defer windows.CloseHandle(hTarget)

	var info windows.ByHandleFileInformation
	if err := windows.GetFileInformationByHandle(hTarget, &info); err != nil {
		return err
	}
	if info.FileAttributes&windows.FILE_ATTRIBUTE_DIRECTORY != 0 ||
		info.FileAttributes&windows.FILE_ATTRIBUTE_REPARSE_POINT != 0 ||
		info.NumberOfLinks != 1 {
		return ErrIdentityMismatch
	}
	actualID := fmt.Sprintf("win:%08x:%08x:%08x", info.VolumeSerialNumber, info.FileIndexHigh, info.FileIndexLow)
	actualSize := (int64(info.FileSizeHigh) << 32) | int64(info.FileSizeLow)
	actualModTime := info.LastWriteTime.Nanoseconds()
	if actualID != approved.StableID || actualSize != approved.Size || actualModTime != approved.ModTimeUnix {
		return ErrIdentityMismatch
	}

	// Move the exact verified handle aside rather than deleting it first.
	backupPath := fmt.Sprintf("%s.gdtm-replace-%s.bak", targetPath, randomBackupSuffix())
	if err := renameHandleWindows(hTarget, backupPath); err != nil {
		return err
	}

	// Publish partPath using atomic exclusive move so any concurrent third-party
	// file created at targetPath after the handle rename is never overwritten.
	if err := moveExclusive(partPath, targetPath); err != nil {
		// Best-effort non-replacing restore of the original file if targetPath is still vacant.
		_ = renameHandleWindows(hTarget, targetPath)
		if errors.Is(err, os.ErrExist) {
			return fmt.Errorf("%w: %s", ErrTargetExists, targetPath)
		}
		return err
	}

	// Publication succeeded: now mark the displaced approved backup handle for deletion.
	disp := byte(1) // FILE_DISPOSITION_INFO { BOOLEAN DeleteFile = TRUE }
	_ = windows.SetFileInformationByHandle(hTarget, windows.FileDispositionInfo, &disp, uint32(unsafe.Sizeof(disp)))
	return nil
}

// StableFileIdentity returns a stable Windows NTFS volume+file-index identity for an open regular file handle.
func StableFileIdentity(f *os.File) (string, error) {
	if f == nil {
		return "", ErrIdentityMismatch
	}
	return stableHandleIdentity(windows.Handle(f.Fd()))
}

// StablePathIdentity opens path without following reparse points and returns its stable volume+file-index identity.
func StablePathIdentity(path string) (string, error) {
	ptr, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return "", err
	}
	h, err := windows.CreateFile(
		ptr,
		windows.FILE_READ_ATTRIBUTES,
		windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE,
		nil,
		windows.OPEN_EXISTING,
		windows.FILE_FLAG_OPEN_REPARSE_POINT,
		0,
	)
	if err != nil {
		if errors.Is(err, windows.ERROR_FILE_NOT_FOUND) || errors.Is(err, windows.ERROR_PATH_NOT_FOUND) {
			return "", os.ErrNotExist
		}
		return "", err
	}
	defer windows.CloseHandle(h)
	return stableHandleIdentity(h)
}

func stableHandleIdentity(h windows.Handle) (string, error) {
	var info windows.ByHandleFileInformation
	if err := windows.GetFileInformationByHandle(h, &info); err != nil {
		return "", err
	}
	if info.FileAttributes&windows.FILE_ATTRIBUTE_DIRECTORY != 0 ||
		info.FileAttributes&windows.FILE_ATTRIBUTE_REPARSE_POINT != 0 ||
		info.NumberOfLinks != 1 {
		return "", ErrIdentityMismatch
	}
	return fmt.Sprintf("win:%08x:%08x:%08x", info.VolumeSerialNumber, info.FileIndexHigh, info.FileIndexLow), nil
}

// DeleteOwnedFile opens path without following reparse points, verifies its handle-bound volume+file ID
// matches expectedID (and has link count 1), and marks that exact handle for deletion.
func DeleteOwnedFile(path, expectedID string) error {
	if expectedID == "" {
		return ErrIdentityMismatch
	}
	ptr, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return err
	}
	h, err := windows.CreateFile(
		ptr,
		windows.DELETE|windows.FILE_READ_ATTRIBUTES,
		windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE,
		nil,
		windows.OPEN_EXISTING,
		windows.FILE_FLAG_OPEN_REPARSE_POINT,
		0,
	)
	if err != nil {
		if errors.Is(err, windows.ERROR_FILE_NOT_FOUND) || errors.Is(err, windows.ERROR_PATH_NOT_FOUND) {
			return os.ErrNotExist
		}
		return err
	}
	defer windows.CloseHandle(h)

	actualID, err := stableHandleIdentity(h)
	if err != nil {
		return err
	}
	if actualID != expectedID {
		return ErrIdentityMismatch
	}

	disp := byte(1) // FILE_DISPOSITION_INFO { BOOLEAN DeleteFile = TRUE }
	if err := windows.SetFileInformationByHandle(h, windows.FileDispositionInfo, &disp, uint32(unsafe.Sizeof(disp))); err != nil {
		return err
	}
	return nil
}
