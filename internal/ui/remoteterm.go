package ui

import (
	"sync"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/canvas"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/theme"
	"fyne.io/fyne/v2/widget"

	"tiramisu/internal/remote"
)

// remoteTabType is the type of a tab that shows one of another computer.
const remoteTabType = "remote"

// remoteTerminal is a terminal of another computer, behind a termView. Closing
// the view leaves it running.
type remoteTerminal struct {
	link   *remote.Link
	tab    string
	size   func() (cols, rows int)
	status func(connected, ended bool, problem string)

	mu       sync.Mutex // held during calls to the view
	detached bool
	term     *remote.Terminal
}

func (r *remoteTerminal) start(_ func(), output func([]byte, bool), sized func(int, int, bool)) {
	call := func(f func()) {
		r.mu.Lock()
		defer r.mu.Unlock()
		if !r.detached {
			f()
		}
	}
	r.term = r.link.Attach(r.tab, remote.TermSink{
		Output: func(data []byte, reset bool) { call(func() { output(data, reset) }) },
		Sized:  func(cols, rows int, mine bool) { call(func() { sized(cols, rows, mine) }) },
		Status: r.status,
	})
	r.term.Start(r.size())
}

func (r *remoteTerminal) input(b []byte) {
	if r.term != nil {
		r.term.Input(b)
	}
}

// reply drops the answers: the emulator over there gives them.
func (r *remoteTerminal) reply([]byte) {}

func (r *remoteTerminal) resize(cols, rows int) {
	if r.term != nil {
		r.term.Resize(cols, rows)
	}
}

func (r *remoteTerminal) detach() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.detached = true
}

func (r *remoteTerminal) close() {
	if r.term != nil {
		r.term.Close()
	}
}

// remoteBody is what a remotePanel shows of a tab, according to its type.
type remoteBody interface {
	Object() fyne.CanvasObject
	show() // connects, unless it is already
	hide()
	close() // disconnects; what runs in the tab goes on
	focus()
}

type remoteTermBody struct {
	ui   *UI
	view *termView
}

func (b remoteTermBody) Object() fyne.CanvasObject { return b.view }
func (b remoteTermBody) show()                     { b.view.start(nil) }
func (b remoteTermBody) hide()                     {}
func (b remoteTermBody) close()                    { b.view.close() }
func (b remoteTermBody) focus()                    { b.ui.win.Canvas().Focus(b.view) }

// remotePanel is a tab that shows one of another computer, with a line above it
// while what the user does doesn't get through.
type remotePanel struct {
	ui     *UI
	tab    *TabState
	root   fyne.CanvasObject
	body   remoteBody // nil for what can't be shown
	view   *termView  // of a terminal
	notice *widget.Label
	strip  *fyne.Container
	closed bool

	connected bool // it has been
	refused   bool // by the other computer; see remoteView.sync
}

func newRemotePanel(u *UI, st *TabState) *remotePanel {
	p := &remotePanel{ui: u, tab: st}
	status := func(connected, ended bool, problem string) {
		u.do(func() { p.showStatus(connected, ended, problem) })
	}
	var err error
	switch st.RemoteType {
	case "terminal":
		back := &remoteTerminal{link: st.Remote, tab: st.ID, status: status}
		if p.view, err = newTermViewOn(u, st.ID, back); err == nil {
			v := p.view
			back.size = func() (int, int) {
				v.mu.Lock()
				defer v.mu.Unlock()
				return v.lastCols, v.lastRows
			}
			p.body = remoteTermBody{u, v}
		}
	case "ide":
		var ed *idePanel
		if ed, err = newRemoteEditor(u, st); err == nil {
			p.body = &remoteEditor{idePanel: ed, status: status}
		}
	case "stage":
		p.body = newRemoteStage(u, st, status)
	default:
		p.root = placeholderBody("Chat tabs can't be opened from another computer.\nRun claude in a terminal instead.")
		return p
	}
	if err != nil {
		p.root = placeholderBody(err.Error())
		return p
	}
	p.notice = widget.NewLabel("Connecting…")
	p.notice.Truncation = fyne.TextTruncateEllipsis
	p.strip = container.NewStack(canvas.NewRectangle(theme.Color(theme.ColorNameHover)), p.notice)
	p.root = container.NewBorder(p.strip, nil, nil, nil, p.body.Object())
	return p
}

// showStatus tells the user why keys don't get through, or nothing if they do.
func (p *remotePanel) showStatus(connected, ended bool, problem string) {
	switch {
	case p.closed:
		return
	case connected:
		p.connected = true
		p.strip.Hide()
	case ended && problem == "":
		p.notice.SetText("This terminal has ended.")
		p.strip.Show()
	case ended:
		p.refused = true
		p.notice.SetText(problem)
		p.strip.Show()
	case !p.connected:
		p.notice.SetText("Connecting… " + problem)
	default:
		p.notice.SetText("Reconnecting… What you type is not sent. " + problem)
		p.strip.Show()
	}
	p.root.Refresh()
}

func (p *remotePanel) Object() fyne.CanvasObject { return p.root }
func (p *remotePanel) persistState()             {}

func (p *remotePanel) onShow() {
	if p.body != nil {
		p.body.show()
	}
	p.tab.mu.Lock()
	seen := p.tab.Status == StatusDone || p.tab.Status == StatusError
	if seen {
		p.tab.Status = StatusIdle
	}
	p.tab.mu.Unlock()
	if seen {
		go p.tab.Remote.Seen(p.tab.ID)
		p.ui.refreshTabBar()
	}
}

func (p *remotePanel) onClose() {
	p.closed = true
	if p.body != nil {
		p.body.close()
	}
}

func (p *remotePanel) focus() {
	if p.body != nil {
		p.body.focus()
	}
}

func (p *remotePanel) onHide() {
	if p.body != nil {
		p.body.hide()
	}
}
