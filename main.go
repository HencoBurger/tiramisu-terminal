package main

// Wails entry point. During the Fyne migration this remains the shipping app;
// all Wails-specific code lives HERE so internal/app stays framework-free. The
// domain layer publishes events on app.Bus; this host forwards them to the
// webview via runtime.EventsEmit and injects the Wails implementations of the
// directory dialog and window title. Deleted at Phase 7 cutover.

import (
	"context"
	"embed"
	"log"
	"os"

	"github.com/wailsapp/wails/v2"
	"github.com/wailsapp/wails/v2/pkg/logger"
	"github.com/wailsapp/wails/v2/pkg/options"
	"github.com/wailsapp/wails/v2/pkg/options/assetserver"
	"github.com/wailsapp/wails/v2/pkg/options/linux"
	"github.com/wailsapp/wails/v2/pkg/runtime"

	"tiramisu/internal/app"
)

//go:embed all:frontend/dist
var assets embed.FS

//go:embed build/appicon.png
var appIcon []byte

// forwardedEvents are the domain events the webview listens on (EventsOn).
var forwardedEvents = []string{
	"agent:event",
	"session:event",
	"session:done",
	"terminal:output",
	"editor:file-changed",
}

func main() {
	f, err := os.OpenFile("tiramisu.log", os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0644)
	if err == nil {
		log.SetOutput(f)
		defer f.Close()
	}

	a := app.NewApp()

	err = wails.Run(&options.App{
		LogLevel:  logger.DEBUG,
		Title:     "Tiramisu",
		Width:     1400,
		Height:    900,
		MinWidth:  800,
		MinHeight: 600,
		AssetServer: &assetserver.Options{
			Assets: assets,
		},
		BackgroundColour: &options.RGBA{R: 30, G: 30, B: 30, A: 1},
		OnStartup: func(ctx context.Context) {
			app.Startup(a, ctx)
			for _, name := range forwardedEvents {
				event := name
				a.Bus.Subscribe(event, func(args []any) {
					runtime.EventsEmit(ctx, event, args...)
				})
			}
			a.Bus.Subscribe("window:set-title", func(args []any) {
				if len(args) == 1 {
					if title, ok := args[0].(string); ok {
						runtime.WindowSetTitle(ctx, title)
					}
				}
			})
			a.OpenDirDialog = func() (string, error) {
				return runtime.OpenDirectoryDialog(ctx, runtime.OpenDialogOptions{
					Title: "Select Working Directory",
				})
			}
		},
		OnShutdown: func(ctx context.Context) {
			app.Shutdown(a)
		},
		Linux: &linux.Options{
			Icon:        appIcon,
			ProgramName: "tiramisu",
		},
		Bind: []interface{}{
			a,
		},
	})

	if err != nil {
		println("Error:", err.Error())
	}
}
