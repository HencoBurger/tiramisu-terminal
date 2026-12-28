package ui

import (
	"fmt"
	"image/color"
	"os"
	"regexp"
	"sync"
	"time"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/canvas"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/dialog"
	"fyne.io/fyne/v2/layout"
	"fyne.io/fyne/v2/theme"
	"fyne.io/fyne/v2/widget"

	"tiramisu/internal/app"
)

// TabContent is the per-type body of a tab (chat / terminal / ide). The shell
// owns tab lifecycle; content implementations own their subsystem (PTY, nvim,
// agent stream). Every method is called on the UI goroutine.
type TabContent interface {
	Object() fyne.CanvasObject // the widget shown in the content stack
	onShow()                   // tab became active
	onHide()                   // tab hidden (another became active)
	onClose()                  // tab permanently closed — release resources
	focus()                    // give keyboard focus to the primary widget
	// persistState folds any content-owned state (open files, active file)
	// back into the TabState before it is serialized.
	persistState()
}

// Tab pairs persisted+runtime state with its rendered content.
type Tab struct {
	State   *TabState
	content TabContent
}

// sessionView is one running window session: its tabs, tab bar and content
// stack. Several can be running at once; the sidebar picks which is on screen.
type sessionView struct {
	session *app.WindowSession

	tabs   []*Tab
	active int

	tabBar     *tabBar
	colorBar   *canvas.Rectangle // the session's colour code, above the tab strip
	stack      *fyne.Container   // content area (one child visible at a time)
	rootSplit  fyne.CanvasObject
	tabCounter int

	// remote is set for a session of another computer (see remoteview.go).
	remote *remoteView
}

// UI is the Fyne application shell: one window hosting a session drawer and,
// for the session on screen, a tab bar + a content stack. It is backed by the
// framework-free domain layer via app.App and its Bus.
type UI struct {
	fyneApp fyne.App
	win     fyne.Window
	app     *app.App

	mu sync.Mutex

	// The embedded view is the session ON SCREEN: u.tabs, u.active, u.tabBar…
	// all mean "of the current session". It is never nil — with no session
	// selected it is a blank view (nil session, no tabs). Swapped under mu by
	// showView. Tabs of the other running sessions keep working in the
	// background; they reach the shell only through calls that are safe from
	// any session (refreshTabBar, scheduleSave, activeTab).
	*sessionView
	views []*sessionView // every running session, current included

	sidebar  *sessionSidebar
	content  *fyne.Container // stack: one root per running session + the empty state
	emptyMsg fyne.CanvasObject

	dragging *Tab // tab being dragged along the strip (UI goroutine only)

	saveTimer *time.Timer

	remotes *remoteAccess // see remoteaccess.go

	// installedShortcuts records what installShortcuts registered so
	// reinstallShortcuts can remove exactly those objects on rebind.
	installedShortcuts []fyne.Shortcut
	shortcutFuncs      map[string]func() // by shortcut name

	// queue is set by tests that have to run do's work themselves: the headless
	// driver runs it on the goroutine that asks.
	queue chan func()

	// unsub collects bus unsubscribe funcs, released on shutdown.
	unsub []func()
}

// baseName returns the final path element (the file/dir name) of p.
func baseName(p string) string {
	for i := len(p) - 1; i >= 0; i-- {
		if p[i] == '/' {
			return p[i+1:]
		}
	}
	return p
}

