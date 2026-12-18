//go:build windows

package platform

import (
	_ "embed"
	"sync"
	"sync/atomic"

	"fyne.io/systray"
)

//go:embed appicon.ico
var trayIconICO []byte

var (
	trayStartOnce sync.Once
	trayStopOnce  sync.Once
	trayReady     atomic.Bool
)

// StartTray initializes the Windows system tray icon and menu in a background goroutine.
func StartTray(onShow, onQuit func()) {
	trayStartOnce.Do(func() {
		go systray.Run(func() {
			systray.SetIcon(trayIconICO)
			systray.SetTitle("gdtm")
			systray.SetTooltip("gdtm — Google Drive Transfer Manager")
			trayReady.Store(true)
			systray.SetOnTapped(func() {
				if onShow != nil {
					onShow()
				}
			})

			mShow := systray.AddMenuItem("Show gdtm", "Show the main window")
			systray.AddSeparator()
			mQuit := systray.AddMenuItem("Quit", "Exit gdtm")

			go func() {
				for {
					select {
					case <-mShow.ClickedCh:
						if onShow != nil {
							onShow()
						}
					case <-mQuit.ClickedCh:
						if onQuit != nil {
							onQuit()
						}
						return
					}
				}
			}()
		}, nil)
	})
}

// StopTray tears down the system tray icon cleanly.
func StopTray() {
	trayStopOnce.Do(func() {
		trayReady.Store(false)
		systray.Quit()
	})
}

// SetTrayTooltip updates the system tray tooltip when the tray is active.
func SetTrayTooltip(tooltip string) {
	if trayReady.Load() {
		systray.SetTooltip(tooltip)
	}
}
