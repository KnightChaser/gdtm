//go:build !windows

package transfer

// Other platforms report ENOSPC directly.
func nativeDiskFull(error) bool { return false }
