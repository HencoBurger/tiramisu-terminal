package ui

import "testing"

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
