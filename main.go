package main

// Fyne entry point for the pure-Go UI. Hosts the framework-free domain layer
// (internal/app) and drives it through internal/ui. At Phase 7 cutover this
// becomes the only entry point.

import (
	"context"
	_ "embed"
	"fmt"
	"log"
	"os"
	"os/signal"
	"sync"
	"syscall"

	"fyne.io/fyne/v2"
	fyneapp "fyne.io/fyne/v2/app"

	"tiramisu/internal/app"
	"tiramisu/internal/stage"
	"tiramisu/internal/ui"
)

// appIcon is the window/taskbar icon. Setting it gives the app a real icon in
// the title bar and the dock; a full launcher-menu entry additionally needs a
// .desktop file (see `fyne package` in the README).
//
//go:embed build/appicon.png
var appIcon []byte

func main() {
	// The MCP server the Claude CLI starts. Before anything else: it must not
	// truncate the running window's log, and stdout carries the protocol.
	if len(os.Args) > 1 && os.Args[1] == "mcp" {
		if err := stage.ServeMCP(os.Stdin, os.Stdout); err != nil {
			fmt.Fprintln(os.Stderr, "tiramisu mcp:", err)
			os.Exit(1)
		}
		return
	}

	// A hook of the Claude CLI. It must never fail: that could get in Claude's way.
	if len(os.Args) > 1 && os.Args[1] == "hook" {
		if err := stage.ServeHook(os.Stdin, os.Stdout); err != nil && os.Getenv("TIRAMISU_HOOK_DEBUG") != "" {
			fmt.Fprintln(os.Stderr, "tiramisu hook:", err)
		}
		return
	}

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
	var once sync.Once
	shutdown := func() { once.Do(u.Shutdown) }
	win.SetCloseIntercept(func() {
		shutdown()
		win.Close()
	})
	// Fyne ends its loop on SIGINT and SIGTERM without closing the window; a
	// hangup is made to do the same.
	hup := make(chan os.Signal, 1)
	signal.Notify(hup, syscall.SIGHUP)
	go func() {
		<-hup
		fyne.Do(fa.Quit)
	}()
	u.Start()
	shutdown() // the loop ended some other way than closing the window
}
