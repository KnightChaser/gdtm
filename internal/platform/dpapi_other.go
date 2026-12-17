//go:build !windows

package platform

// DPAPIProtector is unavailable on non-Windows platforms.
type DPAPIProtector struct{}

// NewDPAPIProtector returns a stub protector on non-Windows platforms.
func NewDPAPIProtector() *DPAPIProtector {
	return &DPAPIProtector{}
}

// Protect returns ErrUnsupportedPlatform on non-Windows platforms.
func (p *DPAPIProtector) Protect([]byte) ([]byte, error) {
	return nil, ErrUnsupportedPlatform
}

// Unprotect returns ErrUnsupportedPlatform on non-Windows platforms.
func (p *DPAPIProtector) Unprotect([]byte) ([]byte, error) {
	return nil, ErrUnsupportedPlatform
}
