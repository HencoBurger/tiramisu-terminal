package ui

import "fyne.io/fyne/v2"

// idePanel is the IDE tab body. Phase 2 stub — the file tree + nvim split
// arrives in Phase 4.
type idePanel struct {
	ui   *UI
	tab  *TabState
	root fyne.CanvasObject
}

func newIDEPanel(u *UI, st *TabState) *idePanel {
	ip := &idePanel{ui: u, tab: st}
	ip.root = placeholderBody("Editor: " + st.Name + "\n(coming in Phase 4)")
	return ip
}

func (p *idePanel) Object() fyne.CanvasObject { return p.root }
func (p *idePanel) onShow()                   {}
func (p *idePanel) onHide()                   {}
func (p *idePanel) onClose()                  {}
func (p *idePanel) focus()                    {}
func (p *idePanel) persistState()             {}
