package app

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/neovim/go-client/nvim"
)

// NvimClient wraps an msgpack-RPC connection to an embedded nvim instance (the
// one hosted in an editor tab's terminal). All calls are time-boxed and a
// failure marks the client dead rather than blocking the UI.
type NvimClient struct {
	mu   sync.Mutex
	v    *nvim.Nvim
	dead bool
}

const nvimCallTimeout = 3 * time.Second

// NvimSocketPath returns the per-tab RPC socket path, preferring
// $XDG_RUNTIME_DIR/tiramisu (fast tmpfs) and falling back to ~/.tiramisu/run.
func NvimSocketPath(tabID string) (string, error) {
	if tabID == "" || strings.ContainsAny(tabID, "/\\") || strings.Contains(tabID, "..") {
		return "", fmt.Errorf("invalid tab id %q", tabID)
	}
	base := os.Getenv("XDG_RUNTIME_DIR")
	if base != "" {
		base = filepath.Join(base, "tiramisu")
	} else {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", err
		}
		base = filepath.Join(home, ".tiramisu", "run")
	}
	if err := os.MkdirAll(base, 0700); err != nil {
		return "", err
	}
	return filepath.Join(base, "nvim-"+tabID+".sock"), nil
}

// DialNvim waits for the socket to appear, connects, and installs the buffer-
// list autocmds that push updates to onBuf (event, file, modified). It retries
// dialing for up to ~5s so it can race nvim's startup.
func DialNvim(socket string, onBuf func(event, file string, modified bool)) (*NvimClient, error) {
	deadline := time.Now().Add(5 * time.Second)
	var v *nvim.Nvim
	for {
		if _, err := os.Stat(socket); err == nil {
			c, derr := nvim.Dial(socket)
			if derr == nil {
				v = c
				break
			}
		}
		if time.Now().After(deadline) {
			return nil, fmt.Errorf("nvim RPC not reachable at %s", socket)
		}
		time.Sleep(100 * time.Millisecond)
	}

	c := &NvimClient{v: v}

	// IDE presentation defaults and VS Code-style keymaps, applied after the
	// user's config so the editor tab behaves like an IDE pane even with a
	// vanilla nvim. guicursor is forced off because the terminal widget
	// mis-parses nvim's cursor-shape sequence and leaks a stray "q" (cursor
	// shaping has no visual effect in this GUI terminal anyway). The clipboard
	// maps use the "+" register, which needs a provider (xclip/wl-clipboard).
	// The maps are documented in the editor toolbar's Shortcuts popup — keep
	// the two in sync.
	const setup2 = `
pcall(function()
  vim.o.termguicolors = true
  vim.o.number = true
  vim.o.cursorline = true
  vim.o.mouse = 'a'
  vim.o.scrolloff = 3
  vim.o.guicursor = ''
  local map = vim.keymap.set
  map({'n','i','v'}, '<C-s>', '<cmd>write<cr>', {silent=true})
  map({'n','i'}, '<C-z>', '<cmd>undo<cr>', {silent=true})
  map({'n','i'}, '<C-y>', '<cmd>redo<cr>', {silent=true})
  map('n', '<C-f>', '/')
  map('i', '<C-f>', '<Esc>/')
  map('n', '<C-g>', ':')
  map('i', '<C-g>', '<Esc>:')
  map({'n','i'}, '<C-a>', '<Esc>ggVG')
  map('v', '<C-c>', '"+y', {silent=true})
  map('v', '<C-x>', '"+d', {silent=true})
  map('n', '<C-v>', '"+p', {silent=true})
  map('i', '<C-v>', '<C-r><C-o>+', {silent=true})
  map('n', '<C-_>', 'gcc', {remap=true, silent=true})
  map('v', '<C-_>', 'gc', {remap=true, silent=true})
end)
return true`
	var kok bool
	_ = v.ExecLua(setup2, &kok)

	if onBuf != nil {
		if err := v.RegisterHandler("tiramisu_buf", func(event, file string, modified bool) {
			onBuf(event, file, modified)
		}); err != nil {
			_ = v.Close()
			return nil, err
		}
		const setup = `
local chan = ...
vim.api.nvim_create_autocmd({'BufAdd','BufEnter','BufDelete','BufModifiedSet','BufWritePost'}, {
  callback = function(ev)
    local ok, mod = pcall(function() return vim.bo[ev.buf].modified end)
    vim.rpcnotify(chan, 'tiramisu_buf', ev.event, ev.file or '', ok and mod or false)
  end,
})
return true`
		var ok bool
		if err := v.ExecLua(setup, &ok, v.ChannelID()); err != nil {
			_ = v.Close()
			return nil, err
		}
	}
	return c, nil
}

