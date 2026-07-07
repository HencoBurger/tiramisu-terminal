package ui

import "fyne.io/fyne/v2"

// terminalPanel is the terminal tab body. Phase 2 stub — the fyne-io/terminal
// bridge to the PTY layer arrives in Phase 3.
type terminalPanel struct {
	ui   *UI
	tab  *TabState
	root fyne.CanvasObject
}

func newTerminalPanel(u *UI, st *TabState) *terminalPanel {
	tp := &terminalPanel{ui: u, tab: st}
	tp.root = placeholderBody("Terminal: " + st.Name + "\n(coming in Phase 3)")
	return tp
}

func (t *terminalPanel) Object() fyne.CanvasObject { return t.root }
func (t *terminalPanel) onShow()                   {}
func (t *terminalPanel) onHide()                   {}
func (t *terminalPanel) onClose()                  {}
func (t *terminalPanel) focus()                    {}
func (t *terminalPanel) persistState()             {}
