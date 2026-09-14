package app

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/neovim/go-client/nvim"
)

// TestBuffersOpensTelescopePicker drives the open-files switcher end to end
// against a real nvim with the bundled plugins loaded: two files open, then
// Buffers() must actually put a telescope prompt on screen.
//
// Asserting on the prompt matters because Buffers() wraps its lua in pcall (so
// a missing telescope is a no-op rather than an error) — a test that only
// checked for a nil error would pass even if the picker never opened.
func TestBuffersOpensTelescopePicker(t *testing.T) {
	if _, err := exec.LookPath("nvim"); err != nil {
		t.Skip("nvim not installed")
	}
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_RUNTIME_DIR", t.TempDir())

	a := NewApp()
	a.Bus.Subscribe("terminal:output", func([]any) {}) // drain so nvim never blocks

	root, names, err := a.EnsureEditorPlugins(nil)
	if err != nil {
		t.Fatalf("EnsureEditorPlugins: %v", err)
	}

	sock, err := NvimSocketPath("buftest")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	var files []string
	for _, name := range []string{"one.txt", "two.txt"} {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte(name+"\n"), 0644); err != nil {
			t.Fatal(err)
		}
		files = append(files, p)
	}

	argv := []string{"nvim", "--headless", "--listen", sock, "-n", "-u", "NONE"}
	if err := a.TerminalStartCmd("buftest", 120, 40, dir, argv, nil); err != nil {
		t.Fatalf("start nvim: %v", err)
	}
	defer a.TerminalStop("buftest")

	client, err := DialNvim(sock, func(string, string, bool) {})
	if err != nil {
		t.Fatalf("dial nvim: %v", err)
	}
	defer client.Close()

	if err := client.EnableEditorPlugins(root, names); err != nil {
		t.Fatalf("EnableEditorPlugins: %v", err)
	}
	for _, f := range files {
		if err := client.OpenFile(f, 0); err != nil {
			t.Fatalf("open %s: %v", f, err)
		}
	}

	client.Buffers()

	// Telescope builds its window on a scheduled callback, so poll briefly.
	deadline := time.Now().Add(10 * time.Second)
	for {
		var ft string
		err := client.call(func(v *nvim.Nvim) error {
			return v.ExecLua(`
for _, b in ipairs(vim.api.nvim_list_bufs()) do
  if vim.api.nvim_buf_is_valid(b) and vim.bo[b].filetype == 'TelescopePrompt' then
    return 'TelescopePrompt'
  end
end
return ''`, &ft)
		})
		if err != nil {
			t.Fatalf("query buffers: %v", err)
		}
		if ft == "TelescopePrompt" {
			return // picker is open
		}
		if time.Now().After(deadline) {
			t.Fatal("no TelescopePrompt buffer — the open-files picker never opened")
		}
		time.Sleep(200 * time.Millisecond)
	}
}
