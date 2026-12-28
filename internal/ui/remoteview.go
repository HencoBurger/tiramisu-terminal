package ui

import (
	"strings"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/dialog"

	"tiramisu/internal/app"
	"tiramisu/internal/remote"
)

// remoteView ties a sessionView to a session of another computer. The tabs
// follow the ones over there; closing one only takes it off this screen.
type remoteView struct {
	ui      *UI
	link    *remote.Link
	session string // its id over there
	view    *sessionView
	hidden  map[string]bool // by id: the tabs the user closed here
	want    string          // the tab to select once it is there
}

const remoteIDPrefix = "remote:"

// remoteViewID is the id of the session here, distinct from those of this
// computer and of others.
func remoteViewID(link *remote.Link, session string) string {
	return remoteIDPrefix + link.Computer().Key + ":" + session
}

// openView shows a session of another computer. It reports whether id is one.
func (r *remoteAccess) openView(id string) bool {
	if r == nil || !strings.HasPrefix(id, remoteIDPrefix) {
		return false
	}
	u := r.ui
	if v := u.viewFor(id); v != nil {
		v.remote.hidden = map[string]bool{}
		v.remote.sync()
		u.showView(v)
		return true
	}
	link, s := r.find(id)
	if link == nil {
		return true // gone since the drawer was drawn
	}
	rv := &remoteView{ui: u, link: link, session: s.ID, hidden: map[string]bool{}}
	v := u.newView(&app.WindowSession{ID: id, Name: s.Name, Color: s.Color}, rv)
	rv.view = v
	rv.sync()
	u.showView(v)
	u.refreshTabBar()
	return true
}

// find looks up a session of another computer by its id here.
func (r *remoteAccess) find(id string) (*remote.Link, remote.Session) {
	for _, l := range r.links {
		st, _, _ := l.State()
		for _, s := range st.Sessions {
			if remoteViewID(l, s.ID) == id {
				return l, s
			}
		}
	}
	return nil, remote.Session{}
}

// sync brings the tabs up to date with the other computer. UI goroutine.
func (r *remoteView) sync() {
	st, connected, _ := r.link.State()
	if !connected {
		return
	}
	var s *remote.Session
	for i := range st.Sessions {
		if st.Sessions[i].ID == r.session {
			s = &st.Sessions[i]
		}
	}
	u, v := r.ui, r.view
	if s == nil {
		u.stopSession(v) // deleted
		return
	}
	if v.session.Name != s.Name || v.session.Color != s.Color {
		u.mu.Lock()
		v.session.Name, v.session.Color = s.Name, s.Color
		u.mu.Unlock()
		v.applyColor()
		if v == u.sessionView {
			u.win.SetTitle(s.Name)
		}
	}

	there := map[string]remote.Tab{}
	for _, t := range s.Tabs {
		there[t.ID] = t
	}
	have := map[string]bool{}
	for _, t := range append([]*Tab{}, v.tabs...) {
		now, ok := there[t.State.ID]
		if !ok {
			r.drop(t)
			continue
		}
		have[now.ID] = true
		r.update(t, now)
		// Let back in: the terminal had given up.
		if p, ok := t.content.(*remotePanel); ok && p.refused {
			u.swapContent(t, newRemotePanel(u, t.State))
			p.onClose()
		}
	}
	for _, t := range s.Tabs {
		if have[t.ID] || r.hidden[t.ID] {
			continue
		}
		state := &TabState{ID: t.ID, Name: t.Name, Type: remoteTabType, Remote: r.link, RemoteType: t.Type,
			Status: orDefault(t.Status, StatusIdle), ClaudeLive: t.Claude, ShellIdle: t.Idle}
		u.mountTabIn(v, state)
	}
	pick := -1
	if v.active < 0 && len(v.tabs) > 0 {
		pick = 0
	}
	for i, t := range v.tabs {
		if t.State.ID == r.want {
			pick, r.want = i, ""
		}
	}
	if pick >= 0 {
		if v == u.sessionView {
			u.setActive(pick)
		} else {
			v.active = pick
		}
	}
	u.refreshTabBar()
}

