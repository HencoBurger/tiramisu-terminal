package ui

import (
	"fmt"
	"os"
	"os/exec"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/dialog"
	"fyne.io/fyne/v2/theme"
	"fyne.io/fyne/v2/widget"

	"tiramisu/internal/app"
)

// idePanel is an editor tab: a file tree on the left, Neovim (hosted in a PTY
// bridge) on the right. The Go side also talks to nvim over msgpack-RPC to open
// files, track the buffer list for persistence, and reload external edits.
type idePanel struct {
	ui  *UI
	tab *TabState

	editor   *fyne.Container // border: toolbar + editorArea
	root     *fyne.Container // stack: editor + optional crash/loading overlay
	overlay  fyne.CanvasObject
	loading  fyne.CanvasObject // restore spinner (shown if boot takes a beat)
	loadStop func()            // stops the spinner animation
	nvimGone bool

	// Markdown view state: editorArea holds the terminal, a source/preview
	// split, or the preview alone depending on viewMode (see mdpreview.go).
	editorArea    *fyne.Container
	previewBox    *fyne.Container // mdDocument blocks; rebuilt by refreshPreview
	previewScroll *container.Scroll
	codeBtn       *widget.Button
	splitBtn      *widget.Button
	fullBtn       *widget.Button
	modeBox       *fyne.Container // view switcher; visible only for .md buffers

	// Display backend. By default the editor runs nvim --embed and renders it
	// directly via grideditor (nvim_ui_attach) — much faster, no emulator hacks.
	// TIRAMISU_PTY=1 falls back to hosting nvim in a PTY + fyne-io/terminal
	// widget (bridge). Exactly one of bridge/embed is non-nil.
	useEmbed bool
	embed    *grideditor

	bridge     *ptyBridge
	socket     string
	client     *app.NvimClient
	unsubWatch func()
	unsubExit  func()

	mu        sync.Mutex
	started   bool
	closed    bool
	dirtySet  map[string]bool
	bufOpen   map[string]bool
	activeBuf string
	viewMode  int // viewCode | viewSplit | viewFull

	// far is set when nvim is on another computer: this is one more screen of
	// it, and everything else is taken care of there (see remoteeditor.go).
	far bool
}

func newIDEPanel(u *UI, st *TabState) *idePanel {
	p := &idePanel{ui: u, tab: st, dirtySet: map[string]bool{}, bufOpen: map[string]bool{}}

	if _, err := exec.LookPath("nvim"); err != nil {
		p.root = container.NewStack(nvimMissingView())
		return p
	}

	// Editor is nvim-only: file navigation lives inside nvim via neo-tree +
	// telescope. No Fyne file tree / HSplit — one file UI, same process as code.
	// The embedded (nvim --embed + ui_attach) renderer is the default; set
	// TIRAMISU_PTY=1 to fall back to the legacy PTY + terminal-widget editor.
	if os.Getenv("TIRAMISU_PTY") == "" {
		if ge, err := newGridEditor(); err == nil {
			p.useEmbed = true
			p.embed = ge
			p.editorArea = container.NewStack(ge)
		} else {
			debugf("ide %s: grid editor init failed, falling back to PTY: %v", st.ID, err)
		}
	}
	if !p.useEmbed {
		p.bridge = newPTYBridge(u, st.ID)
		p.bridge.mouseCompat = true
		p.editorArea = container.NewStack(p.wrappedTerm())
	}
	p.editor = container.NewBorder(headerBar(p.buildToolbar()), nil, nil, nil, p.editorArea)
	p.root = container.NewStack(p.editor)
	return p
}

func (p *idePanel) Object() fyne.CanvasObject { return p.root }

func (p *idePanel) onShow() {
	if p.useEmbed {
		p.startEmbed()
		return
	}
	if p.bridge != nil {
		p.bridge.start(p.boot)
	}
}
func (p *idePanel) onHide() {}

