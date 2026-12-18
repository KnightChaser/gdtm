// Package transfer implements the job state machine, queue, and upload/download orchestration.
package transfer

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
