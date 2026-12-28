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

// remotePanel is a tab that shows a terminal of another computer, with a line
// above it while keys don't get through.
type remotePanel struct {
	ui     *UI
	tab    *TabState
	root   fyne.CanvasObject
	view   *termView // nil for what can't be shown
	notice *widget.Label
	strip  *fyne.Container
	closed bool

	connected bool // it has been
	refused   bool // by the other computer; see remoteView.sync
}

func newRemotePanel(u *UI, st *TabState) *remotePanel {
	p := &remotePanel{ui: u, tab: st}
	if st.RemoteType != "terminal" {
		p.root = placeholderBody("Chats and editors can't be opened from another computer yet.\nRun claude or nvim in a terminal instead.")
		return p
	}
	back := &remoteTerminal{link: st.Remote, tab: st.ID, status: func(connected, ended bool, problem string) {
		u.do(func() { p.showStatus(connected, ended, problem) })
	}}
	v, err := newTermViewOn(u, st.ID, back)
	if err != nil {
		p.root = placeholderBody(err.Error())
		return p
	}
	back.size = func() (int, int) {
		v.mu.Lock()
		defer v.mu.Unlock()
		return v.lastCols, v.lastRows
	}
	p.view = v
	p.notice = widget.NewLabel("Connecting…")
	p.notice.Truncation = fyne.TextTruncateEllipsis
	p.strip = container.NewStack(canvas.NewRectangle(theme.Color(theme.ColorNameHover)), p.notice)
	p.root = container.NewBorder(p.strip, nil, nil, nil, v)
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
func (p *remotePanel) onHide()                   {}
func (p *remotePanel) persistState()             {}

func (p *remotePanel) onShow() {
	if p.view != nil {
		p.view.start(nil)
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
	if p.view != nil {
		p.view.close()
	}
}

func (p *remotePanel) focus() {
	if p.view != nil {
		p.ui.win.Canvas().Focus(p.view)
	}
}