func (p *idePanel) focus() {
	if p.useEmbed {
		if p.embed != nil {
			p.ui.win.Canvas().Focus(p.embed)
		}
		return
	}
	if p.bridge != nil {
		p.ui.win.Canvas().Focus(p.bridge.term)
	}
}

// startEmbed launches nvim --embed once and renders it via grideditor
// (nvim_ui_attach). Mirrors boot() for the embedded backend: the same RPC layer
// drives colorscheme, buffer restore, plugin bootstrap, and change reloads.
func (p *idePanel) startEmbed() {
	p.mu.Lock()
	if p.started || p.closed {
		p.mu.Unlock()
		return
	}
	p.started = true
	p.mu.Unlock()

	// Show a restore spinner if bringing nvim up + reopening files takes more
	// than a beat; fast loads never flash it. finish stops it once the previous
	// state is back (files reopened), before the background plugin bootstrap.
	loadTimer := time.AfterFunc(150*time.Millisecond, func() { p.ui.do(p.showLoading) })
	finish := func() {
		loadTimer.Stop()
		p.hideLoading()
	}

	go func() {
		rtp := p.ui.app.EnsureEditorTheme() // ~/.tiramisu/nvim — theme + plugins live here
		client, err := app.StartEmbeddedNvim(p.tab.ID, p.tab.WorkDir, rtp, p.embed.onRedraw, p.onBufEvent, p.onNvimExit)
		if err != nil {
			debugf("ide %s: embed nvim start failed: %v", p.tab.ID, err)
			finish()
			return
		}
		p.mu.Lock()
		p.client = client
		p.mu.Unlock()
		p.embed.attach(client)
		if err := client.ShareSize(p.embed.onTurn); err != nil {
			debugf("ide %s: share: %v", p.tab.ID, err)
		}

		// VSCode-like colors, unless the user's config sets a colorscheme.
		client.ApplyColorscheme(rtp, app.EditorThemeName)

		if len(p.tab.OpenFiles) > 0 {
			_ = client.RestoreBuffers(p.tab.OpenFiles, p.tab.ActiveFile)
		}
		finish()
		p.enableEditorPlugins(client)

		p.unsubWatch = p.ui.app.Bus.Subscribe("editor:file-changed", func(args []any) {
			if c := p.currentClient(); c != nil {
				c.Checktime()
			}
			p.refreshPreview()
		})
		_ = p.ui.app.WatchEditorFiles(p.tab.ID, p.tab.OpenFiles)
	}()
}

