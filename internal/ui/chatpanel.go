package ui

import (
	"fyne.io/fyne/v2"
)

// chatPanel is the chat tab body. Phase 2 stub — the full message list, input
// bar, parsers, forms and meters arrive in Phase 5.
type chatPanel struct {
	ui   *UI
	tab  *TabState
	root fyne.CanvasObject
}

func newChatPanel(u *UI, st *TabState) *chatPanel {
	cp := &chatPanel{ui: u, tab: st}
	cp.root = placeholderBody("Chat: " + st.Name + "\n(coming in Phase 5)")
	return cp
}

func (c *chatPanel) Object() fyne.CanvasObject { return c.root }
func (c *chatPanel) onShow()                   {}
func (c *chatPanel) onHide()                   {}
func (c *chatPanel) onClose()                  {}
func (c *chatPanel) focus()                    {}
func (c *chatPanel) persistState()             {}
func (c *chatPanel) refresh()                  {}
