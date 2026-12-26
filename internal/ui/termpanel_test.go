package ui

import (
	"encoding/base64"
	"io"
	"strings"
	"testing"

	"tiramisu/internal/app"
)

// TestScrollbackRoundTrip exercises the new best-effort scrollback path: the
// capture ring accumulates PTY output, onClose persists it to the same .ansi
// file the Wails app used, and it can be loaded back.
func TestScrollbackRoundTrip(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	a := app.NewApp()
	a.KeepSecretsInMemory()
	u := &UI{app: a, sessionView: &sessionView{}}

	st := &TabState{ID: "tab-scrollback-test", Type: "terminal"}
	p := &terminalPanel{ui: u, tab: st}
	pane := &termPane{panel: p, id: st.ID}
	pane.bridge = &ptyBridge{ui: u, id: st.ID, captureRing: true}
	pane.bridge.pipeR, pane.bridge.pipeW = io.Pipe()
	go io.Copy(io.Discard, pane.bridge.pipeR) // drain so writes never block
	p.panes = []*termPane{pane}
	p.tree = &paneNode{pane: pane}

	pane.bridge.capture([]byte("line one\r\n"))
	pane.bridge.capture([]byte("line two\r\n"))
	p.onClose()

	b64, err := a.TerminalLoadScrollback(st.ID)
	if err != nil {
		t.Fatalf("load scrollback: %v", err)
	}
	data, _ := base64.StdEncoding.DecodeString(b64)
	if got := string(data); !strings.Contains(got, "line one") || !strings.Contains(got, "line two") {
		t.Fatalf("scrollback missing content: %q", got)
	}
}

// TestPaneTreeSplitCollapse exercises the split-pane layout tree: nested
// splits, then collapsing leaves back down to a single pane.
func TestPaneTreeSplitCollapse(t *testing.T) {
	p1, p2, p3 := &termPane{id: "1"}, &termPane{id: "2"}, &termPane{id: "3"}
	split := func(root *paneNode, at, with *termPane, horizontal bool) {
		leaf := findLeaf(root, at)
		if leaf == nil {
			t.Fatalf("pane %s not found", at.id)
		}
		leaf.a = &paneNode{pane: leaf.pane}
		leaf.b = &paneNode{pane: with}
		leaf.pane = nil
		leaf.horizontal = horizontal
	}

	root := &paneNode{pane: p1}
	split(root, p1, p2, true)
	split(root, p2, p3, false)

	for _, p := range []*termPane{p1, p2, p3} {
		if findLeaf(root, p) == nil {
			t.Fatalf("pane %s missing after splits", p.id)
		}
	}

	if !collapseLeaf(root, p2) {
		t.Fatal("collapse p2 failed")
	}
	if findLeaf(root, p2) != nil {
		t.Fatal("p2 still present after collapse")
	}
	if findLeaf(root, p1) == nil || findLeaf(root, p3) == nil {
		t.Fatal("siblings lost in collapse")
	}

	if !collapseLeaf(root, p3) {
		t.Fatal("collapse p3 failed")
	}
	if root.pane != p1 {
		t.Fatalf("root should be p1 leaf, got %+v", root)
	}
}

// TestScrollbackRingTrim verifies the ring keeps only the newest maxRingBytes.
func TestScrollbackRingTrim(t *testing.T) {
	b := &ptyBridge{captureRing: true}
	b.capture([]byte(strings.Repeat("A", maxRingBytes)))
	b.capture([]byte(strings.Repeat("B", 1000)))
	if len(b.ring) != maxRingBytes {
		t.Fatalf("ring len = %d, want %d", len(b.ring), maxRingBytes)
	}
	if got := string(b.ring[len(b.ring)-1000:]); got != strings.Repeat("B", 1000) {
		t.Fatalf("ring did not keep newest bytes")
	}
}

func TestClaudeTabStatus(t *testing.T) {
	for _, c := range []struct {
		name      string
		prev, cur string
		tab       SessionStatus
		onScreen  bool
		want      SessionStatus
		announce  bool
	}{
		{"turn starts", "idle", "busy", StatusIdle, false, StatusThink, false},
		{"turn ends in background", "busy", "idle", StatusThink, false, StatusDone, true},
		{"turn ends on screen", "busy", "idle", StatusThink, true, StatusIdle, false},
		{"blocked in background", "busy", "waiting", StatusThink, false, StatusWaiting, true},
		{"blocked on screen still shows", "busy", "waiting", StatusThink, true, StatusWaiting, false},
		{"answered, turn resumes", "waiting", "busy", StatusWaiting, false, StatusThink, false},
		{"prompt dismissed", "waiting", "idle", StatusWaiting, false, StatusIdle, false},
		{"cli appears idle", "", "idle", StatusIdle, false, StatusIdle, false},
		{"cli quits mid-turn", "busy", "", StatusThink, false, StatusIdle, false},
		{"cli quits, done dot kept", "idle", "", StatusDone, false, StatusDone, false},
		{"cli without status", "", "", StatusError, false, StatusError, false},
	} {
		got, announce := claudeTabStatus(c.prev, c.cur, c.tab, c.onScreen)
		if got != c.want || announce != c.announce {
			t.Errorf("%s: got %q announce=%v, want %q announce=%v", c.name, got, announce, c.want, c.announce)
		}
	}
}

// A terminal that hasn't been shown since the window opened has no shell yet:
// its tab is marked dormant (drawn dimmed) until the first show.
func TestTerminalDormantUntilShown(t *testing.T) {
	u, ids := newShellForTest(t, "api")
	u.selectSession(ids["api"])
	settle()
	st := &TabState{ID: "term-dormant", Type: "terminal", Name: "sh"}
	p := newTerminalPanel(u, st)
	defer p.onClose()
	if !st.Dormant {
		t.Fatal("a terminal that was never shown is not dormant")
	}
	p.onShow()
	if st.Dormant {
		t.Fatal("the terminal is still dormant after being shown")
	}
}