// boot launches nvim in the PTY with an RPC socket, then dials it to restore
// the buffer list and wire external-change reloads.
func (p *idePanel) boot(cols, rows int) {
	socket, err := app.NvimSocketPath(p.tab.ID)
	if err != nil {
		p.bridge.writePipe([]byte("\r\n\x1b[31mnvim socket error: " + err.Error() + "\x1b[0m\r\n"))
		return
	}
	p.socket = socket
	_ = os.Remove(socket)

	// Watch for the nvim process exiting (crash or :q) to show a restart banner.
	p.unsubExit = p.ui.app.Bus.Subscribe("terminal:exit", func(args []any) {
		if len(args) == 1 {
			if sid, _ := args[0].(string); sid == p.tab.ID {
				p.onNvimExit()
			}
		}
	})

	// --cmd 'set guicursor=' (runs before config) stops nvim from emitting the
	// DECSCUSR cursor-shape sequence (CSI Ps SP q), which the terminal widget
	// mis-parses — leaking a stray "q" on every mode change. The GUI terminal
	// draws its own cursor, so nvim's cursor shaping has no visual effect here.
	argv := []string{"nvim", "--cmd", "set guicursor=", "--listen", socket}
	// COLORTERM=truecolor lets nvim send exact 24-bit RGB (the widget renders
	// it) instead of falling back to 256-color, which our ANSI palette
	// override would otherwise shift — matching nvim's colorscheme faithfully.
	env := []string{"COLORTERM=truecolor"}
	if err := p.ui.app.TerminalStartCmd(p.tab.ID, cols, rows, p.tab.WorkDir, argv, env); err != nil {
		p.bridge.writePipe([]byte("\r\n\x1b[31mfailed to start nvim: " + err.Error() + "\x1b[0m\r\n"))
		return
	}

	go func() {
		client, err := app.DialNvim(socket, p.onBufEvent)
		if err != nil {
			debugf("ide %s: nvim RPC dial failed: %v", p.tab.ID, err)
			return
		}
		p.mu.Lock()
		p.client = client
		p.mu.Unlock()

		// VSCode-like colors, unless the user's config sets a colorscheme.
		client.ApplyColorscheme(p.ui.app.EnsureEditorTheme(), app.EditorThemeName)

		// Restore the user's open files first so they reappear promptly — the
		// plugin bootstrap below can block on a network clone on the very first
		// launch, and buffers shouldn't wait on that.
		if len(p.tab.OpenFiles) > 0 {
			_ = client.RestoreBuffers(p.tab.OpenFiles, p.tab.ActiveFile)
		}

		// Bootstrap the in-nvim file navigation (neo-tree + telescope). The
		// plugins ship inside the binary and are extracted on the first editor
		// launch — a fast local unpack, no network, no download wait. Runs here
		// (already off the UI goroutine) so nvim stays interactive meanwhile.
		p.enableEditorPlugins(client)
		p.unsubWatch = p.ui.app.Bus.Subscribe("editor:file-changed", func(args []any) {
			if c := p.currentClient(); c != nil {
				c.Checktime()
			}
			p.refreshPreview() // saves from nvim land here via the file watcher
		})
		_ = p.ui.app.WatchEditorFiles(p.tab.ID, p.tab.OpenFiles)
	}()
}

func (p *idePanel) currentClient() *app.NvimClient {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.client
}

// showLoading overlays a restore spinner on the editor. UI goroutine only
// (invoked via ui.do from the delay timer).
func (p *idePanel) showLoading() {
	p.mu.Lock()
	closed := p.closed
	p.mu.Unlock()
	if closed || p.loading != nil {
		return
	}
	p.loading, p.loadStop = newLoadingOverlay("Restoring editor…")
	p.root.Add(p.loading)
	p.root.Refresh()
}

// hideLoading removes the restore spinner if present. Safe from any goroutine.
func (p *idePanel) hideLoading() {
	p.ui.do(func() {
		if p.loading != nil {
			if p.loadStop != nil {
				p.loadStop()
				p.loadStop = nil
			}
			p.root.Remove(p.loading)
			p.loading = nil
			p.root.Refresh()
		}
	})
}

// enableEditorPlugins extracts (first run only) and loads the bundled neo-tree /
// telescope stack into the connected nvim, surfacing first-run progress in
// nvim's message line. Best-effort: if extraction fails (e.g. disk full) the
// editor still works, just without the tree/finder, and the reason is shown in
// nvim rather than failing the tab.
func (p *idePanel) enableEditorPlugins(client *app.NvimClient) {
	root, names, err := p.ui.app.EnsureEditorPlugins(func(msg string) { client.Notify(msg) })
	if err != nil {
		debugf("ide %s: editor plugins: %v", p.tab.ID, err)
		client.Notify("File tree unavailable: " + err.Error())
	}
	if root != "" && len(names) > 0 {
		if eerr := client.EnableEditorPlugins(root, names); eerr != nil {
			debugf("ide %s: enable editor plugins: %v", p.tab.ID, eerr)
		}
	}
}

// OpenAt opens path at a 1-based line — the agent/chat entry point.
func (p *idePanel) OpenAt(path string, line int) {
	if c := p.currentClient(); c != nil {
		go func() { _ = c.OpenFile(path, line) }()
	}
}

