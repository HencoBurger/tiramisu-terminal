package app

import (
	"bytes"
	"context"
	"strings"
	"testing"
	"time"
)

func startCat(t *testing.T) (*App, string) {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	a := NewApp()
	if err := a.TerminalStartCmd("t", 80, 24, "", []string{"sh", "-c", "stty -echo; echo ready; exec cat"}, nil); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { a.TerminalStop("t") })
	return a, "t"
}

// readUntil collects output until it holds want.
func readUntil(t *testing.T, v *TermViewer, want string) (out string, last TermEvent) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	for !strings.Contains(out, want) {
		ev, err := v.Next(ctx)
		if err != nil {
			t.Fatalf("waiting for %q, got %q: %v", want, out, err)
		}
		if ev.Reset {
			out = ""
		}
		out += string(ev.Data)
		last = ev
	}
	return out, last
}

func TestTermViewerCatchesUp(t *testing.T) {
	a, id := startCat(t)
	v, err := a.TerminalJoin(id, "laptop", 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	_, last := readUntil(t, v, "ready")

	a.terminal(id).stream.append([]byte("while away"))
	again, _ := a.TerminalJoin(id, "laptop", v.Epoch(), last.Next)
	if out, ev := readUntil(t, again, "away"); strings.Contains(out, "ready") || ev.Reset {
		t.Errorf("repeated what was seen: %q", out)
	}
	other, _ := a.TerminalJoin(id, "laptop", v.Epoch()+1, last.Next)
	if out, _ := readUntil(t, other, "away"); !strings.Contains(out, "ready") {
		t.Errorf("another run of the terminal was not sent whole: %q", out)
	}
	v.Leave() // out of date: must not end the newer view
	if a.terminal(id).stream.joins["laptop"] == 0 {
		t.Error("an old view's Leave ended the new one")
	}
}

func TestTermSizeFollowsControl(t *testing.T) {
	a, id := startCat(t)
	size := func(cols, rows int, mine bool) {
		t.Helper()
		if c, r, m, _ := a.TerminalSize(id); c != cols || r != rows || m != mine {
			t.Errorf("size %dx%d mine=%v, want %dx%d %v", c, r, m, cols, rows, mine)
		}
	}
	v, _ := a.TerminalJoin(id, "laptop", 0, 0)
	v.Resize(100, 30)
	size(80, 24, true)
	v.Input([]byte("x\n"))
	size(100, 30, false)
	a.TerminalResize(id, 120, 40) // the window at home: remembered, not applied
	size(100, 30, false)
	a.TerminalReply(id, []byte("y\n")) // not typed
	size(100, 30, false)
	a.terminalInput(id, LocalViewer, []byte("z\n"))
	size(120, 40, true)
	v.Input([]byte("x\n"))
	v.Leave()
	size(120, 40, true)
}

// A viewer that is too slow starts over; the terminal never waits for it.
func TestTermViewerFallsBehind(t *testing.T) {
	s := newTermStream(80, 24)
	v := &TermViewer{name: "slow", s: s, first: true}
	s.append([]byte("\x1b[?1049h\x1b[?1000;1006h\x1b[?25l"))
	ctx := context.Background()
	if ev, _ := v.Next(ctx); ev.Reset || !bytes.Contains(ev.Data, []byte("1049h")) {
		t.Fatalf("%+v", ev)
	}
	line := []byte("\x1b[31mhéllo\x1b[0m \x1b]0;title\x07\r\n")
	for i := 0; i < 3*MaxTermRing/len(line); i++ {
		s.append(line)
	}
	ev, _ := v.Next(ctx)
	if !ev.Reset {
		t.Fatal("no reset")
	}
	head := "\x1b[?25l\x1b[?1049h\x1b[?1000h\x1b[?1006h"
	rest, ok := strings.CutPrefix(string(ev.Data), head)
	if !ok {
		t.Fatalf("modes are lost: %q", ev.Data[:60])
	}
	// Not cut inside a sequence or a character.
	i := strings.Index(rest, "\n") + 1
	if tail := rest[:i]; !strings.HasPrefix(rest[i:], string(line)) ||
		!strings.Contains("\x1b[31mhéllo\x1b[0m \x1b]0;title\x07\r\n", tail) || strings.HasPrefix(tail, "[") || strings.HasPrefix(tail, "0;") {
		t.Errorf("cut badly: %q", tail)
	}
	if n := len(s.ring); n > MaxTermRing || n < MaxTermRing-maxCutOver {
		t.Errorf("ring is %d", n)
	}
}
