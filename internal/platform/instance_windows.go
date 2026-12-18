//go:build windows

package platform

import (
	"fmt"
	"os/exec"
	"strings"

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

// ShowToastNotification displays a non-blocking Windows system tray balloon notification.
func ShowToastNotification(title, message string) {
	esc := func(s string) string { return strings.ReplaceAll(s, "'", "''") }
	ps := fmt.Sprintf(
		"Add-Type -AssemblyName System.Windows.Forms; $n = New-Object System.Windows.Forms.NotifyIcon; $n.Icon = [System.Drawing.SystemIcons]::Warning; $n.Visible = $true; $n.ShowBalloonTip(5000, '%s', '%s', [System.Windows.Forms.ToolTipIcon]::Warning); Start-Sleep -Seconds 5; $n.Dispose()",
		esc(title), esc(message),
	)
	cmd := exec.Command("powershell.exe", "-NoProfile", "-NonInteractive", "-WindowStyle", "Hidden", "-Command", ps)
	_ = cmd.Start()
}
