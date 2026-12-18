//go:build !windows

package platform

// StartTray is a no-op on non-Windows platforms.
func StartTray(onShow, onQuit func()) {}

// StopTray is a no-op on non-Windows platforms.
func StopTray() {}

// SetTrayTooltip is a no-op on non-Windows platforms.
func SetTrayTooltip(tooltip string) {}