// New builds the UI shell around an already-started app.App.
func New(fyneApp fyne.App, win fyne.Window, a *app.App) *UI {
	u := &UI{fyneApp: fyneApp, win: win, app: a, sessionView: &sessionView{}}
	a.OpenDirDialog = nil // Fyne opens dialogs directly, not through the App shim

	u.remotes = newRemoteAccess(u)

	u.unsub = append(u.unsub, a.Bus.Subscribe("window:set-title", func(args []any) {
		if len(args) == 1 {
			if title, ok := args[0].(string); ok {
				u.do(func() { win.SetTitle(title) })
			}
		}
	}))
	a.SessionOf = u.sessionOf
	u.unsub = append(u.unsub, a.Bus.Subscribe("stage:opened", func(args []any) {
		if len(args) == 1 {
			if owner, ok := args[0].(string); ok {
				u.do(func() { u.showStageTab(owner) })
			}
		}
	}))
	u.unsub = append(u.unsub, a.Bus.Subscribe("stage:control", func(args []any) {
		if len(args) == 1 {
			if owner, ok := args[0].(string); ok {
				u.do(func() { u.noteStageControl(owner) })
			}
		}
	}))
	u.unsub = append(u.unsub, a.Bus.Subscribe("stage:asks", func(args []any) {
		if len(args) == 2 {
			owner, _ := args[0].(string)
			message, _ := args[1].(string)
			u.do(func() {
				if t := u.stageTab(owner); t != nil {
					u.notify(t.State, "Claude asks you to: "+message)
				}
			})
		}
	}))
	return u
}

// do runs fn on the UI goroutine. Safe to call from bus handlers (domain
// goroutines) and from the UI goroutine itself.
func (u *UI) do(fn func()) {
	if u.queue != nil {
		u.queue <- fn
		return
	}
	fyne.Do(fn)
}

// doAndWait is do, for when the result is needed. Not from the UI goroutine.
func (u *UI) doAndWait(fn func()) {
	if u.queue != nil {
		done := make(chan struct{})
		u.queue <- func() { defer close(done); fn() }
		<-done
		return
	}
	fyne.DoAndWait(fn)
}

// Start shows the shell: the session drawer open over an empty content area. No
// session is started until the user picks one, so a launch costs no tab
// processes. TIRAMISU_DEV_TAB={chat|terminal|ide} instead opens a scratch
// session with one tab of that type — a dev/testing shortcut, not used in
// normal runs.
func (u *UI) Start() {
	u.buildShell()
	u.remotes.start()
	if typ := os.Getenv("TIRAMISU_DEV_TAB"); typ != "" {
		ws, err := u.app.CreateWindowSession("dev", os.Getenv("TIRAMISU_DEV_WORKDIR"))
		if err == nil {
			u.enterSession(&ws)
			if cmd := os.Getenv("TIRAMISU_DEV_CMD"); cmd != "" && typ == "terminal" {
				u.addTerminalTabWithCommand(os.Getenv("TIRAMISU_DEV_WORKDIR"), "", cmd)
			} else {
				u.addTab(typ, os.Getenv("TIRAMISU_DEV_WORKDIR"), "")
			}
			u.win.ShowAndRun()
			return
		}
	}
	u.win.ShowAndRun()
}

// Shutdown persists state and releases resources. Called from the window close
// intercept.
func (u *UI) Shutdown() {
	u.remotes.close() // first, so that others see a lost connection, not the terminals ending
	u.flushSave()
	u.mu.Lock()
	var tabs []*Tab
	for _, v := range u.views {
		tabs = append(tabs, v.tabs...)
	}
	u.mu.Unlock()
	for _, t := range tabs {
		t.content.onClose()
	}
	for _, un := range u.unsub {
		un()
	}
	app.Shutdown(u.app)
}

// --- session loading ---

// buildShell lays out the window once: the session content (the empty state
// until a session is selected) with the session drawer layered over it. The
// drawer starts open, there being nothing else to look at yet.
func (u *UI) buildShell() {
	hint := widget.NewLabel("Select a session, or create a new one.")
	hint.Importance = widget.LowImportance
	// With no session there is no tab bar, so the drawer's button lives here.
	sessions := widget.NewButtonWithIcon("Sessions", theme.MenuIcon(), func() { u.sidebar.toggle() })
	u.emptyMsg = container.NewCenter(container.NewVBox(hint, container.NewCenter(sessions)))
	u.content = container.NewStack(u.emptyMsg)
	u.sidebar = newSessionSidebar(u)
	u.win.SetContent(container.NewBorder(u.remotes.banner, nil, nil, nil,
		container.NewStack(u.content, u.sidebar.object())))
	u.installShortcuts()
	u.sidebar.reload()
	u.sidebar.show()
}

