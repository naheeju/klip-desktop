//go:build desktop && linux && cgo

package main

import (
	"context"
	"errors"
	"log/slog"
	"os"
	"sync/atomic"

	"github.com/naheeju/klip-desktop/internal/desktop"
	"github.com/wailsapp/wails/v3/pkg/application"
	"github.com/wailsapp/wails/v3/pkg/events"
)

func main() {
	if err := runDesktop(); err != nil {
		slog.Error("Klip desktop berhenti", "err", err)
		os.Exit(1)
	}
}

func runDesktop() error {
	logger := slog.New(slog.NewTextHandler(os.Stderr, nil))
	backend := newRuntimeBackend(logger)
	frontend, err := desktop.FrontendAssets()
	if err != nil {
		return err
	}

	background := removeBackgroundFlag()
	var window application.Window
	var quitting atomic.Bool
	app := application.New(application.Options{
		Name:        "Klip",
		Description: "Sinkronisasi clipboard antara Android dan Linux",
		Icon:        desktop.TrayIcon(),
		Assets: application.AssetOptions{
			Handler: application.BundledAssetFileServer(frontend),
		},
		Services: []application.Service{application.NewService(desktop.NewService(backend))},
		SingleInstance: &application.SingleInstanceOptions{
			UniqueID: "com.klip.desktop",
			OnSecondInstanceLaunch: func(data application.SecondInstanceData) {
				if hasBackgroundFlag(data.Args) {
					return
				}
				if window != nil {
					window.Show()
					window.Focus()
				}
			},
		},
	})

	window = app.Window.NewWithOptions(application.WebviewWindowOptions{
		Name:      "main",
		Title:     "Klip",
		Width:     620,
		Height:    800,
		MinWidth:  460,
		MinHeight: 560,
		Hidden:    background,
	})
	window.RegisterHook(events.Common.WindowClosing, func(event *application.WindowEvent) {
		if !quitting.Load() {
			event.Cancel()
			window.Hide()
		}
	})

	tray := app.SystemTray.New()
	tray.SetIcon(desktop.TrayIcon())
	tray.SetTooltip("Klip — clipboard sync")
	tray.OnClick(func() {
		if window.IsVisible() {
			window.Hide()
		} else {
			window.Show()
			window.Focus()
		}
	})
	trayMenu := app.NewMenu()
	trayMenu.Add("Buka Klip").OnClick(func(*application.Context) {
		window.Show()
		window.Focus()
	})
	trayMenu.AddSeparator()
	trayMenu.Add("Keluar").OnClick(func(*application.Context) {
		quitting.Store(true)
		app.Quit()
	})
	tray.SetMenu(trayMenu)

	if !background {
		window.Show()
	}

	if err := app.Run(); err != nil && !errors.Is(err, context.Canceled) {
		return err
	}
	return nil
}

// removeBackgroundFlag consumes the private autostart switch before Wails sees
// the command line. Other arguments remain available to future launch handlers.
func removeBackgroundFlag() bool {
	background := false
	filteredArgs := make([]string, 0, len(os.Args))
	if len(os.Args) > 0 {
		filteredArgs = append(filteredArgs, os.Args[0])
	}
	for _, arg := range os.Args[1:] {
		if arg == "--background" {
			background = true
			continue
		}
		filteredArgs = append(filteredArgs, arg)
	}
	os.Args = filteredArgs
	return background
}

func hasBackgroundFlag(args []string) bool {
	for _, arg := range args {
		if arg == "--background" {
			return true
		}
	}
	return false
}
