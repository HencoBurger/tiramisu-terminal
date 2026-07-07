package ui

import (
	"encoding/base64"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/container"
)

// scrollbackEnabled is the kill-switch for best-effort scrollback replay.
// Raw-byte replay can garble full-screen apps (vim/htop), so it can be turned
// off wholesale.
var scrollbackEnabled = true

// maxRingBytes bounds the per-tab scrollback ring captured for replay.
const maxRingBytes = 256 * 1024

// terminalPanel is a shell tab: a PTY bridge plus best-effort scrollback.
type terminalPanel struct {
	ui     *UI
	tab    *TabState
	bridge *ptyBridge
	root   fyne.CanvasObject
}

func newTerminalPanel(u *UI, st *TabState) *terminalPanel {
	t := &terminalPanel{ui: u, tab: st}
	t.bridge = newPTYBridge(u, st.ID, scrollbackEnabled)
	t.root = container.NewStack(t.bridge.term)
	return t
}

func (t *terminalPanel) Object() fyne.CanvasObject { return t.root }
func (t *terminalPanel) onShow()                   { t.bridge.start(t.boot) }
func (t *terminalPanel) onHide()                   {}
func (t *terminalPanel) focus()                    { t.ui.win.Canvas().Focus(t.bridge.term) }
func (t *terminalPanel) persistState()             {}

// boot replays scrollback, starts the shell, and injects any one-shot command.
func (t *terminalPanel) boot(cols, rows int) {
	id := t.tab.ID
	if scrollbackEnabled {
		if b64, err := t.ui.app.TerminalLoadScrollback(id); err == nil && b64 != "" {
			if data, err := base64.StdEncoding.DecodeString(b64); err == nil && len(data) > 0 {
				t.bridge.writePipe(data)
				t.bridge.writePipe([]byte("\r\n\x1b[2m— restored —\x1b[0m\r\n"))
			}
		}
	}
	debugf("term %s boot cols=%d rows=%d", id, cols, rows)
	if err := t.ui.app.TerminalStart(id, cols, rows, t.tab.WorkDir); err != nil {
		t.bridge.writePipe([]byte("\r\n\x1b[31mfailed to start shell: " + err.Error() + "\x1b[0m\r\n"))
		return
	}
	if cmd := t.tab.InitialCommand; cmd != "" {
		t.tab.InitialCommand = ""
		_ = t.ui.app.TerminalInput(id, base64.StdEncoding.EncodeToString([]byte(cmd+"\n")))
	}
}

func (t *terminalPanel) onClose() {
	ring := t.bridge.snapshotRing()
	t.bridge.close()
	if scrollbackEnabled && len(ring) > 0 {
		_ = t.ui.app.TerminalSaveScrollback(t.tab.ID, base64.StdEncoding.EncodeToString(ring))
	}
}
