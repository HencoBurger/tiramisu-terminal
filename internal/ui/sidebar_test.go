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
		{"working beats done", tabs(StatusDone, StatusToolUse, StatusIdle), StatusToolUse},
		{"error beats working", tabs(StatusThink, StatusError, StatusDone), StatusError},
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
		f, err := os.Create(path)
		if err != nil {
			t.Fatal(err)
		}
		if err := png.Encode(f, u.win.Canvas().Capture()); err != nil {
			t.Fatal(err)
		}
		f.Close()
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
