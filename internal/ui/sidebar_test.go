package ui

import (
	"image/color"
	"image/png"
	"os"
	"testing"
	"time"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/test"

	"tiramisu/internal/app"
)

func TestSessionStatus(t *testing.T) {
	tabs := func(sts ...SessionStatus) []*Tab {
		var out []*Tab
		for _, s := range sts {
			out = append(out, &Tab{State: &TabState{Status: s}})
		}
		return out
	}
	for _, c := range []struct {
		name string
		tabs []*Tab
		want SessionStatus
	}{
		{"no tabs", nil, StatusIdle},
		{"all idle", tabs(StatusIdle, StatusIdle), StatusIdle},
		{"done beats idle", tabs(StatusIdle, StatusDone), StatusDone},
		{"working beats idle", tabs(StatusIdle, StatusToolUse), StatusToolUse},
		{"done beats working", tabs(StatusDone, StatusToolUse, StatusIdle), StatusDone},
		{"error beats done", tabs(StatusThink, StatusError, StatusDone), StatusError},
		{"waiting beats all", tabs(StatusError, StatusWaiting, StatusDone, StatusThink), StatusWaiting},
	} {
		if got := sessionStatus(c.tabs); got != c.want {
			t.Errorf("%s: got %q, want %q", c.name, got, c.want)
		}
	}
}

func TestSessionColor(t *testing.T) {
	if _, ok := sessionColor(""); ok {
		t.Error("empty colour name must not resolve")
	}
	if _, ok := sessionColor("Chartreuse"); ok {
		t.Error("unknown colour name must not resolve")
	}
	for _, p := range sessionColors {
		if c, ok := sessionColor(p.Name); !ok || c != p.Color {
			t.Errorf("%s: got %v ok=%v", p.Name, c, ok)
		}
	}
}

func TestResolveSessionColor(t *testing.T) {
	// Default: generated from the name, stable, case/space-insensitive.
	a, ok := resolveSessionColor("", "payments-api")
	if !ok || a != autoSessionColor("payments-api") {
		t.Fatalf("auto colour: %v ok=%v", a, ok)
	}
	if b := autoSessionColor("  Payments-API "); b != a {
		t.Errorf("auto colour depends on case/space: %v vs %v", a, b)
	}
	if a.(color.NRGBA).A != 0xff {
		t.Errorf("auto colour must be opaque: %v", a)
	}
	// Different names should (for these) get visibly different colours.
	seen := map[color.NRGBA]string{}
	for _, n := range []string{"api", "web", "infra", "docs", "mobile", "billing"} {
		c := autoSessionColor(n)
		if other, dup := seen[c]; dup {
			t.Errorf("%q and %q share colour %v", n, other, c)
		}
		seen[c] = n
	}
	// A picked colour wins; "none" draws nothing.
	if c, ok := resolveSessionColor("Teal", "payments-api"); !ok || c == a {
		t.Errorf("picked colour not honoured: %v ok=%v", c, ok)
	}
	if _, ok := resolveSessionColor("none", "payments-api"); ok {
		t.Error("none must not draw a colour")
	}
}

func TestHSLColor(t *testing.T) {
	for _, c := range []struct {
		h, s, l float64
		want    color.NRGBA
	}{
		{0, 1, 0.5, color.NRGBA{R: 255, A: 255}},
		{120, 1, 0.5, color.NRGBA{G: 255, A: 255}},
		{240, 1, 0.5, color.NRGBA{B: 255, A: 255}},
		{0, 0, 0.5, color.NRGBA{R: 128, G: 128, B: 128, A: 255}},
	} {
		if got := hslColor(c.h, c.s, c.l); got != c.want {
			t.Errorf("hsl(%v,%v,%v) = %v, want %v", c.h, c.s, c.l, got, c.want)
		}
	}
}