// enterSession starts a session — builds its tab shell, restores its tabs —
// and puts it on screen. The session must not be running already (see
// selectSession).
func (u *UI) enterSession(ws *app.WindowSession) {
	v := u.newView(ws, nil)
	u.showView(v)
	if len(v.tabs) == 0 {
		u.addTab("terminal", "", "")
	}
	u.sidebar.reload()
}

// newView builds the view of a session, off screen, with its saved tabs. None
// of them starts a process before it is shown. r is set for one of another
// computer.
func (u *UI) newView(ws *app.WindowSession, r *remoteView) *sessionView {
	v := &sessionView{session: ws, remote: r}
	v.tabBar = newTabBar(u)
	v.stack = container.NewStack()
	v.colorBar = canvas.NewRectangle(color.Transparent)
	v.colorBar.SetMinSize(fyne.NewSize(0, 3))
	v.applyColor()
	v.rootSplit = container.NewBorder(
		container.New(layout.NewCustomPaddedVBoxLayout(0), v.colorBar, v.tabBar.object()),
		nil, nil, nil, v.stack)
	v.rootSplit.Hide()
	u.mu.Lock()
	u.views = append(u.views, v)
	u.mu.Unlock()
	u.content.Add(v.rootSplit)
	for _, c := range ws.Tabs {
		v.tabCounter++
		u.mountTabIn(v, tabFromConfig(c))
	}
	return v
}

// selectSession puts a session on screen, starting it first if it isn't
// running.
func (u *UI) selectSession(id string) {
	u.sidebar.close()
	if u.remotes.openView(id) {
		return
	}
	if v := u.viewFor(id); v != nil {
		u.showView(v)
		return
	}
	ws, err := u.app.LoadWindowSession(id)
	if err != nil {
		dialog.ShowError(err, u.win)
		return
	}
	u.enterSession(&ws)
}

// viewFor returns the running view of a session, or nil if it isn't running.
func (u *UI) viewFor(id string) *sessionView {
	u.mu.Lock()
	defer u.mu.Unlock()
	for _, v := range u.views {
		if v.session != nil && v.session.ID == id {
			return v
		}
	}
	return nil
}

// leaveCurrent takes the current session off screen. Its tabs keep running.
func (u *UI) leaveCurrent() {
	if t := u.activeTab(); t != nil {
		t.content.onHide()
	}
	if u.rootSplit != nil {
		u.rootSplit.Hide()
	}
}

// setCurrentSession tells the app which session is on screen. One of another
// computer is not the app's to know: it would save it here.
func (u *UI) setCurrentSession(v *sessionView) {
	if v.remote != nil {
		u.app.SetCurrentWindowSession(nil)
		return
	}
	u.app.SetCurrentWindowSession(v.session)
}

// showView switches the screen to an already-running session.
func (u *UI) showView(v *sessionView) {
	if v == u.sessionView {
		return
	}
	u.leaveCurrent()
	u.mu.Lock()
	u.sessionView = v
	u.mu.Unlock()
	u.setCurrentSession(v)
	u.win.SetTitle(v.session.Name)
	u.emptyMsg.Hide()
	v.rootSplit.Show()
	if t := u.activeTab(); t != nil {
		t.content.Object().Show()
		t.content.onShow()
		t.content.focus()
	}
	u.refreshTabBar()
}