// update takes over what the other computer says of a tab, and tells the user
// when it wants them.
func (r *remoteView) update(t *Tab, now remote.Tab) {
	u, st := r.ui, t.State
	status := orDefault(now.Status, StatusIdle)
	onScreen := u.activeTab() == t
	if onScreen && (status == StatusDone || status == StatusError) {
		status = StatusIdle
		go r.link.Seen(now.ID)
	}
	st.mu.Lock()
	old := st.Status
	st.Name, st.Status, st.ClaudeLive, st.ShellIdle = now.Name, status, now.Claude, now.Idle
	st.mu.Unlock()
	if old == status || onScreen || u.app.GetGlobalConfig().DisableTermNotify {
		return
	}
	msg := ""
	switch status {
	case StatusDone:
		msg = now.Name + ": finished"
	case StatusError:
		msg = now.Name + ": failed"
	case StatusWaiting:
		msg = now.Name + ": Claude is waiting for your input"
	default:
		return
	}
	if sound := u.app.GetEffectiveConfig().DefaultSound; sound != "" {
		_ = u.app.PlaySound(sound)
	}
	u.notify(st, msg)
}

// drop takes a tab off this screen.
func (r *remoteView) drop(t *Tab) {
	u, v := r.ui, r.view
	u.mu.Lock()
	idx := -1
	for i, x := range v.tabs {
		if x == t {
			idx = i
		}
	}
	if idx < 0 {
		u.mu.Unlock()
		return
	}
	v.tabs = append(v.tabs[:idx:idx], v.tabs[idx+1:]...)
	wasActive := v.active == idx
	if idx < v.active || v.active >= len(v.tabs) {
		v.active--
	}
	active := v.active
	u.mu.Unlock()
	t.content.onClose()
	v.stack.Remove(t.content.Object())
	if wasActive && v == u.sessionView {
		u.setActive(active)
	}
	u.refreshTabBar()
}

func (r *remoteView) hide(t *Tab) {
	r.hidden[t.State.ID] = true
	r.drop(t)
}

func (r *remoteView) newTab(typ TabType) {
	u := r.ui
	go func() {
		id, err := r.link.NewTab(r.session, typ)
		u.do(func() {
			if err != nil {
				dialog.ShowError(err, u.win)
				return
			}
			r.want = id
			r.sync()
		})
	}()
}

func (r *remoteView) addMenu() []*fyne.MenuItem {
	return []*fyne.MenuItem{
		fyne.NewMenuItem("New Terminal on "+r.link.Computer().Name, func() { r.newTab("terminal") }),
		fyne.NewMenuItem("New Editor on "+r.link.Computer().Name, func() { r.newTab("ide") }),
		fyne.NewMenuItem("Websites…", func() { r.ui.remotes.showPorts(r.link) }),
	}
}

func (r *remoteView) tabMenu(i int) []*fyne.MenuItem {
	u := r.ui
	return []*fyne.MenuItem{
		fyne.NewMenuItem("Close here (keeps running)", func() { u.closeTab(i) }),
		fyne.NewMenuItem("Move Left", func() { u.moveTab(i, -1) }),
		fyne.NewMenuItem("Move Right", func() { u.moveTab(i, 1) }),
	}
}

// addTab handles a request for a new tab while a session of another computer
// is on screen: it is added over there. "" stands for a tab that only
// makes sense on this computer. It reports whether it did.
func (r *remoteAccess) addTab(typ TabType) bool {
	if r == nil || r.ui.remote == nil {
		return false
	}
	if typ == "" {
		dialog.ShowInformation("Not on this computer",
			"This opens a tab of this computer. Go to one of its sessions first.", r.ui.win)
		return true
	}
	r.ui.remote.newTab(typ)
	return true
}
