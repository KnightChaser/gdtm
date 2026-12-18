package app

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/KnightChaser/gdtm/internal/metrics"
	"github.com/KnightChaser/gdtm/internal/transfer"
)

func TestClearLocalDataResetsStateAndSignsOut(t *testing.T) {
	ctx := context.Background()
	a := NewApp()
	dbPath := filepath.Join(t.TempDir(), "gdtm.db")
	if err := a.initWithDBPath(ctx, dbPath); err != nil {
		t.Fatalf("initWithDBPath() error = %v", err)
	}
	defer Shutdown(a, ctx)

	prefs := metrics.DefaultPreferences()
	prefs.Theme = "light"
	if err := a.SavePreferences(prefs); err != nil {
		t.Fatalf("SavePreferences() error = %v", err)
	}
	if err := a.store.SaveSecret(ctx, "oauth_account", []byte(`{"ID":"a1","DisplayEmail":"u@example.com"}`)); err != nil {
		t.Fatalf("SaveSecret() error = %v", err)
	}
	if err := a.store.CreateJob(ctx, &transfer.Job{
		ID: "j-paused", Direction: transfer.DirectionUpload, State: transfer.StatePaused,
		OriginalName: "file.bin", LocalPath: "file.bin", TotalBytes: 100, ChunkSize: 10,
	}); err != nil {
		t.Fatalf("CreateJob() error = %v", err)
	}

	if err := a.ClearLocalData(); err != nil {
		t.Fatalf("ClearLocalData() error = %v", err)
	}
	if a.GetAuthStatus().Connected {
		t.Fatal("expected Connected=false after ClearLocalData")
	}
	jobs, err := a.ListJobs()
	if err != nil {
		t.Fatalf("ListJobs() error = %v", err)
	}
	if len(jobs) != 0 {
		t.Fatalf("expected 0 jobs after ClearLocalData, got %d", len(jobs))
	}
	if got := a.GetPreferences().Theme; got != metrics.DefaultPreferences().Theme {
		t.Fatalf("expected default theme %q after ClearLocalData, got %q", metrics.DefaultPreferences().Theme, got)
	}
	if err := a.SavePreferences(prefs); err != nil {
		t.Fatalf("SavePreferences() after ClearLocalData error = %v", err)
	}
}

func TestClearLocalDataRejectsActiveTransfer(t *testing.T) {
	ctx := context.Background()
	a := NewApp()
	dbPath := filepath.Join(t.TempDir(), "gdtm.db")
	if err := a.initWithDBPath(ctx, dbPath); err != nil {
		t.Fatalf("initWithDBPath() error = %v", err)
	}
	defer Shutdown(a, ctx)

	if err := a.store.CreateJob(ctx, &transfer.Job{
		ID: "j-active", Direction: transfer.DirectionUpload, State: transfer.StateTransferring,
		OriginalName: "file.bin", LocalPath: "file.bin", TotalBytes: 100, ChunkSize: 10,
	}); err != nil {
		t.Fatalf("CreateJob() error = %v", err)
	}

	if err := a.ClearLocalData(); err == nil {
		t.Fatal("expected ClearLocalData() to fail while transfer is active")
	}
	jobs, err := a.ListJobs()
	if err != nil || len(jobs) != 1 {
		t.Fatalf("expected active job to remain after rejected ClearLocalData, got len=%d err=%v", len(jobs), err)
	}
}
