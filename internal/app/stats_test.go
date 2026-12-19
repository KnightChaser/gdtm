package app

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/KnightChaser/gdtm/internal/checkpoint"
	"github.com/KnightChaser/gdtm/internal/transfer"
)

func TestLifetimeStatsSeedsExistingCompletedJobs(t *testing.T) {
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "gdtm.db")
	store, err := checkpoint.Open(ctx, dbPath)
	if err != nil {
		t.Fatalf("Open() error = %v", err)
	}
	if err := store.Migrate(ctx); err != nil {
		t.Fatalf("Migrate() error = %v", err)
	}
	if err := store.CreateJob(ctx, &transfer.Job{
		ID: "u1", Direction: transfer.DirectionUpload, State: transfer.StateCompleted,
		OriginalName: "up.bin", LocalPath: "up.bin", TotalBytes: 1024, ChunkSize: 512,
	}); err != nil {
		t.Fatalf("CreateJob(u1) error = %v", err)
	}
	if err := store.CreateJob(ctx, &transfer.Job{
		ID: "d1", Direction: transfer.DirectionDownload, State: transfer.StateCompleted,
		OriginalName: "down.bin", LocalPath: "down.bin", TotalBytes: 2048, ChunkSize: 512,
	}); err != nil {
		t.Fatalf("CreateJob(d1) error = %v", err)
	}
	_ = store.Close()

	a := NewApp()
	if err := a.initWithDBPath(ctx, dbPath); err != nil {
		t.Fatalf("initWithDBPath() error = %v", err)
	}
	defer Shutdown(a, ctx)

	got := a.GetLifetimeStats()
	if got.UploadedFiles != 1 || got.UploadedBytes != 1024 || got.DownloadedFiles != 1 || got.DownloadedBytes != 2048 || got.TotalFiles != 2 {
		t.Fatalf("unexpected seeded stats: %+v", got)
	}
}

func TestLifetimeStatsSurvivesHistoryRemovalAndResetsOnClearLocalData(t *testing.T) {
	ctx := context.Background()
	a := NewApp()
	dbPath := filepath.Join(t.TempDir(), "gdtm.db")
	if err := a.initWithDBPath(ctx, dbPath); err != nil {
		t.Fatalf("initWithDBPath() error = %v", err)
	}
	defer Shutdown(a, ctx)

	if err := a.store.CreateJob(ctx, &transfer.Job{
		ID: "u1", Direction: transfer.DirectionUpload, State: transfer.StateCompleted,
		OriginalName: "up.bin", LocalPath: "up.bin", TotalBytes: 500, ChunkSize: 256,
	}); err != nil {
		t.Fatalf("CreateJob() error = %v", err)
	}
	a.recordCompletedJob("u1", transfer.DirectionUpload, 500)
	a.recordCompletedJob("u1", transfer.DirectionUpload, 500) // duplicate must be ignored

	if err := a.RemoveJob("u1"); err != nil {
		t.Fatalf("RemoveJob() error = %v", err)
	}
	got := a.GetLifetimeStats()
	if got.UploadedFiles != 1 || got.UploadedBytes != 500 {
		t.Fatalf("expected stats to survive RemoveJob, got %+v", got)
	}

	if err := a.ClearLocalData(); err != nil {
		t.Fatalf("ClearLocalData() error = %v", err)
	}
	got = a.GetLifetimeStats()
	if got.TotalFiles != 0 || got.UploadedBytes != 0 || got.DownloadedBytes != 0 {
		t.Fatalf("expected stats to reset on ClearLocalData, got %+v", got)
	}
}
