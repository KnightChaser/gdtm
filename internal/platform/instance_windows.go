//go:build windows

package platform

import (
	"fmt"

	"golang.org/x/sys/windows"
)

type windowsMutexGuard struct {
	handle windows.Handle
}

// AcquireInstanceGuard creates or opens a named Windows mutex to enforce single-instance ownership.
func AcquireInstanceGuard(name string) (InstanceGuard, error) {
	if name == "" {
		return nil, ErrEmptyInput
	}
	utf16Name, err := windows.UTF16PtrFromString(name)
	if err != nil {
		return nil, fmt.Errorf("invalid mutex name: %w", err)
	}

	handle, err := windows.CreateMutex(nil, false, utf16Name)
	if err != nil {
		if err == windows.ERROR_ALREADY_EXISTS {
			if handle != 0 {
				_ = windows.CloseHandle(handle)
			}
			return nil, ErrAlreadyRunning
		}
		return nil, fmt.Errorf("create mutex: %w", err)
	}

	return &windowsMutexGuard{handle: handle}, nil
}

func (g *windowsMutexGuard) Release() error {
	if g.handle == 0 {
		return nil
	}
	err := windows.CloseHandle(g.handle)
	g.handle = 0
	return err
}
