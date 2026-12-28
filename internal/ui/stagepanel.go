package ui

import (
	"fmt"
	"strings"
	"time"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/layout"
	"fyne.io/fyne/v2/theme"
	"fyne.io/fyne/v2/widget"

	"tiramisu/internal/app"
	"tiramisu/internal/stage"
)

// stageFrameInterval paces the live view. Unchanged frames aren't redrawn.
const stageFrameInterval = 150 * time.Millisecond

// stageHandsInterval is for when the user is using the stage themselves.
const stageHandsInterval = 40 * time.Millisecond

// stagePanel is a live view of the stage a terminal's Claude session is testing
// an app on. The user can take it over, and hand it back. It follows the terminal, not one stage: when Claude
// restarts the app, the same tab shows the new one.
type stagePanel struct {
	ui    *UI
	src   stageSource
	owner string

	root   *fyne.Container
	screen *stageScreen
	status *widget.Label
	bar    *fyne.Container
	take   *widget.Button // Take over, or Hand back
	stop   *widget.Button
	again  *widget.Button // Replay, or Back to live
	replay *stageReplay
	ask    *fyne.Container // what Claude wants the user to do
	asking *widget.Label
	no     *widget.Button

	side      *container.Scroll // the buttons next to the screen
	phone     *fyne.Container   // those among them for a phone
	phoneKeys []*widget.Button
	shot      *widget.Button
	size      *widget.Button // for what has no size of its own

	about string // the usual status line
	note  string // shown instead for a moment

	shown   stage.Stage
	control app.StageControl

	watch chan struct{} // closed to end the running watcher; nil while hidden
}

func newStagePanel(u *UI, st *TabState) *stagePanel {
	return newStagePanelOn(u, st.StageOwner, u.app)
}

func newStagePanelOn(u *UI, owner string, src stageSource) *stagePanel {
	p := &stagePanel{ui: u, src: src, owner: owner}
	p.screen = newStageScreen()
	p.status = widget.NewLabel("")
	p.status.Truncation = fyne.TextTruncateEllipsis
	p.stop = widget.NewButtonWithIcon("Stop", theme.MediaStopIcon(), func() { p.src.StageClose(p.owner) })
	p.stop.Importance = widget.LowImportance
	p.take = widget.NewButton("Take over", p.takeOrHandBack)
	p.replay = newStageReplay(u, p.owner)
	p.again = widget.NewButtonWithIcon("Replay", theme.HistoryIcon(), p.replayOrLive)
	p.again.Importance = widget.LowImportance
	buttons := container.NewHBox(p.again, p.take, p.stop)
	p.bar = container.New(layout.NewBorderLayout(nil, nil, nil, buttons), buttons, p.status)

	p.asking = widget.NewLabel("")
	p.asking.Wrapping = fyne.TextWrapWord
	p.no = widget.NewButton("No thanks", func() { go p.src.StageHandBack(p.owner) })
	noBox := container.NewVBox(p.no)
	p.ask = container.New(layout.NewBorderLayout(nil, nil, nil, noBox), noBox, p.asking)
	p.ask.Hide()
	side := p.newButtons()
	p.root = container.NewBorder(container.NewVBox(p.bar, p.ask), nil, nil, side, container.NewStack(p.screen, p.replay.root))
	p.showStage(nil)
	return p
}

func (p *stagePanel) Object() fyne.CanvasObject { return p.root }

func (p *stagePanel) focus() {
	if p.control.Taken {
		p.ui.win.Canvas().Focus(p.screen)
	}
}

func (p *stagePanel) persistState() {}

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
	p.replay.pause()
}

// onClose ends the stage: closing its tab is how the user dismisses it.
func (p *stagePanel) onClose() {
	p.onHide()
	p.screen.end(func() {})
	p.src.StageClose(p.owner)
	p.replay.end()
	p.src.StageForget(p.owner)
}

