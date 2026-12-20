package app

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/KnightChaser/gdtm/internal/metrics"
)

func TestAppInfoAndHealthCheck(t *testing.T) {
	app := NewApp()

	if got := app.HealthCheck(); got != "ready" {
		t.Fatalf("HealthCheck() = %q, want %q", got, "ready")
	}

	info := app.AppInfo()
	if info.Name == "" {
		t.Fatal("AppInfo().Name should not be empty")
	}
	if info.Status != "ready" {
		t.Fatalf("AppInfo().Status = %q, want %q", info.Status, "ready")
	}
}

func TestPreferencesSurviveRestart(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "prefs.db")
	ctx := context.Background()

	app1 := NewApp()
	if err := app1.initWithDBPath(ctx, dbPath); err != nil {
		t.Fatalf("initWithDBPath(1) error = %v", err)
	}
	custom := metrics.DefaultPreferences()
	custom.UnitSystem = metrics.UnitSI
	custom.PercentPrecision = 4
	custom.Theme = "dark"
	if err := app1.SavePreferences(custom); err != nil {
		t.Fatalf("SavePreferences() error = %v", err)
	}
	Shutdown(app1, ctx)

	app2 := NewApp()
	if err := app2.initWithDBPath(ctx, dbPath); err != nil {
		t.Fatalf("initWithDBPath(2) error = %v", err)
	}
	defer Shutdown(app2, ctx)

	got := app2.GetPreferences()
	if got.UnitSystem != metrics.UnitSI || got.PercentPrecision != 4 || got.Theme != "dark" {
		t.Fatalf("reloaded preferences = %+v, want %+v", got, custom)
	}
}

func TestPreferencesZeroRetriesSurviveRestartAndInvalidSaveIsAtomic(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "prefs_atomic.db")
	ctx := context.Background()

	app1 := NewApp()
	if err := app1.initWithDBPath(ctx, dbPath); err != nil {
		t.Fatalf("initWithDBPath(1) = %v", err)
	}
	custom := metrics.DefaultPreferences()
	custom.MaxConcurrentFiles = 8
	custom.ParallelFileMaxMiB = 16
	custom.MaxRequestRetries = 0
	custom.RetryBaseSeconds = 2
	custom.RetryCapSeconds = 30
	if err := app1.SavePreferences(custom); err != nil {
		t.Fatalf("SavePreferences(valid) = %v", err)
	}

	invalid := custom
	invalid.RetryCapSeconds = 1 // < RetryBaseSeconds
	if err := app1.SavePreferences(invalid); err == nil {
		t.Fatal("SavePreferences(cap < base) = nil, want error")
	}
	invalid.RetryCapSeconds = 30
	invalid.MaxConcurrentFiles = 0
	if err := app1.SavePreferences(invalid); err == nil {
		t.Fatal("SavePreferences(maxConcurrentFiles=0) = nil, want error")
	}
	if got := app1.GetPreferences(); got.MaxConcurrentFiles != 8 || got.MaxRequestRetries != 0 || got.RetryCapSeconds != 30 {
		t.Fatalf("runtime preferences mutated after invalid save: %+v", got)
	}
	Shutdown(app1, ctx)

	app2 := NewApp()
	if err := app2.initWithDBPath(ctx, dbPath); err != nil {
		t.Fatalf("initWithDBPath(2) = %v", err)
	}
	defer Shutdown(app2, ctx)
	got := app2.GetPreferences()
	if got.MaxConcurrentFiles != 8 || got.ParallelFileMaxMiB != 16 || got.MaxRequestRetries != 0 || got.RetryBaseSeconds != 2 || got.RetryCapSeconds != 30 {
		t.Fatalf("reloaded preferences = %+v, want %+v", got, custom)
	}
}
