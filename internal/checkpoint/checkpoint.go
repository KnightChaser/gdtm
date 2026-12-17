// Package checkpoint provides SQLite persistence and schema migrations for transfer state.
//
// Stub for T01; implementation deferred to T02.
package checkpoint

import "context"

// Store persists and recovers durable transfer checkpoints.
type Store interface {
	Close() error
	Migrate(ctx context.Context) error
}
