package app

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/neovim/go-client/nvim"
)

// TestFileTreeShowsDevicons opens the file tree against a real nvim with the
// bundled plugins and checks the tree buffer carries Nerd Font icons: the
// nvim-web-devicons Go glyph (U+E627) next to main.go and neo-tree's default
// folder glyph. Guards the devicons pin + packadd order (devicons must be on
// the packpath before neo-tree renders) — without them the tree silently
// falls back to text.
func TestFileTreeShowsDevicons(t *testing.T) {
	if _, err := exec.LookPath("nvim"); err != nil {
		t.Skip("nvim not installed")
	}
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_RUNTIME_DIR", t.TempDir())

	a := NewApp()
	a.Bus.Subscribe("terminal:output", func([]any) {})

	root, names, err := a.EnsureEditorPlugins(nil)
	if err != nil {
		t.Fatalf("EnsureEditorPlugins: %v", err)
	}

	sock, err := NvimSocketPath("treetest")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "pkg"), 0755); err != nil {
		t.Fatal(err)
	}
	mainGo := filepath.Join(dir, "main.go")
	if err := os.WriteFile(mainGo, []byte("package main\n"), 0644); err != nil {
		t.Fatal(err)
	}

	argv := []string{"nvim", "--headless", "--listen", sock, "-n", "-u", "NONE"}
	if err := a.TerminalStartCmd("treetest", 120, 40, dir, argv, nil); err != nil {
		t.Fatalf("start nvim: %v", err)
	}
	defer a.TerminalStop("treetest")

	client, err := DialNvim(sock, func(string, string, bool) {})
	if err != nil {
		t.Fatalf("dial nvim: %v", err)
	}
	defer client.Close()

	if err := client.EnableEditorPlugins(root, names); err != nil {
		t.Fatalf("EnableEditorPlugins: %v", err)
	}
	if err := client.OpenFile(mainGo, 0); err != nil {
		t.Fatalf("open main.go: %v", err)
	}
	client.ToggleFileTree()

	deadline := time.Now().Add(10 * time.Second)
	var text string
	for {
		err := client.call(func(v *nvim.Nvim) error {
			return v.ExecLua(`
for _, b in ipairs(vim.api.nvim_list_bufs()) do
  if vim.api.nvim_buf_is_valid(b) and vim.bo[b].filetype == 'neo-tree' then
    return table.concat(vim.api.nvim_buf_get_lines(b, 0, -1, false), '\n')
  end
end
return ''`, &text)
		})
		if err != nil {
			t.Fatalf("query tree buffer: %v", err)
		}
		if strings.Contains(text, "main.go") {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("file tree never listed main.go; buffer:\n%s", text)
		}
		time.Sleep(200 * time.Millisecond)
	}
	if !strings.Contains(text, "") {
		t.Errorf("no Go devicon (U+E627) in the tree — devicons not loaded; buffer:\n%s", text)
	}
	if !strings.ContainsAny(text, "") {
		t.Errorf("no Nerd Font folder glyph in the tree; buffer:\n%s", text)
	}

	// TreeCursorDir: reveal left the cursor on main.go → its folder; moving
	// the tree's cursor onto the pkg/ node → that folder. The editor window
	// is current throughout, so this proves the tree's own cursor is read.
	if got := client.TreeCursorDir(); got != dir {
		t.Errorf("TreeCursorDir on main.go = %q, want %q", got, dir)
	}
	var moved bool
	err = client.call(func(v *nvim.Nvim) error {
		return v.ExecLua(`
local state = require('neo-tree.sources.manager').get_state('filesystem')
local lines = vim.api.nvim_buf_get_lines(state.bufnr, 0, -1, false)
for i, l in ipairs(lines) do
  if l:find('pkg', 1, true) then vim.api.nvim_win_set_cursor(state.winid, {i, 0}) return true end
end
return false`, &moved)
	})
	if err != nil || !moved {
		t.Fatalf("could not move the tree cursor onto pkg/: moved=%v err=%v", moved, err)
	}
	if got := client.TreeCursorDir(); got != filepath.Join(dir, "pkg") {
		t.Errorf("TreeCursorDir on pkg/ = %q, want %q", got, filepath.Join(dir, "pkg"))
	}
}