// stopSession ends a running session: its layout is saved, every tab's
// processes are closed and it goes back to being a plain drawer entry.
func (u *UI) stopSession(v *sessionView) {
	u.flushSave()
	current := v == u.sessionView
	if current {
		u.leaveCurrent()
	}
	u.mu.Lock()
	for i, x := range u.views {
		if x == v {
			u.views = append(u.views[:i], u.views[i+1:]...)
			break
		}
	}
	tabs := v.tabs
	if current {
		u.sessionView = &sessionView{}
	}
	u.mu.Unlock()

	for _, t := range tabs {
		t.content.onClose()
	}
	u.content.Remove(v.rootSplit)
	if current {
		u.app.SetCurrentWindowSession(nil)
		u.win.SetTitle("Tiramisu")
		u.emptyMsg.Show()
		u.sidebar.show() // nothing on screen: offer the sessions again
	}
	u.sidebar.reload()
}

// --- tab creation ---

func (u *UI) newTabState(typ TabType, workDir, name string) *TabState {
	u.tabCounter++
	if name == "" {
		name = "Tab " + itoa(u.tabCounter)
	}
	if workDir == "" && u.session != nil {
		workDir = u.session.DefaultWorkDir
	}
	st := &TabState{
		ID:      generateTabID(u.tabCounter),
		Name:    name,
		WorkDir: workDir,
		Mode:    "build",
		Type:    typ,
		Status:  StatusIdle,
	}
	// New chat tabs inherit the active chat tab's provider/model setup, so a
	// picked model carries over instead of resetting to the claude default.
	if typ == "chat" {
		if t := u.activeTab(); t != nil && t.State.Type == "chat" {
			s := t.State
			s.mu.Lock()
			st.Provider, st.Model = s.Provider, s.Model
			st.WorkerModel, st.ImageModel = s.WorkerModel, s.ImageModel
			st.VisionModel, st.VideoModel = s.VisionModel, s.VideoModel
			st.Effort = s.Effort
			s.mu.Unlock()
		}
	}
	return st
}

// addTab creates, mounts, and activates a new tab of the given type.
func (u *UI) addTab(typ TabType, workDir, name string) *Tab {
	if u.remotes.addTab(typ) {
		return nil
	}
	st := u.newTabState(typ, workDir, name)
	return u.mountTab(st, true)
}

// addTerminalTabWithCommand opens a terminal tab that runs cmd on start. The
// command MUST be set before mounting: mountTab activates the tab, which boots
// the PTY asynchronously and reads InitialCommand — setting it afterwards races
// that boot and is often missed.
func (u *UI) addTerminalTabWithCommand(workDir, name, cmd string) *Tab {
	if u.remotes.addTab("") {
		return nil
	}
	st := u.newTabState("terminal", workDir, name)
	st.InitialCommand = cmd
	return u.mountTab(st, true)
}

// addTerminalTabWithProfile opens a terminal tab running a named shell
// profile. Same ordering constraint as InitialCommand: set before mounting.
func (u *UI) addTerminalTabWithProfile(workDir, name, profile string) *Tab {
	if u.remotes.addTab("") {
		return nil
	}
	st := u.newTabState("terminal", workDir, name)
	st.ShellProfile = profile
	return u.mountTab(st, true)
}

func (u *UI) mountTab(st *TabState, activate bool) *Tab {
	if u.stack == nil {
		return nil // no session on screen to hold a tab
	}
	tab := u.mountTabIn(u.sessionView, st)
	if activate {
		u.setActive(len(u.tabs) - 1)
	}
	return tab
}

// mountTabIn adds a tab to a session, which may be off screen, without
// activating it.
func (u *UI) mountTabIn(v *sessionView, st *TabState) *Tab {
	content := u.buildContent(st)
	tab := &Tab{State: st, content: content}
	obj := content.Object()
	obj.Hide()

	u.mu.Lock()
	v.tabs = append(v.tabs, tab)
	u.mu.Unlock()

	v.stack.Add(obj)
	u.refreshTabBar()
	u.scheduleSave()
	return tab
}

