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
	"sync/atomic"
	"time"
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
	bufLen := nameOffset + len(utf16Path)*2 // includes trailing NUL WCHAR
	if minLen := int(unsafe.Sizeof(fileRenameInfoPrefix{})); bufLen < minLen {
		bufLen = minLen
	}
	buf := make([]byte, bufLen)
	hdr := (*fileRenameInfoPrefix)(unsafe.Pointer(&buf[0]))
	hdr.ReplaceIfExists = false
	hdr.RootDirectory = 0
	hdr.FileNameLength = uint32(nameBytes)
	dst := unsafe.Slice((*uint16)(unsafe.Pointer(&buf[nameOffset])), len(utf16Path))
	copy(dst, utf16Path)

	return windows.SetFileInformationByHandle(h, windows.FileRenameInfo, &buf[0], uint32(bufLen))
}

func randomBackupSuffix() string {
	var b [8]byte
	_, _ = rand.Read(b[:])
	return hex.EncodeToString(b[:])
}

// PlanReplaceBackupPath generates a unique same-directory backup path that does not currently exist on disk.
func PlanReplaceBackupPath(targetPath, jobID string) (string, error) {
	for i := 0; i < 16; i++ {
		cand := fmt.Sprintf("%s.gdtm-replace-%s-%s.bak", targetPath, jobID, randomBackupSuffix())
		if _, err := os.Lstat(cand); errors.Is(err, os.ErrNotExist) {
			return cand, nil
		}
	}
	return "", fmt.Errorf("%w: could not allocate unique backup path", ErrTargetExists)
}

// DisplacedBackup holds an exclusive handle to an approved original destination A
// after it has been atomically moved to BackupPath, preventing concurrent tampering
// until publication completes or restores A.
type DisplacedBackup struct {
	handle     windows.Handle
	BackupPath string
	StableID   string
}

// Close releases the underlying Windows file handle without deleting the backup file.
func (b *DisplacedBackup) Close() {
	if b != nil && b.handle != 0 {
		_ = windows.CloseHandle(b.handle)
		b.handle = 0
	}
}

// RestoreExclusive moves the displaced handle back to targetPath without overwriting
// any existing occupant (ReplaceIfExists = false).
func (b *DisplacedBackup) RestoreExclusive(targetPath string) error {
	if b == nil || b.handle == 0 {
		return ErrIdentityMismatch
	}
	return renameHandleWindows(b.handle, targetPath)
}

