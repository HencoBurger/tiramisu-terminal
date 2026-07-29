package app

import (
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/neovim/go-client/nvim"
)

// TestNvimRPCIntegration boots a real headless nvim through the PTY layer, dials
// it over msgpack-RPC, and exercises OpenFile, the buffer-list autocmd
// notifications, DirtyBuffers, and Quit. Skipped when nvim is absent.
func TestNvimRPCIntegration(t *testing.T) {
	if _, err := exec.LookPath("nvim"); err != nil {
		t.Skip("nvim not installed")
	}
	t.Setenv("HOME", t.TempDir())
	t.Setenv("XDG_RUNTIME_DIR", t.TempDir())

	a := NewApp()
	// Drain PTY output so nvim never blocks on a full pty buffer.
	a.Bus.Subscribe("terminal:output", func([]any) {})

	sock, err := NvimSocketPath("itest")
	if err != nil {
		t.Fatalf("socket path: %v", err)
	}
	dir := t.TempDir()
	file := filepath.Join(dir, "hello.txt")
	if err := os.WriteFile(file, []byte("original\n"), 0644); err != nil {
		t.Fatal(err)
	}

	argv := []string{"nvim", "--headless", "--listen", sock, "-n", "-u", "NONE"}
	if err := a.TerminalStartCmd("itest", 80, 24, dir, argv, nil); err != nil {
		t.Fatalf("start nvim: %v", err)
	}
	defer a.TerminalStop("itest")

	var (
		mu     sync.Mutex
		events []string
	)
	client, err := DialNvim(sock, func(event, f string, modified bool) {
		mu.Lock()
		events = append(events, event+":"+filepath.Base(f))
		mu.Unlock()
	})
	if err != nil {
		t.Fatalf("dial nvim: %v", err)
	}
	defer client.Close()

	if !client.Alive() {
		t.Fatal("client not alive after dial")
	}

	if err := client.OpenFile(file, 0); err != nil {
		t.Fatalf("open file: %v", err)
	}
	// Give the autocmd notifications time to arrive.
	time.Sleep(300 * time.Millisecond)

	mu.Lock()
	gotEvents := append([]string{}, events...)
	mu.Unlock()
	if len(gotEvents) == 0 {
		t.Fatal("no buffer autocmd events received")
	}
	sawFile := false
	for _, e := range gotEvents {
		if e == "BufEnter:hello.txt" || e == "BufAdd:hello.txt" {
			sawFile = true
		}
	}
	if !sawFile {
		t.Fatalf("expected a Buf event for hello.txt, got %v", gotEvents)
	}

	// A freshly-opened, unmodified file must not be dirty.
	if dirty, err := client.DirtyBuffers(); err != nil {
		t.Fatalf("dirty buffers: %v", err)
	} else if len(dirty) != 0 {
		t.Fatalf("unexpected dirty buffers: %v", dirty)
	}

	// Pasting into a non-modifiable buffer (e.g. the neo-tree sidebar) must not
	// raise the blocking E21 "Cannot make changes" prompt — DialNvim's setup2
	// installs a modifiable guard on vim.paste and the <C-v> map.
	pasteGuard := `
local ok, err = pcall(function()
  vim.cmd('enew'); vim.bo.modifiable = false
  vim.api.nvim_paste('NOPE', true, -1)
end)
return (ok and '' or tostring(err))`
	var pasteErr string
	if err := client.v.ExecLua(pasteGuard, &pasteErr); err != nil {
		t.Fatalf("paste-guard exec: %v", err)
	}
	if pasteErr != "" {
		t.Fatalf("paste into non-modifiable buffer errored (guard missing): %s", pasteErr)
	}

	client.Quit(true) // best-effort; nvim closes the session as it exits
}

// TestApplyColorscheme verifies the bundled VSCode theme loads against a real
// nvim, and that a user's own colorscheme is left untouched.
func TestApplyColorscheme(t *testing.T) {
	if _, err := exec.LookPath("nvim"); err != nil {
		t.Skip("nvim not installed")
	}
	t.Setenv("HOME", t.TempDir())
	t.Setenv("XDG_RUNTIME_DIR", t.TempDir())

	a := NewApp()
	a.Bus.Subscribe("terminal:output", func([]any) {})
	sock, err := NvimSocketPath("themetest")
	if err != nil {
		t.Fatal(err)
	}
	argv := []string{"nvim", "--headless", "--listen", sock, "-n", "-u", "NONE"}
	if err := a.TerminalStartCmd("themetest", 80, 24, t.TempDir(), argv, nil); err != nil {
		t.Fatalf("start nvim: %v", err)
	}
	defer a.TerminalStop("themetest")

	client, err := DialNvim(sock, nil)
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	defer client.Close()

	rtp := a.EnsureEditorTheme()
	if rtp == "" {
		t.Fatal("EnsureEditorTheme wrote nothing")
	}
	if _, err := os.Stat(filepath.Join(rtp, "colors", EditorThemeName+".vim")); err != nil {
		t.Fatalf("theme file missing: %v", err)
	}

	// No user colorscheme → ours applies.
	client.ApplyColorscheme(rtp, EditorThemeName)
	var name string
	if err := client.call(func(v *nvim.Nvim) error { return v.Var("colors_name", &name) }); err != nil {
		t.Fatalf("read colors_name: %v", err)
	}
	if name != EditorThemeName {
		t.Fatalf("colors_name = %q, want %q", name, EditorThemeName)
	}

	// Simulate a user colorscheme, then confirm ApplyColorscheme leaves it.
	_ = client.call(func(v *nvim.Nvim) error { return v.SetVar("colors_name", "someuser") })
	client.ApplyColorscheme(rtp, EditorThemeName)
	_ = client.call(func(v *nvim.Nvim) error { return v.Var("colors_name", &name) })
	if name != "someuser" {
		t.Errorf("user colorscheme clobbered: got %q", name)
	}
}