// newShellForTest builds the real window shell on Fyne's headless driver, with
// an isolated HOME holding the named sessions (each gets one chat tab on first
// open — chat tabs start no process).
func newShellForTest(t *testing.T, names ...string) (*UI, map[string]string) {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	fa := test.NewApp()
	t.Cleanup(fa.Quit)
	fa.Settings().SetTheme(Theme())
	win := fa.NewWindow("Tiramisu")
	win.Resize(fyne.NewSize(1100, 640))

	a := app.NewApp()
	a.KeepSecretsInMemory()
	ids := map[string]string{}
	for _, n := range names {
		ws, err := a.CreateWindowSession(n, "")
		if err != nil {
			t.Fatal(err)
		}
		ids[n] = ws.ID
	}
	u := New(fa, win, a)
	u.buildShell()
	return u, ids
}

// settle lets a new chat panel's 33ms refresh timer fire. The headless driver
// runs fyne.Do inline on the calling goroutine (the real one marshals to the UI
// thread), so the test must not touch widgets while that timer is pending.
func settle() { time.Sleep(80 * time.Millisecond) }

func TestSidebarSessionLifecycle(t *testing.T) {
	u, ids := newShellForTest(t, "api", "web", "infra")

	// Nothing runs until a session is picked.
	if len(u.views) != 0 || u.session != nil || !u.emptyMsg.Visible() {
		t.Fatalf("fresh shell: views=%d session=%v", len(u.views), u.session)
	}
	if got := len(u.sidebar.rows.Objects); got != 3 {
		t.Fatalf("sidebar rows = %d, want 3", got)
	}
	if tab := u.addTab("chat", "", ""); tab != nil {
		t.Fatal("a tab was created with no session on screen")
	}

	u.selectSession(ids["api"])
	settle()
	if len(u.views) != 1 || u.session.ID != ids["api"] || len(u.tabs) != 1 {
		t.Fatalf("after opening api: views=%d tabs=%d", len(u.views), len(u.tabs))
	}
	apiView := u.sessionView
	u.addTab("chat", "", "second")
	settle()

	u.selectSession(ids["web"])
	settle()
	if len(u.views) != 2 || u.session.ID != ids["web"] {
		t.Fatalf("after opening web: views=%d current=%s", len(u.views), u.session.Name)
	}
	if apiView.rootSplit.Visible() || !u.rootSplit.Visible() {
		t.Fatal("api should be hidden and web shown")
	}
	if len(apiView.tabs) != 2 || len(u.tabs) != 1 {
		t.Fatalf("tabs leaked across sessions: api=%d web=%d", len(apiView.tabs), len(u.tabs))
	}

	// Back to api: the running view is reused, not started again.
	u.selectSession(ids["api"])
	if len(u.views) != 2 || u.sessionView != apiView || !apiView.rootSplit.Visible() {
		t.Fatal("switching back did not reuse the running api view")
	}

	// A background session's state is saved too.
	apiView.tabs[1].State.Status = StatusError
	u.sidebar.rebuild()
	for _, o := range u.sidebar.rows.Objects {
		it := o.(*sessionItem)
		switch it.id {
		case ids["api"]:
			if !it.running || !it.current || it.status != StatusError || it.tabCount != 2 {
				t.Errorf("api row: %+v", it)
			}
		case ids["web"]:
			if !it.running || it.current || it.tabCount != 1 {
				t.Errorf("web row: %+v", it)
			}
		case ids["infra"]:
			if it.running {
				t.Errorf("infra row should not be running: %+v", it)
			}
		}
	}
	u.flushSave()
	for name, want := range map[string]int{"api": 2, "web": 1, "infra": 0} {
		ws, err := u.app.LoadWindowSession(ids[name])
		if err != nil {
			t.Fatal(err)
		}
		if len(ws.Tabs) != want {
			t.Errorf("saved %s has %d tabs, want %d", name, len(ws.Tabs), want)
		}
	}
	u.app.SetCurrentWindowSession(apiView.session) // LoadWindowSession above moved it

	// Colour code: applied live and persisted.
	u.setSessionColor(ids["api"], "Teal")
	u.setSessionColor(ids["infra"], "Pink")
	if apiView.session.Color != "Teal" {
		t.Errorf("api colour = %q", apiView.session.Color)
	}
	if want, _ := sessionColor("Teal"); apiView.colorBar.FillColor != want {
		t.Errorf("api colour bar = %v", apiView.colorBar.FillColor)
	}
	u.flushSave() // must not lose the colour of the running session
	for name, want := range map[string]string{"api": "Teal", "infra": "Pink", "web": ""} {
		for _, s := range u.sidebar.summaries {
			if s.ID == ids[name] && s.Color != want {
				t.Errorf("%s colour on disk = %q, want %q", name, s.Color, want)
			}
		}
	}

	if path := os.Getenv("TIRAMISU_TEST_SHOT"); path != "" {
		u.sidebar.show() // the shot is of the drawer over a running session
		f, err := os.Create(path)
		if err != nil {
			t.Fatal(err)
		}
		if err := png.Encode(f, u.win.Canvas().Capture()); err != nil {
			t.Fatal(err)
		}
		f.Close()
		u.sidebar.close()
	}

	// Stopping the background one leaves the screen alone…
	u.stopSession(u.viewFor(ids["web"]))
	if len(u.views) != 1 || u.sessionView != apiView {
		t.Fatal("stopping web disturbed api")
	}
	// …stopping the current one returns to the empty state.
	u.stopSession(apiView)
	if len(u.views) != 0 || u.session != nil || !u.emptyMsg.Visible() || !u.sidebar.root.Visible() {
		t.Fatalf("after stopping everything: views=%d session=%v", len(u.views), u.session)
	}
	ws, _ := u.app.LoadWindowSession(ids["api"])
	if len(ws.Tabs) != 2 || ws.Color != "Teal" {
		t.Errorf("stopped api was not saved intact: tabs=%d colour=%q", len(ws.Tabs), ws.Color)
	}
}

