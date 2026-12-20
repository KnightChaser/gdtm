//go:build !windows

package platform

type noopInstanceGuard struct{}

func (noopInstanceGuard) Release() error { return nil }

// AcquireInstanceGuard is a no-op on non-Windows platforms.
func AcquireInstanceGuard(name string) (InstanceGuard, error) {
	return noopInstanceGuard{}, nil
}

// ShowWarningDialog is a no-op on non-Windows platforms.
func ShowWarningDialog(title, message string) {}

// OpenFolder is a no-op on non-Windows platforms.
func OpenFolder(dir string) error { return nil }

// FlashWindowByTitle is a no-op on non-Windows platforms.
func FlashWindowByTitle(title string) {}

// PlayNotificationSound is a no-op on non-Windows platforms.
func PlayNotificationSound() {}
