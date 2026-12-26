package ui

import (
	"image"
	"image/png"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/test"

	"tiramisu/internal/stage"
)

// A terminal's stage gets one tab next to it, in its own session, without
// taking the user away from the tab they are on.
func TestStageTab(t *testing.T) {
	u, ids := newShellForTest(t, "api", "web")
	u.selectSession(ids["api"])
	settle()
	api := u.sessionView
	term := &Tab{State: &TabState{ID: "term-1", Type: "terminal", Name: "sh"}, content: newStoppedPanel(u, &TabState{})}
	api.tabs = append([]*Tab{term}, api.tabs...)
	api.active = 1
	was := api.tabs[1]
	u.selectSession(ids["web"])
	settle()

	u.showStageTab("term-1/p2")
	u.showStageTab("term-1/p2") // Claude restarted the app
	if len(api.tabs) != 3 || len(u.tabs) != 1 {
		t.Fatalf("tabs: api=%d web=%d, want 3 and 1", len(api.tabs), len(u.tabs))
	}
	if api.tabs[1].State.Type != "stage" || api.tabs[api.active] != was {
		t.Fatalf("stage tab misplaced, or it took over the session")
	}

	u.showStageTab("term-1/p2#rider")
	u.showStageTab("term-1/p2#rider")
	if len(api.tabs) != 4 || api.tabs[2].State.Name != "Stage rider" || api.tabs[api.active] != was {
		t.Fatalf("a second stage: %d tabs, %q", len(api.tabs), api.tabs[2].State.Name)
	}
	if id := u.sessionOf("term-1/p2#rider"); id != ids["api"] {
		t.Errorf("its session is %q", id)
	}

	u.selectSession(ids["api"])
	settle()
	u.setActive(1)
	settle()
	u.flushSave()
	for _, c := range api.session.Tabs {
		if c.Type == "stage" {
			t.Fatal("the stage tab was saved")
		}
	}
	u.setActive(2) // stops the live view
	settle()
}

// fakePhone has what the buttons ask about.
type fakePhone struct{ stage.Stage }

func (f *fakePhone) Phone() bool      { return true }
func (f *fakePhone) Title() string    { return "phone" }
func (f *fakePhone) Size() (int, int) { return 540, 1200 }

type fakeWeb struct{ stage.Stage }

func (f *fakeWeb) Resize(w, h int) error { return nil }

func TestStageButtons(t *testing.T) {
	u, _ := newShellForTest(t, "api")
	p := newStagePanel(u, &TabState{StageOwner: "nobody"})
	if p.side.Visible() {
		t.Error("buttons without a stage")
	}
	win := fyne.CurrentApp().NewWindow("")
	defer win.Close()
	win.SetContent(p.root)
	win.Resize(fyne.NewSize(900, 700))

	p.shown = struct{ stage.Stage }{}
	p.refreshButtons()
	if !p.side.Visible() || p.phone.Visible() || p.shot.Disabled() {
		t.Error("a web page needs the camera and nothing else")
	}
	if p.size.Visible() {
		t.Error("this has a size of its own")
	}
	p.shown = &fakeWeb{}
	p.refreshButtons()
	if !p.size.Visible() || !p.size.Disabled() || len(p.sizeMenu().Items) != 6 {
		t.Error("a web page needs sizes, on the user's turn")
	}
	p.shown = &fakePhone{}
	p.refreshButtons()
	if !p.phone.Visible() || !p.phoneKeys[0].Disabled() {
		t.Error("the phone's buttons should show, but be Claude's for now")
	}
	p.control.Taken = true
	p.refreshButtons()
	for i, b := range p.phoneKeys {
		if i > 0 && b.Position().Y < p.phoneKeys[i-1].Position().Y+p.phoneKeys[i-1].Size().Height || b.Size().Width < b.MinSize().Width {
			t.Errorf("%s is at %v, %v", b.Text, b.Position(), b.Size())
		}
	}
	if left := p.side.Position().X; left < p.screen.Size().Width || p.shot.MinSize().Width > p.side.Size().Width {
		t.Errorf("the buttons, from %v, cover the screen of %v", left, p.screen.Size())
	}
	var mu sync.Mutex
	var got []string
	p.screen.begin(func(in stage.Input) { mu.Lock(); got = append(got, in.Keys); mu.Unlock() })
	for _, b := range p.phoneKeys {
		test.Tap(b)
	}
	if path := os.Getenv("TIRAMISU_TEST_OUT"); path != "" {
		p.screen.show(image.NewGray(image.Rect(0, 0, 540, 1200)))
		f, _ := os.Create(filepath.Join(path, "buttons.png"))
		_ = png.Encode(f, win.Canvas().Capture())
		f.Close()
	}
	done := make(chan struct{})
	p.screen.end(func() { close(done) })
	<-done
	if want := "back home recents rotate volumeup volumedown power"; strings.Join(got, " ") != want {
		t.Errorf("pressed %q, want %q", got, want)
	}

	p.about = "usual"
	p.takeScreenshot() // fails: no stage has this owner
	settle()
	if !strings.HasPrefix(p.status.Text, "No screenshot") || p.shot.Disabled() {
		t.Errorf("status %q", p.status.Text)
	}
}
