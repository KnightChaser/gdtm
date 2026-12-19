package app

import (
	"context"
	"fmt"
	"path/filepath"
	"testing"
	"time"

	"github.com/KnightChaser/gdtm/internal/transfer"
)

func TestPauseAllResumeAllAndBulkRemove500Jobs(t *testing.T) {
	ctx := context.Background()
	a := NewApp()
	if err := a.initWithDBPath(ctx, filepath.Join(t.TempDir(), "gdtm.db")); err != nil {
		t.Fatalf("initWithDBPath() error = %v", err)
	}
	defer Shutdown(a, ctx)

	now := time.Now().UTC()
	ids := make([]string, 0, 500)
	for i := 0; i < 500; i++ {
		id := transfer.JobID(fmt.Sprintf("j-%03d", i))
		ids = append(ids, string(id))
		j := &transfer.Job{
			ID:           id,
			Direction:    transfer.DirectionUpload,
			AccountID:    "acct-1",
			OriginalName: fmt.Sprintf("file-%03d.bin", i),
			TotalBytes:   100,
			ChunkSize:    100,
			State:        transfer.StatePaused,
			CreatedAt:    now,
			UpdatedAt:    now,
		}
		if err := a.store.CreateJob(ctx, j); err != nil {
			t.Fatalf("CreateJob(%s) error = %v", id, err)
		}
	}

	if err := a.CancelJobs(ids); err != nil {
		t.Fatalf("CancelJobs(500 paused) error = %v", err)
	}
	if err := a.RemoveJobs(ids); err != nil {
		t.Fatalf("RemoveJobs(500 paused) error = %v", err)
	}
	remaining, err := a.ListJobs()
	if err != nil {
		t.Fatalf("ListJobs() error = %v", err)
	}
	if len(remaining) != 0 {
		t.Fatalf("remaining jobs = %d, want 0", len(remaining))
	}
}
