package app

import (
	"fmt"
	"os"
	"os/exec"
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

	timeout time.Duration // of a call; 0 is nvimCallTimeout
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
	if err := configureClient(v, onBuf); err != nil {
		_ = v.Close()
		return nil, err
	}
	return c, nil
}

// editorSetupLua installs IDE presentation defaults and VS Code-style keymaps,
// applied after the user's config so the editor tab behaves like an IDE pane
// even with a vanilla nvim. guicursor is forced off because the (PTY) terminal
// widget mis-parses nvim's cursor-shape sequence and leaks a stray "q"; it is
// harmless under the ui_attach renderer, which draws its own cursor. The
// clipboard maps use the "+" register (needs xclip/wl-clipboard). Documented in
// the editor toolbar's Shortcuts popup — keep the two in sync.
const editorSetupLua = `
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
  -- Guard paste on non-modifiable buffers (neo-tree, help): pasting there
  -- otherwise raises a blocking E21 "Cannot make changes" hit-enter prompt.
  map('n', '<C-v>', function() if vim.bo.modifiable then vim.cmd('normal! "+p') end end, {silent=true})
  map('i', '<C-v>', '<C-r><C-o>+', {silent=true})
  map('n', '<C-_>', 'gcc', {remap=true, silent=true})
  map('v', '<C-_>', 'gc', {remap=true, silent=true})
  -- Same guard for a terminal/bracketed paste, which nvim routes through
  -- vim.paste -> nvim_put. Return false on a non-modifiable buffer so the
  -- paste is dropped instead of erroring.
  local orig_paste = vim.paste
  vim.paste = function(lines, phase)
    if not vim.bo.modifiable then return false end
    return orig_paste(lines, phase)
  end
  -- Put on a non-modifiable buffer (neo-tree, help) raises a blocking E21.
  -- Guard the put operators, and drop nvim's built-in right-click PopUp menu
  -- (its Paste/Cut/Delete items edit and would E21 when right-clicking the
  -- file tree; those items bypass keymaps because they use noremenu).
  for _, op in ipairs({'p', 'P', 'gp', 'gP'}) do
    map('n', op, function() return vim.bo.modifiable and op or '' end, {expr=true, silent=true})
  end
  pcall(vim.cmd, 'silent! aunmenu PopUp')
end)
return true`

// bufAutocmdLua notifies the Go side of buffer-list changes for real file
// buffers only (buftype ” — skips neo-tree/telescope/help/terminal scratch
// buffers so their names never land in the persisted open-file list).
const bufAutocmdLua = `
local chan = ...
vim.api.nvim_create_autocmd({'BufAdd','BufEnter','BufDelete','BufModifiedSet','BufWritePost'}, {
  callback = function(ev)
    local bt = ''
    pcall(function() bt = vim.bo[ev.buf].buftype end)
    if bt ~= '' then return end
    local ok, mod = pcall(function() return vim.bo[ev.buf].modified end)
    vim.rpcnotify(chan, 'tiramisu_buf', ev.event, ev.file or '', ok and mod or false)
  end,
})
return true`

