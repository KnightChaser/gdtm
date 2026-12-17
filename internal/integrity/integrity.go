// Package integrity provides streaming checksums and source/remote identity verification.
//
// Stub for T01; implementation deferred to T06.
package integrity

import (
	"context"
	"io"
)

// Verifier computes streaming hashes and validates transferred content.
type Verifier interface {
	SHA256(ctx context.Context, r io.Reader) (string, error)
}
