package main

// Fyne entry point for the pure-Go UI. Hosts the framework-free domain layer
// (internal/app) and drives it through internal/ui. At Phase 7 cutover this
// becomes the only entry point.

import (
	"context"
	_ "embed"
	"log"
	"os"

	"fyne.io/fyne/v2"
	fyneapp "fyne.io/fyne/v2/app"

	"tiramisu/internal/app"
	"tiramisu/internal/ui"
)

// appIcon is the window/taskbar icon. Setting it gives the app a real icon in
// the title bar and the dock; a full launcher-menu entry additionally needs a
// .desktop file (see `fyne package` in the README).
//
//go:embed build/appicon.png
var appIcon []byte

func main() {
	f, err := os.OpenFile("tiramisu-fyne.log", os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0644)
	if err == nil {
		log.SetOutput(f)
		defer f.Close()
	}

	a := app.NewApp()
	app.Startup(a, context.Background())

	fa := fyneapp.NewWithID("com.tiramisu.app")
	fa.Settings().SetTheme(ui.Theme())
	icon := fyne.NewStaticResource("appicon.png", appIcon)
	fa.SetIcon(icon)
	win := fa.NewWindow("Tiramisu")
	win.SetIcon(icon)
	win.Resize(fyne.NewSize(1400, 900))

	u := ui.New(fa, win, a)
	win.SetCloseIntercept(func() {
		u.Shutdown()
		win.Close()
	})
	u.Start()
}