// onBufEvent updates the tracked buffer list from nvim autocmds so open files,
// the active file, and dirty state stay in sync for persistence and close.
func (p *idePanel) onBufEvent(event, file string, modified bool) {
	if file == "" {
		return
	}
	p.mu.Lock()
	switch event {
	case "BufAdd", "BufEnter":
		p.bufOpen[file] = true
		if event == "BufEnter" {
			p.activeBuf = file
		}
	case "BufDelete":
		delete(p.bufOpen, file)
		delete(p.dirtySet, file)
	}
	if modified {
		p.dirtySet[file] = true
	} else {
		delete(p.dirtySet, file)
	}
	files := sortedKeys(p.bufOpen)
	active := p.activeBuf
	p.mu.Unlock()

	p.tab.OpenFiles = files
	p.tab.ActiveFile = active
	_ = p.ui.app.WatchEditorFiles(p.tab.ID, files)
	p.ui.scheduleSave()
	if event == "BufEnter" {
		p.syncModeUI()
		p.refreshPreview()
	}
}

func (p *idePanel) persistState() {
	p.mu.Lock()
	if len(p.bufOpen) > 0 {
		p.tab.OpenFiles = sortedKeys(p.bufOpen)
		p.tab.ActiveFile = p.activeBuf
	}
	p.mu.Unlock()
}

// hasDirtyBuffers reports whether nvim has unsaved changes (best-effort; used by
// the close guard).
// hasUnsavedChanges reports unsaved editor buffers for the close prompt. It
// reads the autocmd-tracked dirty set only (never a synchronous RPC call), so
// it can't block the UI goroutine on an unresponsive nvim.
func (p *idePanel) hasUnsavedChanges() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return len(p.dirtySet) > 0
}

func (p *idePanel) onClose() {
	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		return
	}
	p.closed = true
	client := p.client
	p.mu.Unlock()

	if p.unsubWatch != nil {
		p.unsubWatch()
	}
	if p.unsubExit != nil {
		p.unsubExit()
	}
	_ = p.ui.app.WatchEditorFiles(p.tab.ID, nil)
	if client != nil {
		client.Quit(true)
		client.Close()
	}
	if p.bridge != nil {
		p.bridge.close()
	}
	if p.embed != nil {
		p.embed.close()
	}
	if p.socket != "" {
		_ = os.Remove(p.socket)
	}
}

// onNvimExit shows the crash/exit banner offering a restart.
func (p *idePanel) onNvimExit() {
	p.mu.Lock()
	if p.closed || p.nvimGone {
		p.mu.Unlock()
		return
	}
	p.nvimGone = true
	client := p.client
	p.client = nil
	p.mu.Unlock()

	if client != nil {
		client.Close()
	}
	p.ui.do(func() {
		p.overlay = nvimExitBanner(p.restart)
		p.root.Add(p.overlay)
		p.root.Refresh()
	})
}

// restart rebuilds nvim after an exit, reopening the last known buffer list.
func (p *idePanel) restart() {
	if p.useEmbed {
		p.restartEmbed()
		return
	}
	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		return
	}
	if p.unsubExit != nil {
		p.unsubExit()
		p.unsubExit = nil
	}
	if p.unsubWatch != nil {
		p.unsubWatch()
		p.unsubWatch = nil
	}
	old := p.bridge
	p.nvimGone = false
	p.started = false
	p.mu.Unlock()

	if old != nil {
		old.close()
	}
	p.ui.do(func() {
		if p.overlay != nil {
			p.root.Remove(p.overlay)
			p.overlay = nil
		}
		p.bridge = newPTYBridge(p.ui, p.tab.ID)
		p.bridge.mouseCompat = true
		p.applyViewMode() // rebuild the editor area around the new terminal
		p.bridge.start(p.boot)
		p.focus()
	})
}

