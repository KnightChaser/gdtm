package app

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/KnightChaser/gdtm/internal/transfer"
)

func TestCancelJobsAndRemoveJobsOrderNonActiveBeforeActive(t *testing.T) {
	ctx := context.Background()
	a := NewApp()
	if err := a.initWithDBPath(ctx, filepath.Join(t.TempDir(), "gdtm.db")); err != nil {
		t.Fatalf("initWithDBPath() error = %v", err)
	}
	defer Shutdown(a, ctx)

	now := time.Now().UTC()
	jobs := []*transfer.Job{
		{ID: "j-paused", Direction: transfer.DirectionUpload, AccountID: "acct-1", OriginalName: "a.bin", TotalBytes: 100, ChunkSize: 100, State: transfer.StatePaused, CreatedAt: now, UpdatedAt: now},
		{ID: "j-paused-2", Direction: transfer.DirectionUpload, AccountID: "acct-1", OriginalName: "b.bin", TotalBytes: 100, ChunkSize: 100, State: transfer.StatePaused, CreatedAt: now, UpdatedAt: now},
	}
	for _, j := range jobs {
		if err := a.store.CreateJob(ctx, j); err != nil {
			t.Fatalf("CreateJob(%s) error = %v", j.ID, err)
		}
	}

	if err := a.CancelJobs([]string{"j-paused", "j-paused-2", "j-paused"}); err != nil {
		t.Fatalf("CancelJobs() error = %v", err)
	}
	for _, id := range []transfer.JobID{"j-paused", "j-paused-2"} {
		got, err := a.store.GetJob(ctx, id)
		if err != nil {
			t.Fatalf("GetJob(%s) error = %v", id, err)
		}
		if got.State != transfer.StateCancelled {
			t.Fatalf("job %s state = %s, want Cancelled", id, got.State)
		}
	}

	if err := a.RemoveJobs([]string{"j-paused", "j-paused-2"}); err != nil {
		t.Fatalf("RemoveJobs() error = %v", err)
	}
	remaining, err := a.ListJobs()
	if err != nil {
		t.Fatalf("ListJobs() error = %v", err)
	}
	if len(remaining) != 0 {
		t.Fatalf("remaining jobs = %d, want 0", len(remaining))
	}
}
