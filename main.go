package main

import (
	"context"
	"embed"
	"errors"
	"os"
	"sync/atomic"

	"github.com/KnightChaser/gdtm/internal/app"
	"github.com/KnightChaser/gdtm/internal/platform"

	"github.com/wailsapp/wails/v2"
	"github.com/wailsapp/wails/v2/pkg/options"
	"github.com/wailsapp/wails/v2/pkg/options/assetserver"
	wailsRuntime "github.com/wailsapp/wails/v2/pkg/runtime"
)

//go:embed all:frontend/dist
var assets embed.FS

// App preserves the window.go.main.App namespace for the Wails bridge.
type App struct{ *app.App }

func main() {
	guard, err := platform.AcquireInstanceGuard(`Local\KnightChaser.gdtm.SingleInstance`)
	if err != nil {
		if errors.Is(err, platform.ErrAlreadyRunning) {
			platform.ShowWarningDialog(
				"gdtm — Google Drive Transfer Manager",
				"Another instance of gdtm is already running. Check the system tray to reopen it.",
			)
		} else {
			println("Error:", err.Error())
		}
		os.Exit(1)
	}
	defer func() { _ = guard.Release() }()

	backend := &App{app.NewApp()}
	var quitting atomic.Bool

	err = wails.Run(&options.App{
		Title:     "gdtm — Google Drive Transfer Manager",
		Width:     1120,
		Height:    760,
		MinWidth:  840,
		MinHeight: 560,
		AssetServer: &assetserver.Options{
			Assets: assets,
		},
		DragAndDrop: &options.DragAndDrop{
			EnableFileDrop:     true,
			DisableWebViewDrop: false,
			CSSDropProperty:    "--wails-drop-target",
			CSSDropValue:       "drop",
		},
		OnStartup: func(ctx context.Context) {
			app.Startup(backend.App, ctx)
			platform.StartTray(
				func() {
					wailsRuntime.WindowUnminimise(ctx)
					wailsRuntime.WindowShow(ctx)
				},
				func() {
					quitting.Store(true)
					wailsRuntime.Quit(ctx)
				},
			)
		},
		OnBeforeClose: func(ctx context.Context) bool {
			if !quitting.Load() {
				wailsRuntime.WindowHide(ctx)
				return true
			}
			return false
		},
		OnShutdown: func(ctx context.Context) {
			platform.StopTray()
			app.Shutdown(backend.App, ctx)
		},
		Bind: []interface{}{
			backend,
		},
	})
	if err != nil {
		println("Error:", err.Error())
	}
}
