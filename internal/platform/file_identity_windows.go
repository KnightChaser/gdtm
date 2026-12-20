//go:build windows

package platform

import (
	"errors"
	"fmt"
	"os"
	"unsafe"

	"golang.org/x/sys/windows"
)

// ErrIdentityMismatch indicates a file's stable OS identity does not match expected ownership
// or cannot be verified safely (e.g. reparse point, directory, or multiple hard links).
var ErrIdentityMismatch = errors.New("file identity mismatch or unverified ownership")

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
