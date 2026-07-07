package main

// Spike A of the Fyne migration (plan Phase 0, hard gate): validates that
// Neovim is fully usable inside the fyne-io/terminal widget, bridged over an
// external go-pty PTY — the exact architecture planned for the production
// terminal and IDE tabs — and that the msgpack-RPC channel works alongside the
// PTY (open-from-Go, buffer autocmd notifications).
//
// Manual checklist while it runs (~10 min of real editing):
//   - truecolor / syntax highlighting (:set termguicolors, open a .go file)
//   - keys: Esc, arrows, Ctrl-w splits, Alt combos, Tab completion
//   - mouse: click to move cursor, drag select, scroll wheel
//   - resize the window — nvim must reflow cleanly
//   - scroll through the 5k-line file (button below) at speed
//   - :terminal inside nvim
//   - RPC buttons must work and buf events must appear in the status line
//
// Throwaway code — deleted after the Phase 0 gate.

import (
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/app"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/widget"
	"github.com/aymanbagabas/go-pty"
	"github.com/fyne-io/terminal"
	"github.com/neovim/go-client/nvim"
)

func main() {
	log.SetFlags(log.Ltime)

	a := app.New()
	w := a.NewWindow("Spike A — nvim in fyne terminal")
	w.Resize(fyne.NewSize(1150, 780))

	status := widget.NewLabel("starting nvim…")

	sock := filepath.Join(os.TempDir(), fmt.Sprintf("spike-nvim-%d.sock", os.Getpid()))
	_ = os.Remove(sock)

	p, err := pty.New()
	if err != nil {
		log.Fatalf("pty: %v", err)
	}
	_ = p.Resize(120, 40)
	cmd := p.Command("nvim", "--listen", sock)
	cmd.Env = append(os.Environ(), "TERM=xterm-256color")
	if err := cmd.Start(); err != nil {
		log.Fatalf("starting nvim (is it installed?): %v", err)
	}

	term := terminal.New()

	// Forward widget size changes to the PTY so nvim reflows.
	cfgCh := make(chan terminal.Config, 4)
	term.AddListener(cfgCh)
	go func() {
		var rows, cols uint
		for cfg := range cfgCh {
			if cfg.Rows != rows || cfg.Columns != cols {
				rows, cols = cfg.Rows, cfg.Columns
				_ = p.Resize(int(cols), int(rows))
			}
		}
	}()

	// Bridge the external PTY into the widget (production architecture).
	go func() {
		if err := term.RunWithConnection(p, p); err != nil {
			log.Printf("terminal connection ended: %v", err)
		}
		fyne.Do(func() { status.SetText("nvim exited — close the window") })
	}()

	// RPC side-channel: connect once nvim creates the socket.
	var (
		rpcMu  sync.Mutex
		client *nvim.Nvim
	)
	rpc := func() *nvim.Nvim {
		rpcMu.Lock()
		defer rpcMu.Unlock()
		return client
	}
	setStatus := func(s string) {
		log.Print(s)
		fyne.Do(func() { status.SetText(s) })
	}
	go func() {
		deadline := time.Now().Add(10 * time.Second)
		for time.Now().Before(deadline) {
			if _, err := os.Stat(sock); err == nil {
				break
			}
			time.Sleep(100 * time.Millisecond)
		}
		c, err := nvim.Dial(sock)
		if err != nil {
			setStatus("RPC dial failed: " + err.Error())
			return
		}
		if err := c.RegisterHandler("spike_buf", func(event, file string, modified bool) {
			setStatus(fmt.Sprintf("buf event: %s %q modified=%v", event, file, modified))
		}); err != nil {
			setStatus("RPC handler: " + err.Error())
			return
		}
		lua := `
local chan = ...
vim.api.nvim_create_autocmd({'BufAdd','BufEnter','BufDelete','BufModifiedSet'}, {
  callback = function(ev)
    local ok, mod = pcall(function() return vim.bo[ev.buf].modified end)
    vim.rpcnotify(chan, 'spike_buf', ev.event, ev.file or '', ok and mod or false)
  end,
})
return 'ok'`
		var res string
		if err := c.ExecLua(lua, &res, c.ChannelID()); err != nil {
			setStatus("RPC autocmd setup failed: " + err.Error())
			return
		}
		rpcMu.Lock()
		client = c
		rpcMu.Unlock()
		setStatus(fmt.Sprintf("RPC connected (channel %d) — autocmds live", c.ChannelID()))
	}()

	rpcCmd := func(command string) {
		c := rpc()
		if c == nil {
			setStatus("RPC not connected yet")
			return
		}
		if err := c.Command(command); err != nil {
			setStatus("RPC error: " + err.Error())
		}
	}

	openSelf := widget.NewButton("Open main.go via RPC", func() {
		path, err := filepath.Abs("cmd/spike-nvim/main.go")
		if err != nil || !fileExists(path) {
			path, _ = filepath.Abs("main.go") // fallback if run from elsewhere
		}
		rpcCmd("edit " + path)
	})
	open5k := widget.NewButton("Open 5k-line file", func() {
		path := filepath.Join(os.TempDir(), "spike-5k.go")
		if !fileExists(path) {
			var b strings.Builder
			b.WriteString("package spike\n\n// generated scroll-test file\n")
			for i := 1; i <= 5000; i++ {
				fmt.Fprintf(&b, "func generatedFunc%04d() string { return \"line %d of the scroll test\" } // trailing comment %d\n", i, i, i)
			}
			_ = os.WriteFile(path, []byte(b.String()), 0644)
		}
		rpcCmd("edit " + path)
	})
	ping := widget.NewButton("RPC ping", func() {
		rpcCmd(`echo 'RPC OK from Go @ ' . strftime('%T')`)
	})

	w.SetContent(container.NewBorder(
		container.NewBorder(nil, nil, container.NewHBox(openSelf, open5k, ping), nil, status),
		nil, nil, nil,
		term,
	))
	w.SetOnClosed(func() {
		if c := rpc(); c != nil {
			_ = c.Close()
		}
		if cmd.Process != nil {
			_ = cmd.Process.Kill()
		}
		_ = p.Close()
		_ = cmd.Wait()
		_ = os.Remove(sock)
	})

	// Focus the terminal once the window is up so keys go straight to nvim.
	go func() {
		time.Sleep(300 * time.Millisecond)
		fyne.Do(func() { w.Canvas().Focus(term) })
	}()

	w.ShowAndRun()
}

func fileExists(p string) bool {
	st, err := os.Stat(p)
	return err == nil && st.Mode().IsRegular()
}
