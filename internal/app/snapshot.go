package app

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/KnightChaser/gdtm/internal/checkpoint"
	"github.com/KnightChaser/gdtm/internal/platform"
	"github.com/KnightChaser/gdtm/internal/transfer"
)

// Keep the original telemetry fields for existing event consumers.
type transferEvent struct {
	transfer.TelemetrySnapshot
	Job *JobView `json:"job,omitempty"`
}

func (a *App) publishTransfer(snap transfer.TelemetrySnapshot) {
	if a.ctx == nil {
		return
	}

	event, err := a.readTransferEvent(snap)
	if errors.Is(err, checkpoint.ErrNotFound) || (err == nil && event.Job == nil) {
		// Removed jobs and superseded transitions have nothing to publish.
		return
	}
	if err != nil {
		// Omit the view to signal a read failure without sending a raw DB error.
		a.emit(a.ctx, "transfer:snapshot", transferEvent{TelemetrySnapshot: snap})
		return
	}
	a.emit(a.ctx, "transfer:snapshot", event)
	if event.Job != nil {
		a.mu.Lock()
		if a.notifiedFailed == nil {
			a.notifiedFailed = make(map[transfer.JobID]bool)
		}
		if event.Job.State == string(transfer.StateFailedRecoverable) {
			if !a.notifiedFailed[snap.JobID] {
				a.notifiedFailed[snap.JobID] = true
				if !testing.Testing() {
					name := event.Job.OriginalName
					go platform.ShowToastNotification(
						"gdtm — Transfer Interrupted",
						fmt.Sprintf("%s paused due to a connection error. Reconnect and click Resume.", name),
					)
				}
			}
		} else {
			delete(a.notifiedFailed, snap.JobID)
		}
		a.mu.Unlock()
	}
}

// Serialize reads with ListJobs so a delayed response can be compared to
// events even when a resume probe moves the confirmed offset backwards.
func (a *App) readTransferEvent(snap transfer.TelemetrySnapshot) (transferEvent, error) {
	a.viewMu.Lock()
	defer a.viewMu.Unlock()
	j, err := a.store.GetJob(context.Background(), snap.JobID)
	if err != nil {
		return transferEvent{}, err
	}
	// A later transition has its own FIFO entry. Publishing it here
	// would duplicate terminal events and expose them before worker exit.
	if snap.State != j.State {
		return transferEvent{}, nil
	}
	snap.Activity = a.activityFor(j)
	view := a.versionedView(j, snap.Activity)
	snap.ConfirmedBytes = j.ConfirmedOffset
	return transferEvent{TelemetrySnapshot: snap, Job: &view}, nil
}

func (a *App) versionedView(j *transfer.Job, live transfer.Activity) JobView {
	a.revision++
	view := a.formatJob(j, live)
	view.Revision = a.revision
	if j.State == transfer.StateActionRequired && j.ErrorCategory == transfer.CategoryAccountMismatch {
		view.AccountResolved = a.authSvc.ValidateAccount(context.Background(), j.AccountID) == nil
	}
	return view
}

func (a *App) activityFor(j *transfer.Job) transfer.Activity {
	if a.manager == nil || (j.State != transfer.StateTransferring && j.State != transfer.StatePreparing && j.State != transfer.StateVerifying) {
		return transfer.Activity{}
	}
	return a.manager.ActivityFor(j.ID, j.ConfirmedOffset)
}