func TestSessionDrawerOpenClose(t *testing.T) {
	u, ids := newShellForTest(t, "api", "web")
	d := u.sidebar
	panel := d.root.Objects[1]

	// Open over the empty state, flush against the left edge.
	if !d.open || !d.root.Visible() || panel.Position().X != 0 || panel.Size().Width != sidebarWidth {
		t.Fatalf("fresh shell: open=%v visible=%v panel=%v %v", d.open, d.root.Visible(), panel.Position(), panel.Size())
	}
	// It overlays the content rather than taking room from it.
	if u.content.Size() != d.root.Size() || u.content.Position() != d.root.Position() {
		t.Errorf("content %v at %v, drawer layer %v at %v", u.content.Size(), u.content.Position(), d.root.Size(), d.root.Position())
	}

	// Picking a session closes it…
	u.selectSession(ids["api"])
	settle()
	if d.open || d.root.Visible() {
		t.Fatal("drawer still open after picking a session")
	}
	// …the tab bar's button / shortcut opens it again, and a click on the
	// scrim or Escape closes it.
	d.toggle()
	if !d.open || !d.root.Visible() || panel.Position().X != 0 {
		t.Fatal("toggle did not open the drawer")
	}
	test.Tap(d.scrim)
	if d.open || d.root.Visible() || panel.Position().X != -sidebarWidth {
		t.Fatal("clicking the scrim did not close the drawer")
	}
	d.toggle()
	u.win.Canvas().OnTypedKey()(&fyne.KeyEvent{Name: fyne.KeyEscape})
	if d.open {
		t.Fatal("Escape did not close the drawer")
	}
	if u.win.Canvas().OnTypedKey() != nil {
		t.Error("the Escape handler outlived the drawer")
	}

	// Picking the session already on screen closes it too.
	d.toggle()
	u.selectSession(ids["api"])
	if d.open {
		t.Fatal("drawer still open after picking the current session")
	}
}