// buildContent constructs the type-specific content for a tab.
func (u *UI) buildContent(st *TabState) TabContent {
	if st.Stopped {
		return newStoppedPanel(u, st)
	}
	switch st.Type {
	case "terminal":
		return newTerminalPanel(u, st)
	case "ide":
		return newIDEPanel(u, st)
	case "stage":
		return newStagePanel(u, st)
	case remoteTabType:
		return newRemotePanel(u, st)
	default:
		return newChatPanel(u, st)
	}
}

// --- activation & tab-bar ---

func (u *UI) setActive(idx int) {
	u.mu.Lock()
	if idx < 0 || idx >= len(u.tabs) {
		u.mu.Unlock()
		return
	}
	prev := u.active
	tabs := u.tabs
	u.active = idx
	u.mu.Unlock()

	if prev >= 0 && prev < len(tabs) && prev != idx {
		tabs[prev].content.Object().Hide()
		tabs[prev].content.onHide()
	}
	cur := tabs[idx]
	cur.content.Object().Show()
	cur.content.onShow()
	cur.content.focus()
	u.refreshTabBar()
}

func (u *UI) activeTab() *Tab {
	u.mu.Lock()
	defer u.mu.Unlock()
	if u.active < 0 || u.active >= len(u.tabs) {
		return nil
	}
	return u.tabs[u.active]
}

// otherSessionsStatus sums the tabs of every running session except the one
// on screen (see sessionStatus) — what the drawer button's badge shows.
func (u *UI) otherSessionsStatus() SessionStatus {
	u.mu.Lock()
	var tabs []*Tab
	for _, v := range u.views {
		if v != u.sessionView {
			tabs = append(tabs, v.tabs...)
		}
	}
	u.mu.Unlock()
	return sessionStatus(tabs)
}

// refreshTabBar repaints the current session's tab strip and the drawer's
// status dots. Tabs of any session call it when their state changes.
func (u *UI) refreshTabBar() {
	u.do(func() {
		if u.tabBar != nil {
			u.tabBar.rebuild()
		}
		if u.sidebar != nil {
			u.sidebar.rebuild()
		}
	})
}

// --- tab operations (called from tab bar / shortcuts) ---

// closeConfirmer lets a tab veto/defer its own close (e.g. unsaved editor buffers).
type closeConfirmer interface {
	confirmClose(proceed func())
}

// closeTab asks the user to confirm before closing any tab. Editor tabs with
// unsaved changes get a stronger warning; everything else gets a plain confirm.
func (u *UI) closeTab(idx int) {
	u.mu.Lock()
	if idx < 0 || idx >= len(u.tabs) {
		u.mu.Unlock()
		return
	}
	tab := u.tabs[idx]
	u.mu.Unlock()
	if u.remote != nil {
		u.remote.hide(tab) // it goes on running over there
		return
	}

	message := fmt.Sprintf("Close tab %q?", tab.State.Name)
	if dc, ok := tab.content.(dirtyChecker); ok && dc.hasUnsavedChanges() {
		message = fmt.Sprintf("%q has unsaved changes. Close and discard them?", tab.State.Name)
	}
	d := dialog.NewConfirm("Close tab", message, func(ok bool) {
		if ok {
			u.doCloseTab(tab)
		}
	}, u.win)
	d.SetConfirmText("Close")
	d.SetDismissText("Keep open")
	d.Show()
}

// confirmStopTab asks before stopping a tab that would lose unsaved work;
// anything else stops straight away, since Start brings it back.
func (u *UI) confirmStopTab(tab *Tab) {
	if dc, ok := tab.content.(dirtyChecker); ok && dc.hasUnsavedChanges() {
		d := dialog.NewConfirm("Stop tab",
			fmt.Sprintf("%q has unsaved changes. Stop and discard them?", tab.State.Name),
			func(ok bool) {
				if ok {
					u.stopTab(tab)
				}
			}, u.win)
		d.SetConfirmText("Stop")
		d.SetDismissText("Keep running")
		d.Show()
		return
	}
	u.stopTab(tab)
}

