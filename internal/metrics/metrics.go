// Package metrics computes transfer speed, ETA, and formatted progress snapshots.
//
// Stub for T01; implementation deferred to T07.
package metrics

// Snapshot represents a coalesced point-in-time transfer telemetry reading.
type Snapshot struct {
	CompletedBytes int64
	TotalBytes     int64
	ChunkSize      int64
}

// Formatter formats byte counts, speeds, and durations according to user preferences.
type Formatter interface {
	FormatBytes(bytes int64) string
}