// restartEmbed rebuilds the grid editor + embedded nvim after an exit.
func (p *idePanel) restartEmbed() {
	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		return
	}
	if p.unsubWatch != nil {
		p.unsubWatch()
		p.unsubWatch = nil
	}
	p.nvimGone = false
	p.started = false
	p.mu.Unlock()

	p.ui.do(func() {
		if p.overlay != nil {
			p.root.Remove(p.overlay)
			p.overlay = nil
		}
		if ge, err := newGridEditor(); err == nil { // fresh widget clears the old grid
			if p.embed != nil {
				p.embed.close()
			}
			p.embed = ge
		}
		p.applyViewMode() // rebuild the editor area around the new grid editor
		p.startEmbed()
		if t := p.ui.activeTab(); t != nil && t.State == p.tab {
			p.focus() // it may have been restarted from another computer
		}
	})
}

// buildToolbar is the editor's action strip: Run menu, go-to-line, the
// shortcuts popup, and the markdown view switcher (Code / Split / Preview;
// the active mode is highlighted).
func (p *idePanel) buildToolbar() *fyne.Container {
	filesBtn := widget.NewButtonWithIcon("Files", theme.FolderOpenIcon(), func() { p.pluginAction((*app.NvimClient).ToggleFileTree) })
	filesBtn.Importance = widget.LowImportance
	findBtn := widget.NewButtonWithIcon("Find file", theme.FileIcon(), func() { p.pluginAction((*app.NvimClient).FindFiles) })
	findBtn.Importance = widget.LowImportance
	openBtn := widget.NewButtonWithIcon("Open files", theme.ListIcon(), func() { p.pluginAction((*app.NvimClient).Buffers) })
	openBtn.Importance = widget.LowImportance
	searchBtn := widget.NewButtonWithIcon("Search", theme.SearchIcon(), p.startSearch)
	searchBtn.Importance = widget.LowImportance
	runBtn := widget.NewButtonWithIcon("Run", theme.MediaPlayIcon(), p.showRunMenu)
	runBtn.Importance = widget.LowImportance
	gotoBtn := widget.NewButtonWithIcon("Go to line", theme.MenuExpandIcon(), p.promptGotoLine)
	gotoBtn.Importance = widget.LowImportance
	helpBtn := widget.NewButtonWithIcon("", theme.HelpIcon(), p.showShortcutsPopup)
	helpBtn.Importance = widget.LowImportance
	p.codeBtn = widget.NewButtonWithIcon("Code", theme.DocumentCreateIcon(), func() { p.setViewMode(viewCode) })
	p.splitBtn = widget.NewButtonWithIcon("Split", theme.GridIcon(), func() { p.setViewMode(viewSplit) })
	p.fullBtn = widget.NewButtonWithIcon("Preview", theme.VisibilityIcon(), func() { p.setViewMode(viewFull) })
	if p.far { // the scripts and the preview need the files
		return container.NewHBox(filesBtn, findBtn, openBtn, searchBtn, gotoBtn, helpBtn)
	}
	p.styleModeButtons()
	p.modeBox = container.NewHBox(p.codeBtn, p.splitBtn, p.fullBtn)
	p.modeBox.Hide() // shown by syncModeUI once an .md buffer is active
	return container.NewHBox(filesBtn, findBtn, openBtn, searchBtn, runBtn, gotoBtn, helpBtn, p.modeBox)
}

// pluginAction runs an in-nvim navigation action (neo-tree/telescope) from a
// toolbar button. It focuses the terminal first so the tree/picker that opens
// takes keyboard input, then fires the RPC off the UI goroutine so the click
// never blocks on nvim.
func (p *idePanel) pluginAction(action func(*app.NvimClient)) {
	c := p.currentClient()
	if c == nil {
		return
	}
	p.focus()
	go action(c)
}

// promptGotoLine asks for a line number and jumps the editor there.
// startSearch runs project-wide search. With ripgrep installed that is
// telescope's live grep (incremental, fuzzy); without it telescope's live_grep
// aborts on a blocking "ripgrep is a required dependency" prompt, so we ask for
// the pattern up front and grep with git/grep instead.
func (p *idePanel) startSearch() {
	if p.far {
		if c := p.currentClient(); c != nil {
			go func() {
				have := c.HasRipgrep()
				p.ui.do(func() { p.search(have) })
			}()
		}
		return
	}
	p.search(app.HaveRipgrep())
}

