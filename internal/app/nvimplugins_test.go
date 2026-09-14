package app

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

// TestEnsureEditorPluginsSkipsWhenPresent verifies the bootstrap is a no-op when
// every bundled plugin is already installed: it returns the runtime root and all
// names, reports no progress, and never disturbs existing dirs.
func TestEnsureEditorPluginsSkipsWhenPresent(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)

	a := NewApp()
	start := filepath.Join(home, ".tiramisu", "nvim", "pack", "tiramisu", "start")
	if err := os.MkdirAll(start, 0755); err != nil {
		t.Fatal(err)
	}
	// Pre-populate each plugin dir with a sentinel an extract would never write.
	for _, p := range editorPlugins {
		dir := filepath.Join(start, p.Name)
		if err := os.MkdirAll(dir, 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "SENTINEL"), []byte("keep"), 0644); err != nil {
			t.Fatal(err)
		}
	}

	progressed := false
	root, names, err := a.EnsureEditorPlugins(func(string) { progressed = true })
	if err != nil {
		t.Fatalf("EnsureEditorPlugins: %v", err)
	}
	if progressed {
		t.Error("progress reported even though everything was already installed")
	}
	if want := filepath.Join(home, ".tiramisu", "nvim"); root != want {
		t.Errorf("root = %q, want %q", root, want)
	}
	if len(names) != len(editorPlugins) {
		t.Fatalf("got %d names, want %d", len(names), len(editorPlugins))
	}
	for i, p := range editorPlugins {
		if names[i] != p.Name {
			t.Errorf("names[%d] = %q, want %q", i, names[i], p.Name)
		}
		if _, err := os.Stat(filepath.Join(start, p.Name, "SENTINEL")); err != nil {
			t.Errorf("%s sentinel gone — dir was re-extracted: %v", p.Name, err)
		}
	}
}

// TestEnsureEditorPluginsExtracts unpacks the embedded plugins into a fresh home
// and, if nvim is available, loads the extracted set through a real headless
// nvim — proving the bundled tarballs are complete and load on the 0.9.x
// baseline. Offline: everything ships in the binary.
func TestEnsureEditorPluginsExtracts(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)

	a := NewApp()
	root, names, err := a.EnsureEditorPlugins(nil)
	if err != nil {
		t.Fatalf("EnsureEditorPlugins: %v", err)
	}
	if len(names) != len(editorPlugins) {
		t.Fatalf("installed %d plugins, want %d", len(names), len(editorPlugins))
	}
	// Every plugin dir must have a lua/ tree (what require() loads from).
	for _, p := range editorPlugins {
		lua := filepath.Join(root, "pack", "tiramisu", "start", p.Name, "lua")
		if _, err := os.Stat(lua); err != nil {
			t.Errorf("%s: missing lua/ after extract: %v", p.Name, err)
		}
	}

	if _, err := exec.LookPath("nvim"); err != nil {
		t.Skip("nvim not installed — extraction verified, skipping load")
	}
	lua := `
local root = os.getenv('TIRAMISU_TEST_ROOT')
vim.opt.packpath:prepend(root)
for _, n in ipairs({'plenary.nvim','nui.nvim','nvim-web-devicons','neo-tree.nvim','telescope.nvim'}) do pcall(vim.cmd.packadd, n) end
assert(pcall(require, 'neo-tree'), 'neo-tree failed to load')
local di = require('nvim-web-devicons')
local icon = di.get_icon('main.go', 'go', { default = true })
assert(icon and #icon > 0, 'devicons returned no icon for main.go')
assert(require('telescope.builtin').find_files, 'telescope.builtin missing')
assert(require('telescope.builtin').buffers, 'telescope buffers picker missing')
-- The open-files switcher passes sort_mru; make sure this pin honours it
-- rather than silently ignoring the option.
local internal = io.open(root .. '/pack/tiramisu/start/telescope.nvim/lua/telescope/builtin/__internal.lua')
assert(internal, 'telescope __internal.lua not found')
local src = internal:read('a')
internal:close()
assert(src:find('opts.sort_mru', 1, true), 'telescope pin does not support sort_mru')
os.exit(0)`
	script := filepath.Join(home, "load.lua")
	if err := os.WriteFile(script, []byte(lua), 0644); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("nvim", "--headless", "-u", "NONE", "-i", "NONE", "-c", "luafile "+script, "-c", "qa!")
	cmd.Env = append(os.Environ(), "TIRAMISU_TEST_ROOT="+root)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("headless load failed: %v: %s", err, out)
	}
}