// follow redraws the view until quit is closed.
func (p *stagePanel) follow(quit <-chan struct{}) {
	tick := time.NewTimer(0)
	defer tick.Stop()
	var shown stage.Stage
	title := ""
	var control app.StageControl
	var last *stage.Frame
	recorded := 0
	for {
		s := p.src.Stage(p.owner)
		if s != shown || s != nil && s.Title() != title {
			if shown, last, title = s, nil, ""; s != nil {
				title = s.Title()
			}
			p.update(quit, func() { p.showStage(s) })
		}
		if v := p.src.StageReplayVersion(p.owner); v != recorded {
			recorded = v
			p.update(quit, func() {
				p.replay.refresh()
				p.refreshReplay()
			})
		}
		pace := stageFrameInterval
		if c := p.src.StageControl(p.owner); c != control {
			control = c
			p.update(quit, p.refreshControl)
		}
		if control.Taken {
			pace = stageHandsInterval
		}
		if s != nil {
			if f, err := s.Capture(); err == nil && !f.Same(last) {
				last = f
				img := f.Image()
				p.update(quit, func() {
					p.screen.show(img)
					if size := img.Bounds().Size(); size.X != p.screen.w || size.Y != p.screen.h {
						p.refreshControl() // the phone was turned
						p.screen.w, p.screen.h = size.X, size.Y
					}
				})
			}
		}
		tick.Reset(pace)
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
	p.shown = s
	p.refreshControl()
}

// refreshControl brings the panel in line with whose turn it is.
func (p *stagePanel) refreshControl() {
	s := p.shown
	was := p.control.Taken
	p.control = p.src.StageControl(p.owner)
	if s == nil {
		p.control = app.StageControl{}
	}
	if p.control.Taken {
		if p.replay.open() {
			p.showReplay(false)
		}
		p.screen.begin(func(in stage.Input) {
			if err := p.src.StageInput(p.owner, in); err != nil {
				debugf("[stage] input: %v", err)
			}
		})
	} else if was {
		p.screen.end(func() {})
	}
	p.take.SetText("Take over")
	p.take.Importance = widget.LowImportance
	if p.control.Taken {
		p.take.SetText("Hand back to Claude")
		p.take.Importance = widget.HighImportance
	} else if p.control.Ask != "" {
		p.take.Importance = widget.HighImportance
	}
	p.take.Refresh()
	p.refreshReplay()
	p.bar.Refresh() // its size has changed
	if p.control.Ask != "" {
		p.asking.SetText("Claude asks you to: " + p.control.Ask)
		if p.control.Taken {
			p.no.Hide()
		} else {
			p.no.Show()
		}
		p.ask.Show()
	} else {
		p.ask.Hide()
	}
	p.refreshButtons()
	if s == nil {
		p.screen.w, p.screen.h = 0, 0
		p.take.Disable()
		p.about = "No app is running here. It appears when Claude opens one."
		p.showStatus()
		p.stop.Disable()
		return
	}
	w, h := s.Size()
	p.screen.w, p.screen.h = w, h
	who := "Claude has control"
	if p.control.Taken {
		who = "You have control, Claude can't see this"
		if ph, ok := s.(interface{ Phone() bool }); ok && ph.Phone() {
			who += "  ·  Esc is Back, Home is Home"
		}
	}
	p.about = fmt.Sprintf("%s  ·  %s  ·  %d×%d", who, s.Title(), w, h)
	p.showStatus()
	p.take.Enable()
	p.stop.Enable()
}

func (p *stagePanel) showStatus() {
	if p.note != "" {
		p.status.SetText(p.note)
	} else if p.replay.open() {
		p.status.SetText("Replay of what Claude did, not live")
	} else {
		p.status.SetText(p.about)
	}
}

func (p *stagePanel) takeOrHandBack() {
	if p.control.Taken {
		p.take.Disable() // until it is done
		p.screen.end(func() { p.src.StageHandBack(p.owner) })
		return
	}
	if err := p.src.StageTakeOver(p.owner); err != nil {
		debugf("[stage] take over: %v", err)
		return
	}
	p.refreshControl()
	p.focus()
}

// refreshReplay updates the button; there is nothing to replay while the user
// has the stage, as they are using the picture.
func (p *stagePanel) refreshReplay() {
	if p.replay.open() {
		p.again.SetText("Back to live")
	} else {
		p.again.SetText("Replay")
	}
	if p.replay.open() || !p.control.Taken && p.src.StageReplayVersion(p.owner) != 0 {
		p.again.Enable()
	} else {
		p.again.Disable()
	}
	p.bar.Refresh() // its size may have changed
}

func (p *stagePanel) replayOrLive() { p.showReplay(!p.replay.open()) }

func (p *stagePanel) showReplay(on bool) {
	if on {
		p.screen.Hide()
		p.replay.begin()
	} else {
		p.replay.end()
		p.screen.Show()
	}
	p.refreshReplay()
	p.refreshButtons()
	p.showStatus()
}

// stageTab returns the tab that shows a terminal's stage, or nil.
func (u *UI) stageTab(owner string) *Tab {
	u.mu.Lock()
	defer u.mu.Unlock()
	for _, v := range u.views {
		for _, t := range v.tabs {
			if t.State.Type == "stage" && t.State.StageOwner == owner && !t.State.Stopped {
				return t
			}
		}
	}
	return nil
}

// noteStageControl marks the tab of a stage where Claude waits for the user.
func (u *UI) noteStageControl(owner string) {
	t := u.stageTab(owner)
	if t == nil {
		return
	}
	status := StatusIdle
	if c := u.app.StageControl(owner); c.Ask != "" {
		status = StatusWaiting
	}
	t.State.mu.Lock()
	changed := t.State.Status != status
	t.State.Status = status
	t.State.mu.Unlock()
	if changed {
		u.refreshTabBar()
	}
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
			if view == v && at == i && t.State.Type == "stage" && paneTab(t.State.StageOwner) == paneTab(owner) {
				at = i + 1 // after its other stages
			}
		}
	}
	u.mu.Unlock()
	if view == nil || view.stack == nil {
		return
	}

	name := "Stage"
	if n := app.StageName(owner); n != "" {
		name += " " + n
	}
	view.tabCounter++
	st := &TabState{
		ID: generateTabID(view.tabCounter), Name: name, Type: "stage",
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

// paneTab is the tab that a terminal pane ("<tab>" or "<tab>/p<n>") or a stage of
// one ("<pane>" or "<pane>#<name>") belongs to.
func paneTab(id string) string {
	if i := strings.IndexAny(id, "/#"); i >= 0 {
		return id[:i]
	}
	return id
}
