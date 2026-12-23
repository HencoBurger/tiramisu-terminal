package ui

import "testing"

// dragTarget must be stable: for a pointer position it returns one slot, and
// re-evaluating at the same x after the move returns the same slot — no
// flapping between two answers when neighbouring tabs differ in width.
func TestDragTargetStableAcrossWidths(t *testing.T) {
	widths := []float32{100, 60, 80, 200}
	const pad, start = float32(4), float32(0)
	// Tab layout: [0..100] [104..164] [168..248] [252..452]
	cases := []struct {
		idx  int
		x    float32
		want int
	}{
		{0, 50, 0},  // still over itself
		{0, 133, 0}, // before tab 1's middle (134) → stay
		{0, 135, 1}, // past tab 1's middle → swap right
		{0, 300, 2}, // a fast drag lands two slots over
		{0, 440, 3}, // to the end
		{3, 10, 0},  // wide tab dragged all the way left
		{3, 130, 1}, // wide tab dropped between 0 and 1: past tab 1's middle? no — see below
		{1, 20, 0},  // narrow tab dragged left past tab 0's middle (50)
		{1, 60, 1},  // not yet past tab 0's middle → stay
	}
	// Case {3,130}: with tab 3 lifted, the row is [0:0..100][1:104..164][2:168..248];
	// hopping left from slot 3 → slot 2 (past tab 2's middle 208) → slot 1
	// (past tab 1's middle 134) → x=130 < 134 so it lands at 1; then tab 0's
	// middle is 50 and 130 > 50, so it stays at 1.
	for _, c := range cases {
		got := dragTarget(widths, pad, start, c.idx, c.x)
		if got != c.want {
			t.Errorf("idx %d x %v: got %d, want %d", c.idx, c.x, got, c.want)
			continue
		}
		// Stability: after the move, the same pointer must map to the same slot.
		moved := append([]float32{}, widths...)
		w := moved[c.idx]
		moved = append(moved[:c.idx], moved[c.idx+1:]...)
		moved = append(moved[:got], append([]float32{w}, moved[got:]...)...)
		if again := dragTarget(moved, pad, start, got, c.x); again != got {
			t.Errorf("idx %d x %v: unstable — %d then %d", c.idx, c.x, got, again)
		}
	}
}

func TestMoveTabToKeepsActive(t *testing.T) {
	mk := func() *UI {
		u := &UI{sessionView: &sessionView{}}
		for i := 0; i < 4; i++ {
			u.tabs = append(u.tabs, &Tab{State: &TabState{Name: string(rune('a' + i))}})
		}
		return u
	}
	names := func(u *UI) string {
		s := ""
		for _, t := range u.tabs {
			s += t.State.Name
		}
		return s
	}
	cases := []struct {
		from, to, active int
		wantOrder        string
		wantActive       int
	}{
		{0, 2, 0, "bcad", 2}, // moving the active tab
		{0, 2, 1, "bcad", 0}, // active in the shifted range moves back
		{3, 1, 2, "adbc", 3}, // active in the shifted range moves forward
		{3, 1, 0, "adbc", 0}, // active outside the range unchanged
		{1, 1, 1, "abcd", 1}, // no-op
		{0, 9, 0, "abcd", 0}, // out of range ignored
	}
	for _, c := range cases {
		u := mk()
		u.active = c.active
		u.moveTabTo(c.from, c.to)
		if got := names(u); got != c.wantOrder || u.active != c.wantActive {
			t.Errorf("move %d→%d (active %d): order %s active %d, want %s / %d",
				c.from, c.to, c.active, got, u.active, c.wantOrder, c.wantActive)
		}
	}
}