func TestFormatMemory(t *testing.T) {
	for n, want := range map[int64]string{
		0:               "0 MB",
		597 << 20:       "597 MB",
		1<<30 - 1:       "1023 MB",
		1 << 30:         "1.0 GB",
		1434 << 20:      "1.4 GB",
		4030 << 20:      "3.9 GB",
		(12 << 30) - 10: "12.0 GB",
	} {
		if got := formatMemory(n); got != want {
			t.Errorf("formatMemory(%d) = %q, want %q", n, got, want)
		}
	}
}

func TestStopAndStartTab(t *testing.T) {
	u, ids := newShellForTest(t, "api")
	u.selectSession(ids["api"])
	settle()
	u.addTab("chat", "", "second")
	settle()
	tab := u.tabs[1]

	u.stopTab(tab)
	if _, ok := tab.content.(*stoppedPanel); !ok || !tab.State.Stopped {
		t.Fatalf("after stop: content=%T stopped=%v", tab.content, tab.State.Stopped)
	}
	if len(u.tabs) != 2 || u.active != 1 || !tab.content.Object().Visible() {
		t.Fatalf("stopping moved the tab: tabs=%d active=%d", len(u.tabs), u.active)
	}
	if len(u.stack.Objects) != 2 {
		t.Fatalf("content stack has %d bodies, want 2", len(u.stack.Objects))
	}
	// A stopped tab is saved as stopped, and comes back that way.
	u.flushSave()
	ws, err := u.app.LoadWindowSession(ids["api"])
	if err != nil {
		t.Fatal(err)
	}
	if len(ws.Tabs) != 2 || ws.Tabs[0].Stopped || !ws.Tabs[1].Stopped {
		t.Fatalf("saved tabs: %+v", ws.Tabs)
	}
	if _, ok := u.buildContent(tabFromConfig(ws.Tabs[1])).(*stoppedPanel); !ok {
		t.Error("a saved stopped tab was restored running")
	}

	u.startTab(tab)
	settle()
	if _, ok := tab.content.(*chatPanel); !ok || tab.State.Stopped {
		t.Fatalf("after start: content=%T stopped=%v", tab.content, tab.State.Stopped)
	}
	if len(u.stack.Objects) != 2 || !tab.content.Object().Visible() {
		t.Fatal("the restarted tab is not on screen")
	}
}

func TestSessionNameFor(t *testing.T) {
	u, ids := newShellForTest(t, "api", "web")
	u.selectSession(ids["web"])
	settle()
	webTab := u.tabs[0].State
	u.selectSession(ids["api"])
	settle()
	// A tab is named by the session holding it, on screen or not.
	if got := u.sessionNameFor(u.tabs[0].State); got != "api" {
		t.Errorf("on-screen tab: session %q, want api", got)
	}
	if got := u.sessionNameFor(webTab); got != "web" {
		t.Errorf("background tab: session %q, want web", got)
	}
	if got := u.sessionNameFor(&TabState{}); got != "" {
		t.Errorf("unknown tab: session %q, want none", got)
	}
}

func TestRevealTab(t *testing.T) {
	u, ids := newShellForTest(t, "api", "web")
	u.selectSession(ids["web"])
	settle()
	u.addTab("chat", "", "second")
	settle()
	u.setActive(0)
	webView, target := u.sessionView, u.tabs[1].State
	u.selectSession(ids["api"])
	settle()
	u.sidebar.show()

	// From another session, with the drawer open: the tab's session comes on
	// screen with that tab selected, and the drawer gets out of the way.
	u.revealTab(target)
	if u.sessionView != webView || u.active != 1 || u.sidebar.open {
		t.Fatalf("revealed: session=%s active=%d drawer=%v", u.session.Name, u.active, u.sidebar.open)
	}
	// A tab that no longer exists changes nothing.
	u.revealTab(&TabState{})
	if u.sessionView != webView || u.active != 1 {
		t.Fatal("revealing an unknown tab moved the screen")
	}
}
