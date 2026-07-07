package ui

import (
	"os"
	"os/exec"
	"sort"
	"sync"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/container"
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

	tree     *widget.Tree
	editor   *fyne.Container // border: toolbar + terminal (terminal swapped on restart)
	split    *container.Split
	root     *fyne.Container // stack: split + optional crash overlay
	overlay  fyne.CanvasObject
	nvimGone bool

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
}

func newIDEPanel(u *UI, st *TabState) *idePanel {
	p := &idePanel{ui: u, tab: st, dirtySet: map[string]bool{}, bufOpen: map[string]bool{}}

	if _, err := exec.LookPath("nvim"); err != nil {
		p.root = container.NewStack(nvimMissingView())
		return p
	}

	root := st.WorkDir
	if root == "" {
		root = "."
	}
	p.tree = u.newFileTree(root, p.openInEditor)
	p.bridge = newPTYBridge(u, st.ID, false)
	p.editor = container.NewBorder(p.buildToolbar(), nil, nil, nil, p.bridge.term)
	p.split = container.NewHSplit(container.NewScroll(p.tree), p.editor)
	p.split.SetOffset(0.22)
	p.root = container.NewStack(p.split)
	return p
}

func (p *idePanel) Object() fyne.CanvasObject { return p.root }

func (p *idePanel) onShow() {
	if p.bridge != nil {
		p.bridge.start(p.boot)
	}
}
func (p *idePanel) onHide() {}

func (p *idePanel) focus() {
	if p.bridge != nil {
		p.ui.win.Canvas().Focus(p.bridge.term)
	}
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
	if err := p.ui.app.TerminalStartCmd(p.tab.ID, cols, rows, p.tab.WorkDir, argv, nil); err != nil {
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

		if len(p.tab.OpenFiles) > 0 {
			_ = client.RestoreBuffers(p.tab.OpenFiles, p.tab.ActiveFile)
		}
		p.unsubWatch = p.ui.app.Bus.Subscribe("editor:file-changed", func(args []any) {
			if c := p.currentClient(); c != nil {
				c.Checktime()
			}
		})
		_ = p.ui.app.WatchEditorFiles(p.tab.ID, p.tab.OpenFiles)
	}()
}

func (p *idePanel) currentClient() *app.NvimClient {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.client
}

// openInEditor opens a tree-selected file in nvim.
func (p *idePanel) openInEditor(path string) {
	if c := p.currentClient(); c != nil {
		_ = c.OpenFile(path, 0)
	}
}

// OpenAt opens path at a 1-based line — the agent/chat entry point.
func (p *idePanel) OpenAt(path string, line int) {
	if c := p.currentClient(); c != nil {
		_ = c.OpenFile(path, line)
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

// restart rebuilds the PTY bridge and nvim after an exit, reopening the last
// known buffer list.
func (p *idePanel) restart() {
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
		p.bridge = newPTYBridge(p.ui, p.tab.ID, false)
		p.editor.Objects[0] = p.bridge.term // border center is the first object
		p.editor.Refresh()
		p.bridge.start(p.boot)
		p.focus()
	})
}

// buildToolbar is the editor's action strip: Run menu + markdown preview toggle.
func (p *idePanel) buildToolbar() *fyne.Container {
	runBtn := widget.NewButtonWithIcon("Run", theme.MediaPlayIcon(), p.showRunMenu)
	runBtn.Importance = widget.LowImportance
	previewBtn := widget.NewButtonWithIcon("Preview .md", theme.DocumentIcon(), p.toggleMarkdownPreview)
	previewBtn.Importance = widget.LowImportance
	return container.NewHBox(runBtn, previewBtn)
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
