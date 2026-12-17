package main

import (
	"context"
	"embed"

	"github.com/KnightChaser/gdtm/internal/app"

	"github.com/wailsapp/wails/v2"
	"github.com/wailsapp/wails/v2/pkg/options"
	"github.com/wailsapp/wails/v2/pkg/options/assetserver"
)

//go:embed all:frontend/dist
var assets embed.FS

// App preserves the window.go.main.App namespace for the Wails bridge.
type App struct{ *app.App }

func main() {
	backend := &App{app.NewApp()}

	err := wails.Run(&options.App{
		Title:     "gdtm — Google Drive Transfer Manager",
		Width:     1120,
		Height:    760,
		MinWidth:  840,
		MinHeight: 560,
		AssetServer: &assetserver.Options{
			Assets: assets,
		},
		OnStartup:  func(ctx context.Context) { app.Startup(backend.App, ctx) },
		OnShutdown: func(ctx context.Context) { app.Shutdown(backend.App, ctx) },
		Bind: []interface{}{
			backend,
		},
	})
	if err != nil {
		println("Error:", err.Error())
	}
}
