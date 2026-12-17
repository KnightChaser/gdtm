// Package platform provides Windows-specific DPAPI secret protection, paths, and single-instance guards.
//
// Stub for T01; implementation deferred to T02.
package platform

// SecretProtector encrypts and decrypts sensitive local data (e.g. via Windows DPAPI).
type SecretProtector interface {
	Protect(plaintext []byte) ([]byte, error)
	Unprotect(ciphertext []byte) ([]byte, error)
}

// InstanceGuard ensures exclusive application or worker ownership.
type InstanceGuard interface {
	Release() error
}
