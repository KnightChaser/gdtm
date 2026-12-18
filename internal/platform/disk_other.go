//go:build !windows

package platform

// CheckDestinationSpace is a no-op on non-Windows platforms.
func CheckDestinationSpace(dir string, requiredBytes int64) error {
	return nil
}