// stopTab ends a tab's processes — shell, Claude CLI, editor — and frees
// their memory, but keeps the tab in the bar. Its state is saved first, so
// startTab brings it back the way reopening the app would: a terminal with its
// scrollback or its Claude session resumed, an editor with its files.
func (u *UI) stopTab(tab *Tab) {
	if tab.State.Stopped {
		return
	}
	tab.content.persistState()
	tab.content.onClose()
	st := tab.State
	st.mu.Lock()
	st.Stopped = true
	st.Status = StatusIdle
	st.ClaudeLive, st.ShellIdle = false, false
	st.mu.Unlock()
	u.swapContent(tab, newStoppedPanel(u, st))
}

// startTab starts a stopped tab again.
func (u *UI) startTab(tab *Tab) {
	st := tab.State
	st.mu.Lock()
	wasStopped := st.Stopped
	st.Stopped = false
	st.mu.Unlock()
	if !wasStopped {
		return
	}
	u.swapContent(tab, u.buildContent(st))
}

// swapContent replaces a tab's body in place, in whichever running session
// holds the tab.
func (u *UI) swapContent(tab *Tab, next TabContent) {
	u.mu.Lock()
	var view *sessionView
	shown := false
	for _, v := range u.views {
		for i, t := range v.tabs {
			if t == tab {
				view = v
				shown = v == u.sessionView && i == v.active
			}
		}
	}
	u.mu.Unlock()
	if view == nil || view.stack == nil {
		return
	}
	old := tab.content.Object()
	obj := next.Object()
	obj.Hide()
	for i, o := range view.stack.Objects {
		if o == old {
			view.stack.Objects[i] = obj
			break
		}
	}
	tab.content = next
	if shown {
		obj.Show()
		next.onShow()
		next.focus()
	}
	view.stack.Refresh()
	u.refreshTabBar()
	u.scheduleSave()
}

// dirtyChecker lets a tab report unsaved work for a stronger close prompt.
type dirtyChecker interface {
	hasUnsavedChanges() bool
}

// doCloseTab removes a tab by identity (its index may have shifted since a
// confirm dialog opened).
func (u *UI) doCloseTab(tab *Tab) {
	u.mu.Lock()
	idx := -1
	for i, t := range u.tabs {
		if t == tab {
			idx = i
			break
		}
	}
	if idx < 0 {
		u.mu.Unlock()
		return
	}
	u.tabs = append(u.tabs[:idx:idx], u.tabs[idx+1:]...)
	if u.active >= len(u.tabs) {
		u.active = len(u.tabs) - 1
	}
	newActive := u.active
	empty := len(u.tabs) == 0
	u.mu.Unlock()

	tab.content.onClose()
	u.stack.Remove(tab.content.Object())

	if empty && u.remote != nil {
		u.refreshTabBar()
		return
	}
	if empty {
		u.addTab("terminal", "", "")
		return
	}
	u.setActive(newActive)
	u.refreshTabBar()
	u.scheduleSave()
}

func (u *UI) closeOthers(idx int) {
	u.mu.Lock()
	if idx < 0 || idx >= len(u.tabs) {
		u.mu.Unlock()
		return
	}
	keep := u.tabs[idx]
	others := make([]*Tab, 0, len(u.tabs)-1)
	for i, t := range u.tabs {
		if i != idx {
			others = append(others, t)
		}
	}
	u.tabs = []*Tab{keep}
	u.active = 0
	u.mu.Unlock()

	for _, t := range others {
		t.content.onClose()
		u.stack.Remove(t.content.Object())
	}
	u.setActive(0)
	u.refreshTabBar()
	u.scheduleSave()
}

func (u *UI) renameTab(idx int, name string) {
	u.mu.Lock()
	if idx >= 0 && idx < len(u.tabs) {
		u.tabs[idx].State.Name = name
	}
	u.mu.Unlock()
	u.refreshTabBar()
	u.scheduleSave()
}

