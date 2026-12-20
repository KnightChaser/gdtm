//go:build windows

package platform

import (
	"fmt"
	"os/exec"
	"unsafe"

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

// ShowWarningDialog displays a native Windows warning message box.
func ShowWarningDialog(title, message string) {
	titlePtr, err := windows.UTF16PtrFromString(title)
	if err != nil {
		return
	}
	msgPtr, err := windows.UTF16PtrFromString(message)
	if err != nil {
		return
	}
	_, _ = windows.MessageBox(0, msgPtr, titlePtr, windows.MB_OK|windows.MB_ICONWARNING)
}

// OpenFolder opens dir in Windows Explorer.
func OpenFolder(dir string) error {
	return exec.Command("explorer.exe", dir).Start()
}

type flashWInfo struct {
	cbSize    uint32
	hwnd      uintptr
	dwFlags   uint32
	uCount    uint32
	dwTimeout uint32
}

// FlashWindowByTitle flashes the taskbar button for the window matching title until focused.
func FlashWindowByTitle(title string) {
	titlePtr, err := windows.UTF16PtrFromString(title)
	if err != nil {
		return
	}
	user32 := windows.NewLazySystemDLL("user32.dll")
	findWindow := user32.NewProc("FindWindowW")
	flashWindowEx := user32.NewProc("FlashWindowEx")

	hwnd, _, _ := findWindow.Call(0, uintptr(unsafe.Pointer(titlePtr)))
	if hwnd == 0 {
		return
	}
	info := flashWInfo{
		cbSize:  uint32(unsafe.Sizeof(flashWInfo{})),
		hwnd:    hwnd,
		dwFlags: 0x00000003 | 0x0000000C, // FLASHW_ALL | FLASHW_TIMERNOFG
		uCount:  5,
	}
	_, _, _ = flashWindowEx.Call(uintptr(unsafe.Pointer(&info)))
}

// PlayNotificationSound plays the Windows system notification chime (MB_ICONASTERISK).
func PlayNotificationSound() {
	user32 := windows.NewLazySystemDLL("user32.dll")
	messageBeep := user32.NewProc("MessageBeep")
	_, _, _ = messageBeep.Call(0x00000040)
}