// DisplaceApprovedTarget opens targetPath without write/delete sharing, verifies on that
// locked handle that canonical path, stable NTFS ID, link count, size, and last-write time
// match *approved, and atomically moves that exact handle to backupPath (ReplaceIfExists=false).
func DisplaceApprovedTarget(targetPath, backupPath string, approved *TargetIdentity) (*DisplacedBackup, error) {
	if approved == nil || approved.StableID == "" || approved.CanonicalPath == "" || backupPath == "" {
		return nil, ErrIdentityMismatch
	}
	canonTarget, err := normalizeWinCanonical(targetPath)
	if err != nil || canonTarget != approved.CanonicalPath {
		return nil, ErrIdentityMismatch
	}
	if _, err := os.Lstat(backupPath); err == nil {
		return nil, fmt.Errorf("%w: backup path already exists", ErrTargetExists)
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}

	targetPtr, err := windows.UTF16PtrFromString(targetPath)
	if err != nil {
		return nil, err
	}
	var hTarget windows.Handle
	for attempt := 0; attempt < 4; attempt++ {
		hTarget, err = windows.CreateFile(
			targetPtr,
			windows.DELETE|windows.FILE_READ_ATTRIBUTES,
			windows.FILE_SHARE_READ,
			nil,
			windows.OPEN_EXISTING,
			windows.FILE_FLAG_OPEN_REPARSE_POINT,
			0,
		)
		if err == nil || !errors.Is(err, windows.ERROR_SHARING_VIOLATION) {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if err != nil {
		if errors.Is(err, windows.ERROR_FILE_NOT_FOUND) || errors.Is(err, windows.ERROR_PATH_NOT_FOUND) {
			return nil, ErrIdentityMismatch
		}
		return nil, err
	}

	var info windows.ByHandleFileInformation
	if err := windows.GetFileInformationByHandle(hTarget, &info); err != nil {
		_ = windows.CloseHandle(hTarget)
		return nil, err
	}
	if info.FileAttributes&windows.FILE_ATTRIBUTE_DIRECTORY != 0 ||
		info.FileAttributes&windows.FILE_ATTRIBUTE_REPARSE_POINT != 0 ||
		info.NumberOfLinks != 1 {
		_ = windows.CloseHandle(hTarget)
		return nil, ErrIdentityMismatch
	}
	actualID := fmt.Sprintf("win:%08x:%08x:%08x", info.VolumeSerialNumber, info.FileIndexHigh, info.FileIndexLow)
	actualSize := (int64(info.FileSizeHigh) << 32) | int64(info.FileSizeLow)
	actualModTime := info.LastWriteTime.Nanoseconds()
	if actualID != approved.StableID || actualSize != approved.Size || actualModTime != approved.ModTimeUnix {
		_ = windows.CloseHandle(hTarget)
		return nil, ErrIdentityMismatch
	}

	if err := renameHandleWindows(hTarget, backupPath); err != nil {
		_ = windows.CloseHandle(hTarget)
		return nil, err
	}
	return &DisplacedBackup{
		handle:     hTarget,
		BackupPath: backupPath,
		StableID:   actualID,
	}, nil
}

// ProtectedPart holds an open Windows handle to a verified .part file opened with
// GENERIC_READ|DELETE and FILE_SHARE_READ only (omitting FILE_SHARE_WRITE and FILE_SHARE_DELETE).
// This enforces one uninterrupted protected interval from final content verification
// through exclusive handle-bound publication via FileRenameInfo(ReplaceIfExists=false).
type ProtectedPart struct {
	file         *os.File
	expectedID   string
	expectedSize int64
}

// OpenProtectedPart opens partPath without write or delete sharing, verifies its stable NTFS
// identity (when expectedID != ""), link count == 1, regular-file attributes, and exact size.
func OpenProtectedPart(partPath, expectedID string, expectedSize int64) (*ProtectedPart, error) {
	if partPath == "" {
		return nil, ErrIdentityMismatch
	}
	ptr, err := windows.UTF16PtrFromString(partPath)
	if err != nil {
		return nil, err
	}
	h, err := windows.CreateFile(
		ptr,
		windows.GENERIC_READ|windows.DELETE,
		windows.FILE_SHARE_READ,
		nil,
		windows.OPEN_EXISTING,
		windows.FILE_FLAG_OPEN_REPARSE_POINT,
		0,
	)
	if err != nil {
		return nil, err
	}
	f := os.NewFile(uintptr(h), partPath)
	p := &ProtectedPart{
		file:         f,
		expectedID:   expectedID,
		expectedSize: expectedSize,
	}
	if err := p.Verify(); err != nil {
		_ = p.Close()
		return nil, err
	}
	return p, nil
}

// Reader returns the underlying protected file for streaming content verification.
func (p *ProtectedPart) Reader() *os.File {
	if p == nil {
		return nil
	}
	return p.file
}

// Verify re-checks on the protected handle that it is still a regular, non-reparse file
// with link count == 1, matching expectedID (if set), and matching expectedSize.
func (p *ProtectedPart) Verify() error {
	if p == nil || p.file == nil {
		return ErrIdentityMismatch
	}
	rawConn, err := p.file.SyscallConn()
	if err != nil {
		return err
	}
	var checkErr error
	if ctrlErr := rawConn.Control(func(fd uintptr) {
		var info windows.ByHandleFileInformation
		if err := windows.GetFileInformationByHandle(windows.Handle(fd), &info); err != nil {
			checkErr = err
			return
		}
		if info.FileAttributes&windows.FILE_ATTRIBUTE_DIRECTORY != 0 ||
			info.FileAttributes&windows.FILE_ATTRIBUTE_REPARSE_POINT != 0 ||
			info.NumberOfLinks != 1 {
			checkErr = ErrIdentityMismatch
			return
		}
		actualID := fmt.Sprintf("win:%08x:%08x:%08x", info.VolumeSerialNumber, info.FileIndexHigh, info.FileIndexLow)
		actualSize := (int64(info.FileSizeHigh) << 32) | int64(info.FileSizeLow)
		if (p.expectedID != "" && actualID != p.expectedID) || actualSize != p.expectedSize {
			checkErr = ErrIdentityMismatch
			return
		}
	}); ctrlErr != nil {
		return ctrlErr
	}
	return checkErr
}

// PublishExclusive verifies the protected handle is still intact (including nlink == 1)
// and atomically renames that exact handle to targetPath with ReplaceIfExists = false.
func (p *ProtectedPart) PublishExclusive(targetPath string) error {
	if err := p.Verify(); err != nil {
		return err
	}
	rawConn, err := p.file.SyscallConn()
	if err != nil {
		return err
	}
	var renameErr error
	if ctrlErr := rawConn.Control(func(fd uintptr) {
		renameErr = renameHandleWindows(windows.Handle(fd), targetPath)
	}); ctrlErr != nil {
		return ctrlErr
	}
	if errors.Is(renameErr, windows.ERROR_ALREADY_EXISTS) || errors.Is(renameErr, windows.ERROR_FILE_EXISTS) || errors.Is(renameErr, os.ErrExist) {
		return fmt.Errorf("%w: %s", ErrTargetExists, targetPath)
	}
	return renameErr
}

// Close releases the protected OS handle. Safe to call multiple times.
func (p *ProtectedPart) Close() error {
	if p == nil || p.file == nil {
		return nil
	}
	f := p.file
	p.file = nil
	return f.Close()
}

// PublishPartExclusive verifies partPath matches expectedPartID (when provided) and
// moves it to targetPath using atomic no-overwrite semantics.
func PublishPartExclusive(partPath, targetPath, expectedPartID string) error {
	if expectedPartID != "" {
		actualPartID, err := StablePathIdentity(partPath)
		if err != nil || actualPartID != expectedPartID {
			return ErrIdentityMismatch
		}
	}
	err := moveExclusive(partPath, targetPath)
	if errors.Is(err, os.ErrExist) {
		return fmt.Errorf("%w: %s", ErrTargetExists, targetPath)
	}
	return err
}

// RestoreBackupExclusive opens backupPath without write/delete sharing, verifies its stable
// NTFS identity matches expectedOrigID (and nlink == 1), and moves it to targetPath without
// overwriting any existing occupant.
func RestoreBackupExclusive(backupPath, targetPath, expectedOrigID string) error {
	if backupPath == "" || targetPath == "" || expectedOrigID == "" {
		return ErrIdentityMismatch
	}
	ptr, err := windows.UTF16PtrFromString(backupPath)
	if err != nil {
		return err
	}
	h, err := windows.CreateFile(
		ptr,
		windows.DELETE|windows.FILE_READ_ATTRIBUTES,
		windows.FILE_SHARE_READ,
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
	if actualID != expectedOrigID {
		return ErrIdentityMismatch
	}
	return renameHandleWindows(h, targetPath)
}

// FinalizePartFileConditional publishes partPath to targetPath.
// When approved is nil, it uses moveExclusive (atomic no-overwrite).
// When approved is non-nil, it displaces the verified approved target to a unique backup,
// publishes partPath exclusively, and disposes of the backup by exact identity only after publication.
func FinalizePartFileConditional(partPath, targetPath, expectedPartID string, approved *TargetIdentity) error {
	if approved == nil {
		return PublishPartExclusive(partPath, targetPath, expectedPartID)
	}
	backupPath, err := PlanReplaceBackupPath(targetPath, "sync")
	if err != nil {
		return err
	}
	displaced, err := DisplaceApprovedTarget(targetPath, backupPath, approved)
	if err != nil {
		return err
	}
	if err := PublishPartExclusive(partPath, targetPath, expectedPartID); err != nil {
		restoreErr := displaced.RestoreExclusive(targetPath)
		displaced.Close()
		if restoreErr != nil {
			return errors.Join(err, fmt.Errorf("restore original failed: %w", restoreErr))
		}
		return err
	}
	displaced.Close()
	return DeleteVerifiedBackup(backupPath, approved.StableID, approved.Size, approved.ModTimeUnix)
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

// onBeforeVerifiedBackupDispose is an optional test hook invoked while DeleteVerifiedBackup
// holds the protected handle open, before metadata verification and deletion disposition.
var onBeforeVerifiedBackupDispose atomic.Pointer[func(path string)]

// DeleteVerifiedBackup opens path on a single protected Windows handle (excluding
// conflicting writes and renames), rejects directories, reparse points, and hard links,
// verifies stable volume+file identity, exact size (0-byte valid), and exact last-write
// timestamp on that exact handle, and marks that handle for deletion.
func DeleteVerifiedBackup(path, expectedID string, expectedSize, expectedModTime int64) error {
	if path == "" || expectedID == "" || expectedSize < 0 || expectedModTime == 0 {
		return ErrIdentityMismatch
	}
	ptr, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return err
	}
	h, err := windows.CreateFile(
		ptr,
		windows.DELETE|windows.FILE_READ_ATTRIBUTES,
		windows.FILE_SHARE_READ, // exclude conflicting writes and renames while verifying and deleting
		nil,
		windows.OPEN_EXISTING,
		windows.FILE_FLAG_OPEN_REPARSE_POINT|windows.FILE_FLAG_BACKUP_SEMANTICS,
		0,
	)
	if err != nil {
		if errors.Is(err, windows.ERROR_FILE_NOT_FOUND) || errors.Is(err, windows.ERROR_PATH_NOT_FOUND) {
			return os.ErrNotExist
		}
		return err
	}
	defer windows.CloseHandle(h)

	if hookPtr := onBeforeVerifiedBackupDispose.Load(); hookPtr != nil && *hookPtr != nil {
		(*hookPtr)(path)
	}

	var info windows.ByHandleFileInformation
	if err := windows.GetFileInformationByHandle(h, &info); err != nil {
		return err
	}
	if info.FileAttributes&windows.FILE_ATTRIBUTE_DIRECTORY != 0 ||
		info.FileAttributes&windows.FILE_ATTRIBUTE_REPARSE_POINT != 0 ||
		info.NumberOfLinks != 1 {
		return ErrIdentityMismatch
	}
	actualID := fmt.Sprintf("win:%08x:%08x:%08x", info.VolumeSerialNumber, info.FileIndexHigh, info.FileIndexLow)
	if actualID != expectedID {
		return ErrIdentityMismatch
	}
	actualSize := (int64(info.FileSizeHigh) << 32) | int64(info.FileSizeLow)
	if actualSize != expectedSize {
		return ErrIdentityMismatch
	}
	actualModTime := info.LastWriteTime.Nanoseconds()
	if actualModTime != expectedModTime {
		return ErrIdentityMismatch
	}

	disp := byte(1) // FILE_DISPOSITION_INFO { BOOLEAN DeleteFile = TRUE }
	if err := windows.SetFileInformationByHandle(h, windows.FileDispositionInfo, &disp, uint32(unsafe.Sizeof(disp))); err != nil {
		return err
	}
	return nil
}
