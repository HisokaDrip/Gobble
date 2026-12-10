//go:build windows

package main

import (
	"context"
	"embed"
	"os"

	"github.com/HisokaDrip/Gobble/internal/core"
	"github.com/HisokaDrip/Gobble/internal/platform"
	"github.com/wailsapp/wails/v2"
	"github.com/wailsapp/wails/v2/pkg/options"
	"github.com/wailsapp/wails/v2/pkg/options/assetserver"
	"github.com/wailsapp/wails/v2/pkg/options/windows"
	wruntime "github.com/wailsapp/wails/v2/pkg/runtime"
)

//go:embed all:frontend/dist
var assets embed.FS

func main() {
	platform.Setup()
	host := &core.Host{}
	app := core.New(host)
	app.OpenOnStart(os.Args[1:])
	var appCtx context.Context

	err := wails.Run(&options.App{
		Title:            "Gobble",
		Width:            1080,
		Height:           760,
		MinWidth:         900,
		MinHeight:        640,
		BackgroundColour: &options.RGBA{R: 9, G: 9, B: 15, A: 255},
		AssetServer:      &assetserver.Options{Assets: assets},
		DragAndDrop:      &options.DragAndDrop{EnableFileDrop: true, DisableWebViewDrop: true},
		SingleInstanceLock: &options.SingleInstanceLock{
			UniqueId: "com.hisokadrip.gobble",
			OnSecondInstanceLaunch: func(d options.SecondInstanceData) {
				if appCtx == nil {
					return
				}
				wruntime.WindowUnminimise(appCtx)
				wruntime.Show(appCtx)
				for _, a := range d.Args {
					if a != "" && a[0] != '-' {
						wruntime.EventsEmit(appCtx, "open", a)
						break
					}
				}
			},
		},
		OnStartup: func(ctx context.Context) {
			appCtx = ctx
			host.Emit = func(event string, data any) { wruntime.EventsEmit(ctx, event, data) }
			host.PickFile = func(title string) (string, error) {
				return wruntime.OpenFileDialog(ctx, wruntime.OpenDialogOptions{
					Title: title,
					Filters: []wruntime.FileFilter{
						{DisplayName: "Archives (*.zip, *.rar)", Pattern: "*.zip;*.rar;*.r00;*.exe"},
						{DisplayName: "All files", Pattern: "*.*"},
					},
				})
			}
			host.PickFolder = func(title, start string) (string, error) {
				return wruntime.OpenDirectoryDialog(ctx, wruntime.OpenDialogOptions{Title: title, DefaultDirectory: start, CanCreateDirectories: true})
			}
			host.Quit = func() { wruntime.Quit(ctx) }
			wruntime.OnFileDrop(ctx, func(x, y int, paths []string) {
				wruntime.EventsEmit(ctx, "drop", paths)
			})
		},
		OnBeforeClose: func(ctx context.Context) bool {
			if app.Running() {
				// Let the window ask first: zip jobs can resume, rar jobs can't.
				wruntime.EventsEmit(ctx, "confirm-close", nil)
				return true
			}
			return false
		},
		Bind: []interface{}{app},
		Windows: &windows.Options{
			Theme: windows.Dark,
			CustomTheme: &windows.ThemeSettings{
				DarkModeTitleBar:           windows.RGB(9, 9, 15),
				DarkModeTitleBarInactive:   windows.RGB(15, 15, 24),
				DarkModeTitleText:          windows.RGB(236, 236, 244),
				DarkModeTitleTextInactive:  windows.RGB(140, 142, 160),
				DarkModeBorder:             windows.RGB(52, 40, 80),
				DarkModeBorderInactive:     windows.RGB(26, 26, 36),
				LightModeTitleBar:          windows.RGB(9, 9, 15),
				LightModeTitleBarInactive:  windows.RGB(15, 15, 24),
				LightModeTitleText:         windows.RGB(236, 236, 244),
				LightModeTitleTextInactive: windows.RGB(140, 142, 160),
				LightModeBorder:            windows.RGB(52, 40, 80),
				LightModeBorderInactive:    windows.RGB(26, 26, 36),
			},
		},
	})
	if err != nil {
		println("Error:", err.Error())
	}
}
