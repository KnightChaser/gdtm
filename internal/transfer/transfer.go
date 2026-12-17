// Package transfer implements the job state machine, queue, and upload/download orchestration.
//
// Stub for T01; implementation deferred to T02, T04-T07.
package transfer

import "context"

// JobID uniquely identifies a transfer job.
type JobID string

// Direction indicates upload or download.
type Direction string

const (
	DirectionUpload   Direction = "upload"
	DirectionDownload Direction = "download"
)

// State represents the lifecycle state of a transfer job.
type State string

const (
	StateQueued            State = "Queued"
	StatePreparing         State = "Preparing"
	StateTransferring      State = "Transferring"
	StateRetryWaiting      State = "RetryWaiting"
	StateVerifying         State = "Verifying"
	StateCompleted         State = "Completed"
	StatePausing           State = "Pausing"
	StatePaused            State = "Paused"
	StateFailedRecoverable State = "FailedRecoverable"
	StateActionRequired    State = "ActionRequired"
	StateCancelling        State = "Cancelling"
	StateCancelled         State = "Cancelled"
)

// Engine controls queued and active transfer jobs.
type Engine interface {
	Pause(ctx context.Context, id JobID) error
	Resume(ctx context.Context, id JobID) error
	Cancel(ctx context.Context, id JobID) error
}
