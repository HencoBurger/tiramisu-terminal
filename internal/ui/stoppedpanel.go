package ui

import (
	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/theme"
	"fyne.io/fyne/v2/widget"
)

// stoppedPanel is the body of a stopped tab: the tab keeps its place and its
// saved state, but nothing runs behind it until Start (see UI.stopTab).
type stoppedPanel struct {
	root fyne.CanvasObject
}

func newStoppedPanel(u *UI, st *TabState) *stoppedPanel {
	msg := widget.NewLabel("This tab is stopped. Nothing is running in it.")
	msg.Importance = widget.LowImportance
	start := widget.NewButtonWithIcon("Start", theme.MediaPlayIcon(), func() {
		if t := u.tabForState(st); t != nil {
			u.startTab(t)
		}
	})
	return &stoppedPanel{root: container.NewCenter(container.NewVBox(msg, container.NewCenter(start)))}
}

func (p *stoppedPanel) Object() fyne.CanvasObject { return p.root }
func (p *stoppedPanel) onShow()                   {}
func (p *stoppedPanel) onHide()                   {}
func (p *stoppedPanel) onClose()                  {}
func (p *stoppedPanel) focus()                    {}
func (p *stoppedPanel) persistState()             {}

// sessionNameFor is the name of the running session that holds the tab, or ""
// if none does.
func (u *UI) sessionNameFor(st *TabState) string {
	u.mu.Lock()
	defer u.mu.Unlock()
	for _, v := range u.views {
		for _, t := range v.tabs {
			if t.State == st && v.session != nil {
				return v.session.Name
			}
		}
	}
	return ""
}

// notify sends a desktop notification about a tab, titled with the session
// the tab is in so it says where to look. Clicking it goes there (see
// revealTab). Safe from any goroutine.
func (u *UI) notify(st *TabState, body string) {
	title := u.sessionNameFor(st)
	if title == "" {
		title = "Tiramisu"
	}
	_ = u.app.NotifyAction(title, body, func() {
		u.do(func() { u.revealTab(st) })
	})
}

// revealTab brings a tab in front of the user: its session on screen, the tab
// selected, the window raised. A tab that has been closed since is ignored.
// UI goroutine only.
func (u *UI) revealTab(st *TabState) {
	u.mu.Lock()
	var view *sessionView
	idx := -1
	for _, v := range u.views {
		for i, t := range v.tabs {
			if t.State == st {
				view, idx = v, i
			}
		}
	}
	u.mu.Unlock()
	if view == nil || view.session == nil {
		return
	}
	u.selectSession(view.session.ID)
	u.setActive(idx)
	u.win.RequestFocus()
}

// tabForState finds the tab owning st in any running session.
func (u *UI) tabForState(st *TabState) *Tab {
	u.mu.Lock()
	defer u.mu.Unlock()
	for _, v := range u.views {
		for _, t := range v.tabs {
			if t.State == st {
				return t
			}
		}
	}
	return nil
}
