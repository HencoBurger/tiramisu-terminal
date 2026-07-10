package ui

import (
	"bytes"
	"encoding/base64"
	"io"
	"sync"
	"time"

	"github.com/fyne-io/terminal"
)

// ptyBridge connects a fyne-io/terminal widget to the internal/app PTY layer:
// PTY output arrives as "terminal:output" bus events (base64 → pipe → widget),
// keystrokes go back through App.TerminalInput, and widget resizes through
// App.TerminalResize. Both the terminal and IDE (nvim) panels build on it.
//
// The config listener is attached in the constructor, before the widget is
// mounted, because the widget drops its first onConfigure notification (a
// non-blocking send) if no listener is attached when the initial layout runs.
type ptyBridge struct {
	ui    *UI
	id    string
	term  *terminal.Terminal
	pipeR *io.PipeReader
	pipeW *io.PipeWriter
	cfgCh chan terminal.Config

	captureRing bool

	// mouseCompat rewrites mouse-tracking enables the widget doesn't know
	// (1002 button-event tracking, what nvim requests) into plain V200
	// tracking (1000, which it does), so clicks get reported to the app.
	// Set before start; used by the IDE (nvim) panel.
	mouseCompat bool

	// input is the widget→PTY keystroke adapter; panels may set its hooks
	// (paste interception, Enter tracking) before start.
	input *termInput

	// outputHook observes raw PTY output before it reaches the widget (e.g.
	// the OSC 133 command-finished scanner). Set before start; called on the
	// bus goroutine.
	outputHook func(data []byte)

	mu      sync.Mutex
	started bool
	closed  bool
	unsub   func()
	ring    []byte
}

// termInput adapts widget keystrokes to App.TerminalInput (base64 over the bus API).
type termInput struct {
	ui *UI
	id string

	// onIntercept may capture a write entirely (returns true) — the multiline
	// paste guard. onEnter observes command submissions (any write carrying a
	// line terminator) for the command-finished notifier. Both optional; set
	// before the bridge starts. Called on the widget's event goroutine — they
	// must not block.
	onIntercept func(p []byte) bool
	onEnter     func()
}

func (w *termInput) Write(p []byte) (int, error) {
	if w.onIntercept != nil && w.onIntercept(p) {
		return len(p), nil // captured (e.g. held for a paste confirmation)
	}
	if w.onEnter != nil && (bytes.IndexByte(p, '\r') >= 0 || bytes.IndexByte(p, '\n') >= 0) {
		w.onEnter()
	}
	if err := w.ui.app.TerminalInput(w.id, base64.StdEncoding.EncodeToString(p)); err != nil {
		return 0, err
	}
	return len(p), nil
}

func (w *termInput) Close() error { return nil }

func newPTYBridge(u *UI, id string, captureRing bool) *ptyBridge {
	b := &ptyBridge{ui: u, id: id, captureRing: captureRing}
	b.input = &termInput{ui: u, id: id}
	b.term = terminal.New()
	b.pipeR, b.pipeW = io.Pipe()
	b.cfgCh = make(chan terminal.Config, 16)
	b.term.AddListener(b.cfgCh)
	return b
}

// start begins the widget↔pipe loop and, on the first non-zero layout size,
// subscribes to output and invokes onBoot(cols, rows) exactly once. onBoot does
// the process-specific launch (TerminalStart vs TerminalStartCmd + nvim dial).
func (b *ptyBridge) start(onBoot func(cols, rows int)) {
	b.mu.Lock()
	if b.started || b.closed {
		b.mu.Unlock()
		return
	}
	b.started = true
	b.mu.Unlock()

	go func() {
		_ = b.term.RunWithConnection(b.input, b.pipeR)
	}()

	go func() {
		booted := false
		// Debounce PTY resizes: dragging the split fires a burst of sizes, and
		// each one is a winsize change that makes the child (nvim especially)
		// redraw its whole screen — so applying every intermediate size makes
		// it flash. Coalesce to the last size after the drag settles.
		var resizeTimer *time.Timer
		defer func() {
			if resizeTimer != nil {
				resizeTimer.Stop()
			}
		}()
		for cfg := range b.cfgCh {
			if cfg.Columns == 0 || cfg.Rows == 0 {
				continue
			}
			if !booted {
				booted = true
				b.subscribeOutput()
				onBoot(int(cfg.Columns), int(cfg.Rows))
				continue
			}
			cols, rows := int(cfg.Columns), int(cfg.Rows)
			if resizeTimer != nil {
				resizeTimer.Stop()
			}
			resizeTimer = time.AfterFunc(60*time.Millisecond, func() {
				_ = b.ui.app.TerminalResize(b.id, cols, rows)
			})
		}
	}()
}

// subscribeOutput routes PTY output for this session into the widget's pipe,
// teeing into the scrollback ring when enabled.
func (b *ptyBridge) subscribeOutput() {
	b.unsub = b.ui.app.Bus.Subscribe("terminal:output", func(args []any) {
		if len(args) != 2 {
			return
		}
		if sid, _ := args[0].(string); sid != b.id {
			return
		}
		b64, _ := args[1].(string)
		data, err := base64.StdEncoding.DecodeString(b64)
		if err != nil {
			return
		}
		if b.captureRing {
			b.capture(data)
		}
		if b.outputHook != nil {
			b.outputHook(data)
		}
		if b.mouseCompat {
			data = rewriteMouseModes(data)
		}
		_, _ = b.pipeW.Write(data)
	})
}

// rewriteMouseModes downgrades DECSET/DECRST 1002 to 1000 (see mouseCompat).
// Best-effort: a sequence split across output chunks is missed, but these
// arrive once at startup in practice.
func rewriteMouseModes(data []byte) []byte {
	if !bytes.Contains(data, []byte("[?1002")) {
		return data
	}
	data = bytes.ReplaceAll(data, []byte("\x1b[?1002h"), []byte("\x1b[?1000h"))
	return bytes.ReplaceAll(data, []byte("\x1b[?1002l"), []byte("\x1b[?1000l"))
}

// writePipe injects bytes directly into the widget (e.g. scrollback replay).
func (b *ptyBridge) writePipe(p []byte) { _, _ = b.pipeW.Write(p) }

func (b *ptyBridge) capture(data []byte) {
	b.mu.Lock()
	b.ring = append(b.ring, data...)
	if len(b.ring) > maxRingBytes {
		b.ring = b.ring[len(b.ring)-maxRingBytes:]
	}
	b.mu.Unlock()
}

func (b *ptyBridge) snapshotRing() []byte {
	b.mu.Lock()
	defer b.mu.Unlock()
	return append([]byte{}, b.ring...)
}

// close tears down the bridge: unsubscribe, stop the PTY, close the pipe. It
// does not persist the ring — the caller decides what to do with it.
func (b *ptyBridge) close() (started bool) {
	b.mu.Lock()
	if b.closed {
		b.mu.Unlock()
		return false
	}
	b.closed = true
	started = b.started
	unsub := b.unsub
	b.mu.Unlock()

	if unsub != nil {
		unsub()
	}
	if started {
		_ = b.ui.app.TerminalStop(b.id)
	}
	_ = b.pipeW.Close()
	_ = b.pipeR.Close()
	return started
}
