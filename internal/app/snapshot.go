package app

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"testing"

	"github.com/KnightChaser/gdtm/internal/checkpoint"
	"github.com/KnightChaser/gdtm/internal/platform"
	"github.com/KnightChaser/gdtm/internal/transfer"
	wailsRuntime "github.com/wailsapp/wails/v2/pkg/runtime"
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
		if !testing.Testing() {
			a.updateWindowChrome(event.Job)
		}
		a.mu.Lock()
		if a.notifiedFailed == nil {
			a.notifiedFailed = make(map[transfer.JobID]bool)
		}
		if event.Job.State == string(transfer.StateFailedRecoverable) {
			if !a.notifiedFailed[snap.JobID] {
				a.notifiedFailed[snap.JobID] = true
				title := a.windowTitle
				a.mu.Unlock()
				if !testing.Testing() {
					go platform.FlashWindowByTitle(title)
				}
				return
			}
		} else {
			delete(a.notifiedFailed, snap.JobID)
		}
		a.mu.Unlock()
	}
}

// handleQueueDrain receives a frozen generation summary once per busy queue period
// outside Manager.mu and emits a completion notification only when every job in the
// generation completed successfully.
func (a *App) handleQueueDrain(summary transfer.QueueDrainSummary) {
	if !summary.AllSucceeded() {
		return
	}
	a.mu.Lock()
	if summary.Generation <= a.lastNotifiedGen {
		a.mu.Unlock()
		return
	}
	a.lastNotifiedGen = summary.Generation
	notify := a.prefs.NotifyOnQueueComplete
	playSound := a.prefs.PlaySoundOnQueueComplete
	title := a.windowTitle
	hook := a.onQueueComplete
	summaryHook := a.onQueueDrain
	a.mu.Unlock()
	if title == "" {
		title = "gdtm — Google Drive Transfer Manager"
	}
	if !notify {
		return
	}
	if summaryHook != nil {
		summaryHook(summary, title, playSound)
	}
	if hook != nil {
		hook(title, playSound)
	} else if summaryHook == nil && !testing.Testing() {
		platform.SetTrayTooltip("gdtm — All transfers completed")
		go func() {
			platform.FlashWindowByTitle(title)
			if playSound {
				platform.PlayNotificationSound()
			}
		}()
	}
}

func (a *App) updateWindowChrome(j *JobView) {
	if a.ctx == nil || j == nil {
		return
	}
	const baseTitle = "gdtm — Google Drive Transfer Manager"
	title := baseTitle
	tooltip := baseTitle

	switch j.State {
	case string(transfer.StateTransferring), string(transfer.StatePreparing), string(transfer.StateVerifying):
		pct := j.PercentValue
		if (j.State == string(transfer.StatePreparing) || j.State == string(transfer.StateVerifying)) && j.Hash != nil {
			pct = j.Hash.PercentValue
		} else if j.State == string(transfer.StateTransferring) && j.InFlightBytes > 0 {
			total, _ := strconv.ParseInt(j.TotalBytes, 10, 64)
			confirmed, _ := strconv.ParseInt(j.ConfirmedBytes, 10, 64)
			if total > 0 {
				pct = min(100.0, float64(confirmed+j.InFlightBytes)/float64(total)*100.0)
			}
		}
		title = fmt.Sprintf("[%.2f%%] %s", pct, baseTitle)
		tooltip = fmt.Sprintf("gdtm — %.2f%% · %s · ETA %s", pct, j.SpeedText, j.ETAText)
	}

	a.mu.Lock()
	changed := a.windowTitle != title
	a.windowTitle = title
	a.mu.Unlock()

	if changed {
		wailsRuntime.WindowSetTitle(a.ctx, title)
	}
	platform.SetTrayTooltip(tooltip)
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