func (p *idePanel) search(ripgrep bool) {
	if ripgrep {
		p.pluginAction((*app.NvimClient).LiveGrep)
		return
	}
	p.promptGrep()
}

// promptGrep is the no-ripgrep search: one pattern, results in the same
// telescope picker. Not incremental — that is what rg buys.
func (p *idePanel) promptGrep() {
	entry := widget.NewEntry()
	entry.SetPlaceHolder("Search text")
	showFormDialog(p.ui.win, "Search project", entry, func(ok bool) {
		if !ok {
			return
		}
		pattern := strings.TrimSpace(entry.Text)
		if pattern == "" {
			return
		}
		c := p.currentClient()
		if c == nil {
			return
		}
		p.focus()
		// Off the UI goroutine: the grep runs inside nvim and can take a moment
		// on a big tree.
		go func() {
			res, err := c.GrepProject(pattern)
			if err != nil {
				return
			}
			if res == "empty" {
				p.ui.do(func() {
					dialog.ShowInformation("Search",
						fmt.Sprintf("No matches for %q.\n\nInstall ripgrep for faster, incremental search.", pattern),
						p.ui.win)
				})
			}
		}()
	})
	p.ui.win.Canvas().Focus(entry)
}

func (p *idePanel) promptGotoLine() {
	entry := widget.NewEntry()
	entry.SetPlaceHolder("Line number")
	showFormDialog(p.ui.win, "Go to line", entry, func(ok bool) {
		if !ok {
			return
		}
		n, err := strconv.Atoi(strings.TrimSpace(entry.Text))
		if err != nil || n < 1 {
			return
		}
		if c := p.currentClient(); c != nil {
			go func() { _ = c.GotoLine(n) }()
		}
		p.focus()
	})
	p.ui.win.Canvas().Focus(entry)
}

// editorShortcutsMD documents the VS Code-style keymaps installed by DialNvim
// plus the app-level bindings — keep in sync with the lua setup in nvim.go.
const editorShortcutsMD = `This is real Neovim, so every vim key works. These are the
ones the app adds or rebinds, plus the vim keys worth knowing if you're new.

## Editing

- **Ctrl+S** — save
- **Ctrl+Z / Ctrl+Y** — undo / redo
- **Ctrl+/** — toggle comment
- **i** — start typing (insert mode), **Esc** — back to normal mode
- **Esc** first — normal mode is where all the keys below work

## Selecting text

- **v** then a motion — select characters: **h j k l** (left/down/up/right),
  **w** (word), **0** / **$** (start / end of line)
- **V** — select whole lines, then **j** / **k** to extend
- **Ctrl+A** — select the whole file
- **Mouse** — click to place the cursor, drag to select
- **Ctrl+C / Ctrl+X** — copy / cut the selection to the system clipboard
- **Ctrl+V** — paste. Note this replaces vim's visual-block, so **Ctrl+V**
  does not start a block selection here
- **y / d / p** — vim's own yank / delete / put still work

## Moving between the file tree and the code

- **Ctrl+B** — toggle the file tree; focus lands in the tree
- **Ctrl+W** then **l** — jump right, tree → code
- **Ctrl+W** then **h** — jump left, code → tree
- **Ctrl+W** then **j** / **k** — move down / up between split windows
- **Ctrl+W** then **v** / **s** — split the editor vertically / horizontally

## In the file tree

- **j / k** or click — move, **Enter** — open, **q** — close the tree
- **a** — new file next to the highlighted item (type the name, Enter).
  End it with **/** for a folder; ` + "`docs/notes.md`" + ` creates both
- **A** — new folder
- **r** rename, **d** delete, **c** copy, **m** move
- **y / x / p** — copy / cut / paste files between folders
- **R** — refresh, **?** — every tree key

## Files & search

- **Run** (toolbar) — package.json scripts for the project the file tree is
  on (the folder under its cursor, or the open file's), so in a workspace of
  several projects, move the tree onto one to run its scripts. The menu is
  headed by which package.json it found
- **Ctrl+P** — fuzzy-find files (telescope)
- **Ctrl+E** — switch between open files, most recent first
- **Search** (toolbar) — grep across the project. With ripgrep installed this is
  telescope's incremental live grep; without it you get a one-shot prompt backed
  by git/grep, with the hits in the same picker
- **Ctrl+F** — find in file (type pattern, Enter; then **n** / **N** for
  next / previous)
- **Ctrl+G** — open the command line (type a line number + Enter to jump there)
- **gg** / **G** — top / bottom of the file
- In any telescope picker: **Ctrl+N / Ctrl+P** or the arrows to move,
  **Enter** to open, **Esc** to close

## App

- **Ctrl+T** — new tab, **Ctrl+Shift+W** — close tab
- **Drag a tab** along the strip to reorder (or right-click → Move Left / Right)
- **Ctrl+Tab / Ctrl+Shift+Tab** — next / previous tab
- **Ctrl+1…9** — jump to tab
- **Ctrl+Shift+S** — switch session`

