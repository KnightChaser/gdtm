package main

import "context"

// AppInfo describes the application's bootstrap identity and readiness state.
type AppInfo struct {
	Name    string `json:"name"`
	Version string `json:"version"`
	Status  string `json:"status"`
}

// App is the Wails-bound application shell.
type App struct {
	ctx context.Context
}

// NewApp creates a new App instance.
func NewApp() *App {
	return &App{}
}

func (a *App) startup(ctx context.Context) {
	a.ctx = ctx
}

// HealthCheck returns a simple readiness string for bootstrap verification.
func (a *App) HealthCheck() string {
	return "ready"
}

// AppInfo returns basic application metadata without requiring OAuth.
func (a *App) AppInfo() AppInfo {
	return AppInfo{
		Name:    "gdtm — Google Drive Transfer Manager",
		Version: "0.1.0-bootstrap",
		Status:  "ready",
	}
}