func (u *UI) moveTab(idx, delta int) { u.moveTabTo(idx, idx+delta) }

// moveTabTo moves the tab at from so it sits at index to, shifting the tabs
// in between; the active tab stays active.
func (u *UI) moveTabTo(from, to int) {
	u.mu.Lock()
	n := len(u.tabs)
	if from < 0 || from >= n || to < 0 || to >= n || from == to {
		u.mu.Unlock()
		return
	}
	t := u.tabs[from]
	if from < to {
		copy(u.tabs[from:to], u.tabs[from+1:to+1])
	} else {
		copy(u.tabs[to+1:from+1], u.tabs[to:from])
	}
	u.tabs[to] = t
	switch {
	case u.active == from:
		u.active = to
	case from < u.active && u.active <= to:
		u.active--
	case to <= u.active && u.active < from:
		u.active++
	}
	u.mu.Unlock()
	u.refreshTabBar()
	u.scheduleSave()
}

func (u *UI) cycleTab(delta int) {
	u.mu.Lock()
	n := len(u.tabs)
	if n == 0 {
		u.mu.Unlock()
		return
	}
	next := (u.active + delta + n) % n
	u.mu.Unlock()
	u.setActive(next)
}

// --- persistence (1s debounce → SaveWindowSession) ---

func (u *UI) scheduleSave() {
	u.mu.Lock()
	defer u.mu.Unlock()
	if u.saveTimer != nil {
		u.saveTimer.Stop()
	}
	u.saveTimer = time.AfterFunc(time.Second, u.flushSave)
}

// flushSave writes every running session — a background session's tabs change
// too (a Claude session id, a renamed tab).
func (u *UI) flushSave() {
	type snapshot struct {
		view *sessionView
		tabs []*Tab
	}
	u.mu.Lock()
	snaps := make([]snapshot, 0, len(u.views))
	for _, v := range u.views {
		if v.remote != nil {
			continue // saved where it is
		}
		snaps = append(snaps, snapshot{v, append([]*Tab{}, v.tabs...)})
	}
	u.mu.Unlock()

	for _, s := range snaps {
		configs := make([]app.TabConfig, 0, len(s.tabs))
		for _, t := range s.tabs {
			if t.State.Type == "stage" {
				continue // its app doesn't outlive the window
			}
			t.content.persistState()
			configs = append(configs, t.State.toConfig())
		}
		// Kept on the live session too: the app re-saves the current session
		// from that struct at shutdown.
		u.mu.Lock()
		s.view.session.Tabs = configs
		ws := *s.view.session
		u.mu.Unlock()
		_ = u.app.SaveWindowSessionFile(ws)
	}
}

// --- helpers ---

var defaultTabNameRe = regexp.MustCompile(`^Tab \d+$`)

func isDefaultTabName(name string) bool { return defaultTabNameRe.MatchString(name) }

func generateTabID(counter int) string {
	return "tab-" + itoa(int(time.Now().UnixMilli())) + "-" + itoa(counter)
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	neg := n < 0
	if neg {
		n = -n
	}
	var b [20]byte
	i := len(b)
	for n > 0 {
		i--
		b[i] = byte('0' + n%10)
		n /= 10
	}
	if neg {
		i--
		b[i] = '-'
	}
	return string(b[i:])
}

// systemMessage appends a system notice to a tab and refreshes if it's active.
func (u *UI) systemMessage(t *Tab, content string) {
	t.State.addMessage(&ChatMessage{Role: "system", Content: content})
	if cp, ok := t.content.(*chatPanel); ok {
		cp.refresh()
	}
}

// placeholderBody is a simple centered label used by not-yet-built panels.
func placeholderBody(text string) fyne.CanvasObject {
	l := widget.NewLabel(text)
	l.Alignment = fyne.TextAlignCenter
	return container.NewCenter(l)
}