// showShortcutsPopup shows the editor shortcut cheat sheet.
func (p *idePanel) showShortcutsPopup() {
	md := widget.NewRichTextFromMarkdown(editorShortcutsMD)
	md.Wrapping = fyne.TextWrapWord
	d := dialog.NewCustom("Editor shortcuts", "Close", container.NewScroll(md), p.ui.win)
	d.Resize(fyne.NewSize(440, 480))
	d.Show()
}

// wrappedTerm wraps the terminal in a scroll proxy so the mouse wheel works:
// the upstream widget doesn't implement fyne.Scrollable, so wheel events fall
// through to the proxy, which feeds them to nvim as wheel keys over RPC.
func (p *idePanel) wrappedTerm() fyne.CanvasObject {
	return newTermScrollProxy(p.bridge.term, func(up bool) {
		c := p.currentClient()
		if c == nil {
			return
		}
		if up {
			c.Input("<ScrollWheelUp>")
		} else {
			c.Input("<ScrollWheelDown>")
		}
	})
}

// termScrollProxy renders its content unchanged but catches scroll events the
// content ignores.
type termScrollProxy struct {
	widget.BaseWidget
	content  fyne.CanvasObject
	onScroll func(up bool)
}

func newTermScrollProxy(content fyne.CanvasObject, onScroll func(up bool)) *termScrollProxy {
	t := &termScrollProxy{content: content, onScroll: onScroll}
	t.ExtendBaseWidget(t)
	return t
}

func (t *termScrollProxy) CreateRenderer() fyne.WidgetRenderer {
	return widget.NewSimpleRenderer(t.content)
}

func (t *termScrollProxy) Scrolled(ev *fyne.ScrollEvent) {
	if t.onScroll != nil && ev.Scrolled.DY != 0 {
		t.onScroll(ev.Scrolled.DY > 0)
	}
}

func nvimMissingView() fyne.CanvasObject {
	return container.NewCenter(container.NewVBox(
		widget.NewLabelWithStyle("Neovim not found", fyne.TextAlignCenter, fyne.TextStyle{Bold: true}),
		widget.NewLabel("Editor tabs require Neovim ≥ 0.9 on PATH."),
		widget.NewLabel("Install it (e.g. `sudo apt install neovim`) and reopen this tab."),
	))
}

func nvimExitBanner(onRestart func()) fyne.CanvasObject {
	return container.NewCenter(container.NewVBox(
		widget.NewLabelWithStyle("Neovim exited", fyne.TextAlignCenter, fyne.TextStyle{Bold: true}),
		widget.NewButtonWithIcon("Restart editor", theme.ViewRefreshIcon(), onRestart),
	))
}

func sortedKeys(m map[string]bool) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}
