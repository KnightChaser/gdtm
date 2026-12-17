package transfer

import (
	"errors"

	"golang.org/x/sys/windows"
)

func nativeDiskFull(err error) bool {
	return errors.Is(err, windows.ERROR_DISK_FULL) || errors.Is(err, windows.ERROR_HANDLE_DISK_FULL)
}
