//go:build linux

package stage

import (
	"context"
	"strings"
	"testing"
	"time"
)

func (t webTester) input(ins ...Input) {
	t.Helper()
	for _, in := range ins {
		if err := t.s.Input(in); err != nil {
			t.Fatal(err)
		}
	}
	if _, _, err := t.s.Look(); err != nil {
		t.Fatal(err)
	}
}

func TestUserInput(t *testing.T) {
	t.Parallel()
	s := openTestWeb(t, Options{URL: testSite(t)})
	w := webTester{t, s}
	x, y := w.at(`textbox "Name"`)
	w.input(Input{Kind: InputDown, X: x, Y: y, Button: "left"}, Input{Kind: InputUp, X: x, Y: y},
		Input{Kind: InputText, Text: "Zoë"}, Input{Kind: InputKey, Keys: "shift+left"},
		Input{Kind: InputPaste, Text: "é from\u2003outside ☃"})
	w.has("elements", w.list(), `value "Zoé from outside ☃"`)

	// Once their turn is over, what they pasted can't be pasted again.
	s.LetGo()
	w.input(Input{Kind: InputKey, Keys: "ctrl+a"}, Input{Kind: InputKey, Keys: "delete"}, Input{Kind: InputKey, Keys: "ctrl+v"})
	if list := w.list(); strings.Contains(list, "outside") {
		t.Errorf("the user's clipboard stayed behind:\n%s", list)
	}
	if err := s.Input(Input{Kind: InputDown, X: 5000}); err == nil {
		t.Error("pressed outside the screen")
	}
}

// A button the user still holds when handing back must not stay down.
func TestLetGo(t *testing.T) {
	s := openTestApp(t, "1", "")
	for _, in := range []Input{{Kind: InputMove, X: 5, Y: 5}, {Kind: InputDown, X: 20, Y: 30, Button: "right", Mods: "ctrl"}, {Kind: InputMove, X: 40, Y: 50}} {
		if err := s.Input(in); err != nil {
			t.Fatal(err)
		}
	}
	waitLogs(t, s, "press 3 at 20,30")
	s.LetGo()
	waitLogs(t, s, "release 3 at 40,50")
	if err := s.Act(context.Background(), []Step{{Action: "key", Keys: "a"}}); err != nil {
		t.Fatal(err)
	}
	waitLogs(t, s, "key 61 ctrl=false")
}

func TestActIsCutShort(t *testing.T) {
	s := openTestApp(t, "1", "")
	for _, steps := range [][]Step{
		{{Action: "wait", MS: 20000}},
		{{Action: "type", Text: strings.Repeat("a", 9000)}},
	} {
		ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
		start := time.Now()
		if err := s.Act(ctx, steps); err == nil {
			t.Error("it went on to the end")
		}
		cancel()
		if took := time.Since(start); took > 2*time.Second {
			t.Errorf("stopping %s took %v", steps[0].Action, took)
		}
	}
	if s.Closed() {
		t.Error("the stage went with it")
	}
}
