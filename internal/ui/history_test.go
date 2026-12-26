package ui

import (
	"strings"
	"testing"
	"time"

	"fyne.io/fyne/v2"

	"tiramisu/internal/app"
)

func TestHistoryView(t *testing.T) {
	u, ids := newShellForTest(t, "api", "web")
	u.app.KeepSecretsInMemory()
	u.app.RecordInput(app.InputShell, "t", "make test", "/src", time.Now())
	time.Sleep(2 * time.Millisecond)
	u.app.RecordInput(app.InputChat, "t", "Why does the TEST\nfail?", "", time.Now())

	h := newHistoryView(u)
	if !h.where.Disabled() {
		t.Error("no session is on screen, but it can be picked")
	}
	var err error
	if h.all, err = u.app.InputHistory(); err != nil {
		t.Fatal(err)
	}
	var mine []app.InputEntry // a Claude running here has a history too
	for _, e := range h.all {
		if e.Kind != app.InputClaude {
			mine = append(mine, e)
		}
	}
	h.all = mine
	h.filter()
	if len(h.shown) != 2 || h.shown[0].Kind != app.InputChat {
		t.Fatalf("%+v", h.shown)
	}
	if !h.insert.Disabled() || h.copy.Disabled() {
		t.Error("there is no terminal, but there is a text to copy")
	}
	h.search.SetText("test why")
	if len(h.shown) != 1 {
		t.Fatalf("search: %+v", h.shown)
	}
	h.copy.OnTapped()
	if got := fyne.CurrentApp().Clipboard().Content(); got != "Why does the TEST\nfail?" {
		t.Errorf("copied %q", got)
	}
	h.kind.SetSelected("Terminal")
	if len(h.shown) != 0 || !h.copy.Disabled() {
		t.Errorf("%+v", h.shown)
	}
	h.search.SetText("")
	if len(h.shown) != 1 || h.shown[0].Text != "make test" {
		t.Errorf("%+v", h.shown)
	}

	// With a session on screen, its own entries come first.
	u.sessionView.session = &app.WindowSession{ID: ids["web"]}
	if h = newHistoryView(u); len(h.where.Options) != 2 {
		t.Errorf("no tab is on screen, but there is a choice of %q", h.where.Options)
	}
	u.tabs = []*Tab{{State: &TabState{ID: "t1", Type: "terminal", Name: "server"}, content: newStoppedPanel(u, &TabState{})}}
	u.active = 0
	h = newHistoryView(u)
	h.tabs["t1"] = "server" // this view isn't among the running ones
	h.all = []app.InputEntry{
		{Text: "a", Session: ids["api"]}, {Text: "w", Session: ids["web"], Tab: "t2"}, {Text: "?"},
		{Text: "gone", Session: "gone"}, {Text: "mine", Session: ids["web"], Tab: "t1"},
	}
	h.where.SetSelected(thisTab)
	if len(h.shown) != 1 || h.shown[0].Text != "mine" || !strings.Contains(h.text.Text, "server") {
		t.Errorf("%+v %q", h.shown, h.text.Text)
	}
	h.where.SetSelected(thisSession)
	if len(h.shown) != 2 || h.shown[0].Text != "w" || !strings.Contains(h.text.Text, "a closed tab") || !strings.Contains(h.text.Text, "web") {
		t.Errorf("%+v %q", h.shown, h.text.Text)
	}
	h.where.SetSelected(allSessions)
	if len(h.shown) != 5 {
		t.Errorf("%+v", h.shown)
	}
	h.pick(3)
	if !strings.Contains(h.text.Text, "a deleted session") {
		t.Errorf("%q", h.text.Text)
	}
}
