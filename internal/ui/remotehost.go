package ui

import (
	"errors"
	"sort"
	"strings"

	"tiramisu/internal/app"
	"tiramisu/internal/remote"
)

// remoteHost shares this window's sessions with paired devices. Its methods
// are called from the connections' goroutines (see remote.Host).
type remoteHost struct{ ui *UI }

var errTabGone = errors.New("This tab no longer exists on the other computer.")

func (h remoteHost) State() remote.State {
	u := h.ui
	saved, _ := u.app.WindowSessions()
	type live struct {
		name, color string
		tabs        []*Tab
	}
	running := map[string]live{}
	u.mu.Lock()
	for _, v := range u.views {
		if v.remote == nil {
			running[v.session.ID] = live{v.session.Name, v.session.Color, append([]*Tab{}, v.tabs...)}
		}
	}
	u.mu.Unlock()

	st := remote.State{Sessions: []remote.Session{}}
	for _, ws := range saved {
		s := remote.Session{ID: ws.ID, Name: ws.Name, Color: ws.Color, Tabs: []remote.Tab{}}
		if l, ok := running[ws.ID]; ok {
			s.Name, s.Color, s.Running = l.name, l.color, true
			for _, t := range l.tabs {
				s.Tabs = append(s.Tabs, sharedTabs(t)...)
			}
		} else {
			for _, c := range ws.Tabs {
				s.Tabs = append(s.Tabs, remote.Tab{ID: c.ID, Name: c.Name, Type: tabFromConfig(c).Type, Idle: true, Stopped: c.Stopped})
			}
		}
		st.Sessions = append(st.Sessions, s)
	}
	sort.SliceStable(st.Sessions, func(i, j int) bool {
		a, b := st.Sessions[i], st.Sessions[j]
		if x, y := strings.ToLower(a.Name), strings.ToLower(b.Name); x != y {
			return x < y
		}
		return a.ID < b.ID
	})
	return st
}

// sharedTabs describes a tab. The splits of a terminal are tabs of their own.
func sharedTabs(t *Tab) []remote.Tab {
	st := t.State
	st.mu.Lock()
	tab := remote.Tab{ID: st.ID, Name: st.Name, Type: st.Type, Status: st.Status,
		Claude: st.ClaudeLive, Idle: st.ShellIdle || st.Dormant, Stopped: st.Stopped}
	st.mu.Unlock()
	out := []remote.Tab{tab}
	if p, ok := t.content.(*terminalPanel); ok {
		p.mu.Lock()
		for _, pane := range p.panes {
			if pane.id != tab.ID {
				out = append(out, remote.Tab{ID: pane.id, Name: tab.Name + " (split)", Type: tab.Type, Idle: tab.Idle})
			}
		}
		p.mu.Unlock()
	}
	return out
}

// hostedTab finds a tab of a running session of this computer.
func (u *UI) hostedTab(id string) *Tab {
	u.mu.Lock()
	defer u.mu.Unlock()
	for _, v := range u.views {
		if v.remote != nil {
			continue
		}
		for _, t := range v.tabs {
			if t.State.ID == id {
				return t
			}
		}
	}
	return nil
}

// startOffScreen starts a saved session without showing it. nil if the wanted
// one doesn't exist.
func (u *UI) startOffScreen(want func(app.WindowSession) bool) *sessionView {
	saved, _ := u.app.WindowSessions()
	for i := range saved {
		if !want(saved[i]) {
			continue
		}
		if v := u.viewFor(saved[i].ID); v != nil {
			return v
		}
		v := u.newView(&saved[i], nil)
		u.sidebar.reload()
		return v
	}
	return nil
}

// runningTab finds a tab, and starts it and its session if they aren't running.
// UI goroutine.
func (u *UI) runningTab(id string) (tab *Tab, started bool) {
	if tab = u.hostedTab(id); tab == nil {
		u.startOffScreen(func(ws app.WindowSession) bool {
			for _, c := range ws.Tabs {
				if c.ID == id {
					return true
				}
			}
			return false
		})
		tab = u.hostedTab(id)
	}
	if tab != nil && tab.State.Stopped {
		started = true
		u.startTab(tab)
	}
	return tab, started
}

func (h remoteHost) Open(id string) (serve func(*remote.Channel), err error) {
	u := h.ui
	var content TabContent
	owner := ""
	u.doAndWait(func() {
		if tab, _ := u.runningTab(id); tab != nil {
			content, owner = tab.content, tab.State.StageOwner
		}
	})
	switch p := content.(type) {
	case *idePanel:
		return h.serveEditor(p)
	case *stagePanel:
		return h.serveStage(owner), nil
	case nil:
		return nil, errTabGone
	}
	return nil, errors.New("This tab can't be opened from another computer.")
}

func (h remoteHost) OpenTerminal(id string) (started bool, err error) {
	u := h.ui
	u.doAndWait(func() {
		tabID := paneTab(id)
		var tab *Tab
		if tab, started = u.runningTab(tabID); tab == nil {
			err = errTabGone
			return
		}
		p, ok := tab.content.(*terminalPanel)
		if !ok {
			err = errTabGone
			return
		}
		if id != tabID {
			p.mu.Lock()
			found := false
			for _, pane := range p.panes {
				found = found || pane.id == id
			}
			p.mu.Unlock()
			if !found {
				err = errTabGone
				return
			}
		}
		if p.wake() {
			started = true
		}
	})
	return started, err
}

func (h remoteHost) CreateSession(name, dir string) (string, error) {
	ws, err := h.ui.app.AddWindowSession(name, dir, newTerminalConfig(1, dir))
	if err == nil {
		h.ui.do(h.ui.sidebar.reload)
	}
	return ws.ID, err
}

func newTerminalConfig(n int, dir string) app.TabConfig {
	return app.TabConfig{ID: generateTabID(n), Name: "Tab " + itoa(n), WorkDir: dir, Type: "terminal"}
}

func (h remoteHost) NewTab(session, typ string) (id string, err error) {
	u := h.ui
	u.doAndWait(func() {
		v := u.startOffScreen(func(ws app.WindowSession) bool { return ws.ID == session })
		if v == nil {
			err = errors.New("This session no longer exists on the other computer.")
			return
		}
		v.tabCounter++
		c := newTerminalConfig(v.tabCounter, v.session.DefaultWorkDir)
		if typ == "ide" {
			c.Type = typ
		}
		id = u.mountTabIn(v, tabFromConfig(c)).State.ID
	})
	return id, err
}

func (h remoteHost) Seen(id string) {
	h.ui.do(func() {
		if t := h.ui.hostedTab(paneTab(id)); t != nil && (t.State.Status == StatusDone || t.State.Status == StatusError) {
			t.State.setStatus(StatusIdle)
			h.ui.refreshTabBar()
		}
	})
}
