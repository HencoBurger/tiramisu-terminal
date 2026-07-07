package ui

import (
	"encoding/base64"
	"io"
	"sync"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/container"
	"github.com/fyne-io/terminal"
)

// scrollbackEnabled is the kill-switch for best-effort scrollback replay.
// Raw-byte replay can garble full-screen apps (vim/htop), so it can be turned
// off wholesale.
var scrollbackEnabled = true

// maxRingBytes bounds the per-tab scrollback ring captured for replay.
const maxRingBytes = 256 * 1024

// terminalPanel bridges the fyne-io/terminal widget to the existing PTY layer
// in internal/app: PTY output arrives as "terminal:output" bus events, input
// goes back through App.TerminalInput, and resize through App.TerminalResize.
// The PTY's lifecycle (shell lookup, workDir, TERM, kill/reap) stays in Go.
type terminalPanel struct {
	ui  *UI
	tab *TabState

	term  *terminal.Terminal
	root  fyne.CanvasObject
	pipeW *io.PipeWriter
	pipeR *io.PipeReader
	cfgCh chan terminal.Config

	mu      sync.Mutex
	started bool
	closed  bool
	unsub   func()
	ring    []byte // scrollback capture (raw bytes, trimmed to maxRingBytes)
}

func newTerminalPanel(u *UI, st *TabState) *terminalPanel {
	t := &terminalPanel{ui: u, tab: st}
	t.term = terminal.New()
	t.pipeR, t.pipeW = io.Pipe()
	// Register the config listener BEFORE the widget is mounted: the first
	// layout resize fires onConfigure once, and the terminal widget drops that
	// notification (non-blocking send) if no listener is attached yet. The
	// buffered channel then holds it until start()'s loop drains it.
	t.cfgCh = make(chan terminal.Config, 16)
	t.term.AddListener(t.cfgCh)
	t.root = container.NewStack(t.term)
	return t
}

func (t *terminalPanel) Object() fyne.CanvasObject { return t.root }

func (t *terminalPanel) onShow() { t.start() }
func (t *terminalPanel) onHide() {}

func (t *terminalPanel) focus() {
	t.ui.win.Canvas().Focus(t.term)
}

func (t *terminalPanel) persistState() {} // terminal tabs persist only WorkDir/Type

// start lazily boots the PTY the first time the tab becomes visible (the widget
// must be laid out before it reports its column count).
func (t *terminalPanel) start() {
	t.mu.Lock()
	if t.started || t.closed {
		t.mu.Unlock()
		return
	}
	t.started = true
	t.mu.Unlock()

	// The widget reads PTY output from pipeR; input is written to the App.
	go func() {
		_ = t.term.RunWithConnection(&termInput{ui: t.ui, id: t.tab.ID}, t.pipeR)
	}()

	// First non-zero size boots the PTY at the real dimensions; later sizes resize it.
	go func() {
		booted := false
		for cfg := range t.cfgCh {
			if cfg.Columns == 0 || cfg.Rows == 0 {
				continue
			}
			if !booted {
				booted = true
				t.beginPTY(int(cfg.Columns), int(cfg.Rows))
			} else {
				_ = t.ui.app.TerminalResize(t.tab.ID, int(cfg.Columns), int(cfg.Rows))
			}
		}
	}()
}

// beginPTY subscribes to output, replays scrollback, then starts the shell.
func (t *terminalPanel) beginPTY(cols, rows int) {
	id := t.tab.ID
	t.unsub = t.ui.app.Bus.Subscribe("terminal:output", func(args []any) {
		if len(args) != 2 {
			return
		}
		sid, _ := args[0].(string)
		if sid != id {
			return
		}
		b64, _ := args[1].(string)
		data, err := base64.StdEncoding.DecodeString(b64)
		if err != nil {
			return
		}
		t.capture(data)
		_, _ = t.pipeW.Write(data)
	})

	// Best-effort scrollback: replay the saved buffer before live output flows.
	if scrollbackEnabled {
		if b64, err := t.ui.app.TerminalLoadScrollback(id); err == nil && b64 != "" {
			if data, err := base64.StdEncoding.DecodeString(b64); err == nil && len(data) > 0 {
				_, _ = t.pipeW.Write(data)
				_, _ = t.pipeW.Write([]byte("\r\n\x1b[2m— restored —\x1b[0m\r\n"))
			}
		}
	}

	debugf("term %s beginPTY cols=%d rows=%d", id, cols, rows)
	if err := t.ui.app.TerminalStart(id, cols, rows, t.tab.WorkDir); err != nil {
		_, _ = t.pipeW.Write([]byte("\r\n\x1b[31mfailed to start shell: " + err.Error() + "\x1b[0m\r\n"))
		return
	}

	// One-shot command (from the IDE run toolbar), injected as if typed.
	if cmd := t.tab.InitialCommand; cmd != "" {
		t.tab.InitialCommand = ""
		enc := base64.StdEncoding.EncodeToString([]byte(cmd + "\n"))
		_ = t.ui.app.TerminalInput(id, enc)
	}
}

// capture appends to the scrollback ring, trimming the oldest bytes.
func (t *terminalPanel) capture(data []byte) {
	t.mu.Lock()
	t.ring = append(t.ring, data...)
	if len(t.ring) > maxRingBytes {
		t.ring = t.ring[len(t.ring)-maxRingBytes:]
	}
	t.mu.Unlock()
}

func (t *terminalPanel) onClose() {
	t.mu.Lock()
	if t.closed {
		t.mu.Unlock()
		return
	}
	t.closed = true
	ring := append([]byte{}, t.ring...)
	unsub := t.unsub
	started := t.started
	t.mu.Unlock()

	if unsub != nil {
		unsub()
	}
	if started {
		_ = t.ui.app.TerminalStop(t.tab.ID)
	}
	// Persist best-effort scrollback for next launch (same .ansi path the Wails
	// app used, so cleanupOrphanScrollback keeps managing it).
	if scrollbackEnabled && len(ring) > 0 {
		_ = t.ui.app.TerminalSaveScrollback(t.tab.ID, base64.StdEncoding.EncodeToString(ring))
	}
	_ = t.pipeW.Close()
	_ = t.pipeR.Close()
}

// termInput adapts widget keystrokes to App.TerminalInput (base64 over the bus API).
type termInput struct {
	ui *UI
	id string
}

func (w *termInput) Write(p []byte) (int, error) {
	enc := base64.StdEncoding.EncodeToString(p)
	if err := w.ui.app.TerminalInput(w.id, enc); err != nil {
		return 0, err
	}
	return len(p), nil
}

func (w *termInput) Close() error { return nil }