// configureClient applies the IDE keymaps/options and installs the buffer-list
// autocmds on a freshly-connected nvim. Shared by the PTY (DialNvim) and the
// embedded (StartEmbeddedNvim) editor paths.
func configureClient(v *nvim.Nvim, onBuf func(event, file string, modified bool)) error {
	var kok bool
	_ = v.ExecLua(editorSetupLua, &kok)

	if onBuf != nil {
		if err := v.RegisterHandler("tiramisu_buf", func(event, file string, modified bool) {
			onBuf(event, file, modified)
		}); err != nil {
			return err
		}
		var ok bool
		if err := v.ExecLua(bufAutocmdLua, &ok, v.ChannelID()); err != nil {
			return err
		}
	}
	return nil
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
	timeout := c.timeout
	c.mu.Unlock()
	if timeout == 0 {
		timeout = nvimCallTimeout
	}

	done := make(chan error, 1)
	go func() { done <- fn(v) }()
	select {
	case err := <-done:
		if err != nil {
			c.markDead()
		}
		return err
	case <-time.After(timeout):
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

// editorPluginSetup loads the bundled neo-tree/telescope/devicons stack and
// configures it for the GUI terminal. It measures the user's baseline BEFORE
// touching packpath: prepending packpath alone makes our copies require-able,
// so checking afterwards would falsely look like the user already had the
// plugins and skip our setup().
//
// If the user's own config already provides neo-tree/telescope we leave their
// setup untouched (same courtesy as ApplyColorscheme) and only add the keymaps,
// so <C-b>/<C-p> work either way. Icons are Nerd Font glyphs (neo-tree's
// defaults + nvim-web-devicons); the GUI's glyph atlas renders them from a
// bundled Symbols Nerd Font when the UI font lacks them.
const editorPluginSetup = `
local root, names = ...
local had_nt = pcall(require, 'neo-tree')
local had_ts = pcall(require, 'telescope')
local had_di = pcall(require, 'nvim-web-devicons')
vim.opt.packpath:prepend(root)
for _, n in ipairs(names) do
  -- Add our bundled copy unless the user already had that plugin; deps
  -- (plenary/nui) are always added and packadd of a loaded package is a no-op.
  local user = ({['neo-tree.nvim']=had_nt, ['telescope.nvim']=had_ts, ['nvim-web-devicons']=had_di})[n]
  if user ~= true then pcall(vim.cmd.packadd, n) end
end
if not had_nt and pcall(require, 'neo-tree') then
  require('neo-tree').setup({
    close_if_last_window = true,
    popup_border_style = 'rounded',
    enable_git_status = true,
    enable_diagnostics = false,
    -- Icons are neo-tree's Nerd Font defaults + nvim-web-devicons per file
    -- type; the GUI's glyph atlas falls back to a bundled Symbols Nerd Font
    -- for those code points.
    default_component_configs = {
      indent = { with_markers = true, with_expanders = true },
      modified = { symbol = '●' },
    },
    window = { width = 30 },
    filesystem = {
      follow_current_file = { enabled = true },
      use_libuv_file_watcher = true,
      filtered_items = { visible = true, hide_dotfiles = false, hide_gitignored = false },
    },
  })
end
if not had_ts and pcall(require, 'telescope') then
  require('telescope').setup({
    defaults = {
      sorting_strategy = 'ascending',
      layout_strategy = 'flex',
      layout_config = { prompt_position = 'top' },
      prompt_prefix = '> ',
      selection_caret = '> ',
      entry_prefix = '  ',
      borderchars = { '─','│','─','│','┌','┐','┘','└' },
      file_ignore_patterns = { '%.git/', 'node_modules/' },
    },
    pickers = { find_files = { hidden = true } },
  })
end
pcall(function()
  local map = vim.keymap.set
  if pcall(require, 'neo-tree.command') then
    map('n', '<C-b>', function()
      require('neo-tree.command').execute({toggle=true, source='filesystem', position='left', reveal=true})
    end, {silent=true, desc='Toggle file tree'})
  end
  if pcall(require, 'telescope.builtin') then
    -- Normal mode only: leaving insert-mode <C-p> alone keeps keyword completion.
    map('n', '<C-p>', function() require('telescope.builtin').find_files() end,
      {silent=true, desc='Find files'})
    -- <C-e> is "open files" here (the VS Code quick-open key), costing nvim's
    -- scroll-down-one-line; <C-d> and the wheel still scroll.
    map('n', '<C-e>', function() require('telescope.builtin').buffers({sort_mru=true}) end,
      {silent=true, desc='Open files'})
  end
end)
return true`

// EnableEditorPlugins adds the app's nvim runtime root to packpath, loads the
// bundled neo-tree/telescope stack, configures it, and installs the file-tree /
// fuzzy-find keymaps. root/names come from App.EnsureEditorPlugins; a nil or
// empty set is a no-op (e.g. when the plugins failed to install).
func (c *NvimClient) EnableEditorPlugins(root string, names []string) error {
	if root == "" || len(names) == 0 {
		return nil
	}
	var ok bool
	return c.call(func(v *nvim.Nvim) error { return v.ExecLua(editorPluginSetup, &ok, root, names) })
}

// ToggleFileTree toggles the neo-tree filesystem sidebar (same as <C-b>). Used
// by the editor toolbar; a no-op if neo-tree isn't installed.
func (c *NvimClient) ToggleFileTree() {
	const lua = `pcall(function() require('neo-tree.command').execute({toggle=true, source='filesystem', position='left', reveal=true}) end) return true`
	var ok bool
	_ = c.call(func(v *nvim.Nvim) error { return v.ExecLua(lua, &ok) })
}

// TreeCursorDir reports the folder the file tree is on: the directory under
// neo-tree's cursor, or the parent of the file under it. Empty when the tree
// isn't showing (or neo-tree isn't installed), so callers fall back to the
// active buffer. The tree's own cursor line is used, not the current window's.
func (c *NvimClient) TreeCursorDir() string {
	const lua = `
local ok, manager = pcall(require, 'neo-tree.sources.manager')
if not ok then return '' end
local state = manager.get_state('filesystem')
if not state or not state.tree or not state.winid then return '' end
if not vim.api.nvim_win_is_valid(state.winid) then return '' end
local line = vim.api.nvim_win_get_cursor(state.winid)[1]
local got, node = pcall(state.tree.get_node, state.tree, line)
if not got or not node or not node.path then return state.path or '' end
if node.type == 'directory' then return node.path end
return vim.fn.fnamemodify(node.path, ':h')`
	var dir string
	if err := c.call(func(v *nvim.Nvim) error { return v.ExecLua(lua, &dir) }); err != nil {
		return ""
	}
	return dir
}

// FindFiles opens the telescope file picker (same as <C-p>). No-op without
// telescope. stopinsert first so it opens cleanly if nvim was in insert mode.
func (c *NvimClient) FindFiles() {
	const lua = `pcall(function() vim.cmd('stopinsert'); require('telescope.builtin').find_files() end) return true`
	var ok bool
	_ = c.call(func(v *nvim.Nvim) error { return v.ExecLua(lua, &ok) })
}

// Buffers opens telescope's open-buffer picker (same as <C-e>) — the editor's
// "what do I have open" switcher. Sorted most-recently-used so the previous
// file is the first hit. No-op without telescope.
//
// This is deliberately nvim's own buffer list rather than a host-side tab
// strip: nvim owns buffer state (splits, :bd, jumps), so mirroring it into a
// second interactive UI would mean keeping two sources of truth in sync.
func (c *NvimClient) Buffers() {
	const lua = `pcall(function() vim.cmd('stopinsert'); require('telescope.builtin').buffers({sort_mru=true}) end) return true`
	var ok bool
	_ = c.call(func(v *nvim.Nvim) error { return v.ExecLua(lua, &ok) })
}

// LiveGrep opens telescope's project-wide live grep. This one genuinely needs
// the ripgrep binary — unlike find_files, telescope's live_grep has no fallback
// chain and errors out with a blocking prompt when rg is absent. Callers must
// check HaveRipgrep first and use GrepProject otherwise.
func (c *NvimClient) LiveGrep() {
	const lua = `pcall(function() vim.cmd('stopinsert'); require('telescope.builtin').live_grep() end) return true`
	var ok bool
	_ = c.call(func(v *nvim.Nvim) error { return v.ExecLua(lua, &ok) })
}

// grepFallback runs a project-wide search without ripgrep and shows the hits in
// telescope's quickfix picker, so the result UI matches the rg path.
//
// grepprg is pointed at `git grep` inside a repository (fast, respects
// .gitignore) and plain recursive grep otherwise; both emit file:line:text,
// which is exactly vim's default grepformat. The pattern arrives already
// shell-escaped from Go.
const grepFallback = `
local pat = ...
vim.cmd('stopinsert')
local prg
if vim.fn.finddir('.git', '.;') ~= '' then
  prg = 'git grep --line-number --no-color -I -i -e'
else
  prg = 'grep -rnI -i --exclude-dir=.git --exclude-dir=node_modules'
end
local saved = vim.o.grepprg
vim.o.grepprg = prg
local ok = pcall(vim.cmd, 'silent grep! ' .. vim.fn.shellescape(pat))
vim.o.grepprg = saved
if not ok then return 'error' end
if vim.tbl_isempty(vim.fn.getqflist()) then return 'empty' end
pcall(function() require('telescope.builtin').quickfix() end)
return 'ok'`

// GrepProject searches the working directory for pattern without ripgrep and
// opens the matches in telescope's quickfix picker. Returns "ok", "empty" (no
// matches) or "error".
func (c *NvimClient) GrepProject(pattern string) (string, error) {
	if strings.TrimSpace(pattern) == "" {
		return "empty", nil
	}
	var res string
	err := c.call(func(v *nvim.Nvim) error { return v.ExecLua(grepFallback, &res, pattern) })
	return res, err
}

// HaveRipgrep reports whether the ripgrep binary is on PATH. nvim is started
// with the app's environment, so this is the same lookup its child processes
// do — note a shell alias or function named rg does not count, since telescope
// spawns the binary directly.
func HaveRipgrep() bool {
	_, err := exec.LookPath("rg")
	return err == nil
}

// Notify shows a short message in nvim's message area (used for first-run plugin
// install progress). Best-effort.
func (c *NvimClient) Notify(msg string) {
	const lua = `local m = ... ; pcall(vim.api.nvim_echo, {{m, 'Comment'}}, false, {}) return true`
	var ok bool
	_ = c.call(func(v *nvim.Nvim) error { return v.ExecLua(lua, &ok, msg) })
}

// Input feeds keys (nvim key notation, e.g. "<ScrollWheelUp>") into nvim.
func (c *NvimClient) Input(keys string) {
	_ = c.call(func(v *nvim.Nvim) error { _, err := v.Input(keys); return err })
}

// AttachUI attaches this connection as a UI (ext_linegrid) at the given grid
// size, so nvim streams "redraw" events to the handler registered on the
// connection. Used by the embedded (ui_attach) editor renderer.
func (c *NvimClient) AttachUI(cols, rows int) error {
	return c.call(func(v *nvim.Nvim) error {
		return v.AttachUI(cols, rows, map[string]interface{}{"ext_linegrid": true})
	})
}

// ResizeUI tells nvim the attached grid changed size.
func (c *NvimClient) ResizeUI(cols, rows int) error {
	return c.call(func(v *nvim.Nvim) error { return v.TryResizeUI(cols, rows) })
}

// InputMouse forwards a mouse action to the attached UI: button "left"/"right"/
// "middle"/"wheel" with action "press"/"drag"/"release" (or "up"/"down" for the
// wheel) at grid cell (row,col).
func (c *NvimClient) InputMouse(button, action, modifier string, row, col int) {
	_ = c.call(func(v *nvim.Nvim) error { return v.InputMouse(button, action, modifier, 0, row, col) })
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
