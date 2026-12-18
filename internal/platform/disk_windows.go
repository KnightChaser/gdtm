//go:build windows

package platform

import (
	"fmt"
	"path/filepath"
	"strings"
	"unsafe"

	"golang.org/x/sys/windows"
)

const fat32MaxFileSize int64 = 4*1024*1024*1024 - 1 // 4 GiB - 1 byte

// CheckDestinationSpace verifies that the volume hosting dir has enough free space
// for requiredBytes and that the filesystem supports a file of that size (e.g., FAT32 < 4 GiB).
func CheckDestinationSpace(dir string, requiredBytes int64) error {
	if requiredBytes <= 0 {
		return nil
	}
	absDir, err := filepath.Abs(dir)
	if err != nil {
		return err
	}
	root := filepath.VolumeName(absDir)
	if root != "" && !strings.HasSuffix(root, `\`) {
		root += `\`
	}
	if root != "" {
		rootPtr, err := windows.UTF16PtrFromString(root)
		if err == nil {
			var fsNameBuf [windows.MAX_PATH + 1]uint16
			err = windows.GetVolumeInformation(rootPtr, nil, 0, nil, nil, nil, &fsNameBuf[0], uint32(len(fsNameBuf)))
			if err == nil {
				fsName := strings.ToUpper(windows.UTF16ToString(fsNameBuf[:]))
				if (fsName == "FAT32" || fsName == "FAT") && requiredBytes > fat32MaxFileSize {
					return fmt.Errorf("%w: %s supports files up to 4 GiB (file is %d bytes)", ErrFileTooLargeForFS, fsName, requiredBytes)
				}
			}
		}
	}

	dirPtr, err := windows.UTF16PtrFromString(absDir)
	if err != nil {
		return err
	}
	var freeBytesAvailable, totalNumberOfBytes, totalNumberOfFreeBytes uint64
	if err := windows.GetDiskFreeSpaceEx(dirPtr, &freeBytesAvailable, &totalNumberOfBytes, &totalNumberOfFreeBytes); err != nil {
		return fmt.Errorf("check free disk space: %w", err)
	}
	if uint64(requiredBytes) > freeBytesAvailable {
		return fmt.Errorf("%w: need %d bytes, available %d bytes", ErrInsufficientDiskSpace, requiredBytes, freeBytesAvailable)
	}
	_ = unsafe.Sizeof(0)
	return nil
}
