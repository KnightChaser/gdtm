package main

import "testing"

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