// call runs fn against the connection with a timeout, marking the client dead on
// error so callers can degrade gracefully.
func (c *NvimClient) call(fn func(*nvim.Nvim) error) error {
	c.mu.Lock()
	if c.dead || c.v == nil {
		c.mu.Unlock()
		return fmt.Errorf("nvim client is not connected")
	}
	v := c.v
	c.mu.Unlock()

	done := make(chan error, 1)
	go func() { done <- fn(v) }()
	select {
	case err := <-done:
		if err != nil {
			c.markDead()
		}
		return err
	case <-time.After(nvimCallTimeout):
		c.markDead()
		return fmt.Errorf("nvim RPC timed out")
	}
}

func (c *NvimClient) markDead() {
	c.mu.Lock()
	c.dead = true
	c.mu.Unlock()
}

// Alive reports whether the RPC connection is still usable.
func (c *NvimClient) Alive() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return !c.dead && c.v != nil
}

// escape returns a filename escaped for use in an nvim ex command.
func (c *NvimClient) escape(path string) string {
	var esc string
	if err := c.call(func(v *nvim.Nvim) error { return v.Call("fnameescape", &esc, path) }); err != nil || esc == "" {
		return path
	}
	return esc
}

// OpenFile edits path in nvim, optionally jumping to a 1-based line (line<=0
// skips). One RPC round-trip: escaping and the cursor jump happen server-side
// in Lua (the old path did a separate fnameescape call before the edit). Call
// off the UI goroutine — it blocks on the RPC.
func (c *NvimClient) OpenFile(path string, line int) error {
	const lua = `
local path, line = ...
vim.cmd.edit(vim.fn.fnameescape(path))
if line and line > 0 then
  pcall(vim.api.nvim_win_set_cursor, 0, {line, 0})
end
return true`
	var ok bool
	return c.call(func(v *nvim.Nvim) error { return v.ExecLua(lua, &ok, path, line) })
}

// RestoreBuffers re-opens a saved buffer list, activating active last.
func (c *NvimClient) RestoreBuffers(openFiles []string, active string) error {
	for _, f := range openFiles {
		if f == "" || f == active {
			continue
		}
		esc := c.escape(f)
		_ = c.call(func(v *nvim.Nvim) error { return v.Command("badd " + esc) })
	}
	if active != "" {
		return c.OpenFile(active, 0)
	}
	return nil
}

// ApplyColorscheme adds rtpDir to nvim's runtimepath and applies the named
// colorscheme — but only when the user hasn't set their own (so anyone with a
// colorscheme in their config is left untouched). Runs after the user config,
// so g:colors_name reflects their choice by now.
func (c *NvimClient) ApplyColorscheme(rtpDir, name string) {
	if rtpDir == "" || name == "" {
		return
	}
	const lua = `
local rtp, name = ...
vim.opt.runtimepath:prepend(rtp)
local cur = vim.g.colors_name
if cur == nil or cur == '' or cur == 'default' then
  pcall(vim.cmd.colorscheme, name)
end
return true`
	var ok bool
	_ = c.call(func(v *nvim.Nvim) error { return v.ExecLua(lua, &ok, rtpDir, name) })
}

// Input feeds keys (nvim key notation, e.g. "<ScrollWheelUp>") into nvim.
func (c *NvimClient) Input(keys string) {
	_ = c.call(func(v *nvim.Nvim) error { _, err := v.Input(keys); return err })
}

// GotoLine jumps the current window to a 1-based line and centers the view.
func (c *NvimClient) GotoLine(line int) error {
	if line < 1 {
		line = 1
	}
	return c.call(func(v *nvim.Nvim) error {
		return v.Command(fmt.Sprintf("normal! %dGzz", line))
	})
}

// Checktime asks nvim to reload externally-changed buffers (autoread), never
// clobbering unsaved ones.
func (c *NvimClient) Checktime() {
	_ = c.call(func(v *nvim.Nvim) error { return v.Command("silent! checktime") })
}

type bufInfo struct {
	Name    string `msgpack:"name"`
	Changed int    `msgpack:"changed"`
}

// DirtyBuffers returns the file names of listed buffers with unsaved changes.
func (c *NvimClient) DirtyBuffers() ([]string, error) {
	var infos []bufInfo
	err := c.call(func(v *nvim.Nvim) error {
		return v.Call("getbufinfo", &infos, map[string]interface{}{"buflisted": 1})
	})
	if err != nil {
		return nil, err
	}
	var dirty []string
	for _, b := range infos {
		if b.Changed == 1 && b.Name != "" {
			dirty = append(dirty, b.Name)
		}
	}
	return dirty, nil
}

// Quit asks nvim to exit (force discards unsaved changes). Best-effort: nvim
// closes the RPC session as it exits, so the command's response typically never
// arrives — that disconnect is success, not failure.
func (c *NvimClient) Quit(force bool) {
	cmd := "qa"
	if force {
		cmd = "qa!"
	}
	_ = c.call(func(v *nvim.Nvim) error { return v.Command(cmd) })
}

// Close tears down the RPC connection (does not stop the nvim process).
func (c *NvimClient) Close() {
	c.mu.Lock()
	v := c.v
	c.v = nil
	c.dead = true
	c.mu.Unlock()
	if v != nil {
		_ = v.Close()
	}
}
