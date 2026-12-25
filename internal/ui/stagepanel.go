package ui

import (
	"fmt"
	"time"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/canvas"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/layout"
	"fyne.io/fyne/v2/theme"
	"fyne.io/fyne/v2/widget"

	"tiramisu/internal/stage"
)

// stageFrameInterval paces the live view. Unchanged frames aren't redrawn.
const stageFrameInterval = 150 * time.Millisecond

// stagePanel is a read-only live view of the stage a terminal's Claude session
// is testing an app on. It follows the terminal, not one stage: when Claude
// restarts the app, the same tab shows the new one.
type stagePanel struct {
	ui    *UI
	owner string

	root   fyne.CanvasObject
	img    *canvas.Image
	status *widget.Label
	stop   *widget.Button

	watch chan struct{} // closed to end the running watcher; nil while hidden
}

func newStagePanel(u *UI, st *TabState) *stagePanel {
	p := &stagePanel{ui: u, owner: st.StageOwner}
	p.img = canvas.NewImageFromImage(nil)
	p.img.FillMode = canvas.ImageFillContain
	p.status = widget.NewLabel("")
	p.status.Truncation = fyne.TextTruncateEllipsis
	p.stop = widget.NewButtonWithIcon("Stop", theme.MediaStopIcon(), func() { u.app.StageClose(p.owner) })
	p.stop.Importance = widget.LowImportance
	bar := container.New(layout.NewBorderLayout(nil, nil, nil, p.stop), p.stop, p.status)
	p.root = container.NewBorder(bar, nil, nil, nil, p.img)
	p.showStage(nil)
	return p
}

func (p *stagePanel) Object() fyne.CanvasObject { return p.root }
func (p *stagePanel) focus()                    {}
func (p *stagePanel) persistState()             {}

func (p *stagePanel) onShow() {
	if p.watch != nil {
		return
	}
	p.watch = make(chan struct{})
	go p.follow(p.watch)
}

func (p *stagePanel) onHide() {
	if p.watch != nil {
		close(p.watch)
		p.watch = nil
	}
}

// onClose ends the stage: closing its tab is how the user dismisses it.
func (p *stagePanel) onClose() {
	p.onHide()
	p.ui.app.StageClose(p.owner)
}

// follow redraws the view until quit is closed.
func (p *stagePanel) follow(quit <-chan struct{}) {
	tick := time.NewTicker(stageFrameInterval)
	defer tick.Stop()
	var shown stage.Stage
	title := ""
	var last *stage.Frame
	for {
		s := p.ui.app.Stage(p.owner)
		if s != shown || s != nil && s.Title() != title {
			if shown, last, title = s, nil, ""; s != nil {
				title = s.Title()
			}
			p.update(quit, func() { p.showStage(s) })
		}
		if s != nil {
			if f, err := s.Capture(); err == nil && !f.Same(last) {
				last = f
				img := f.Image()
				p.update(quit, func() {
					p.img.Image = img
					p.img.Refresh()
				})
			}
		}
		select {
		case <-quit:
			return
		case <-tick.C:
		}
	}
}

// update runs fn on the UI goroutine unless the view was hidden meanwhile.
func (p *stagePanel) update(quit <-chan struct{}, fn func()) {
	p.ui.do(func() {
		select {
		case <-quit:
		default:
			fn()
		}
	})
}

func (p *stagePanel) showStage(s stage.Stage) {
	if s == nil {
		p.status.SetText("No app is running here. It appears when Claude opens one.")
		p.stop.Disable()
		return
	}
	w, h := s.Size()
	p.status.SetText(fmt.Sprintf("%s  ·  %d×%d  ·  view only", s.Title(), w, h))
	p.stop.Enable()
}

// showStageTab makes sure the stage of a terminal has a tab, right after the
// terminal's own and in the same session. It doesn't switch to it: the user
// may be typing.
func (u *UI) showStageTab(owner string) {
	u.mu.Lock()
	var view *sessionView
	at := 0
	for _, v := range u.views {
		for i, t := range v.tabs {
			if t.State.Type == "stage" && t.State.StageOwner == owner && !t.State.Stopped {
				u.mu.Unlock()
				return
			}
			if t.State.Type == "terminal" && paneTab(owner) == t.State.ID {
				view, at = v, i+1
			}
		}
	}
	u.mu.Unlock()
	if view == nil || view.stack == nil {
		return
	}

	view.tabCounter++
	st := &TabState{
		ID: generateTabID(view.tabCounter), Name: "Stage", Type: "stage",
		Mode: "build", Status: StatusIdle, StageOwner: owner,
	}
	tab := &Tab{State: st, content: newStagePanel(u, st)}
	tab.content.Object().Hide()
	view.stack.Add(tab.content.Object())
	u.mu.Lock()
	view.tabs = append(view.tabs[:at:at], append([]*Tab{tab}, view.tabs[at:]...)...)
	if view.active >= at {
		view.active++
	}
	u.mu.Unlock()
	u.refreshTabBar()
}

// paneTab is the tab a terminal pane id belongs to ("<tab>" or "<tab>/p<n>").
func paneTab(id string) string {
	for i := 0; i < len(id); i++ {
		if id[i] == '/' {
			return id[:i]
		}
	}
	return id
}
