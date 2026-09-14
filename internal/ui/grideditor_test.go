package ui

import (
	"image"
	"image/color"
	"testing"
	"time"
)

// Nerd Font icons (private-use code points from nvim-web-devicons / neo-tree)
// must come out of the atlas as real ink, inside the cell, via the bundled
// symbols font — the UI font has no glyphs there and used to draw tofu.
func TestAtlasFallsBackToSymbolsFont(t *testing.T) {
	a, err := newGlyphAtlas(1)
	if err != nil {
		t.Fatal(err)
	}
	if a.symFace == nil {
		t.Fatal("bundled symbols font did not load")
	}
	if a.hasGlyph(a.font, 0xE627) {
		t.Skip("UI font has its own U+E627; fallback not exercised")
	}
	// sides: also count the left/right columns. A narrow mask is exactly one
	// em wide, so a full-em icon legitimately touches its sides; the wide
	// mask keeps padding, so any edge ink there is clipping.
	inkAndEdge := func(m *image.Alpha, sides bool) (ink, edge int) {
		w, h := m.Rect.Dx(), m.Rect.Dy()
		for y := 0; y < h; y++ {
			for x := 0; x < w; x++ {
				al := m.Pix[y*m.Stride+x]
				if al == 0 {
					continue
				}
				ink++
				if (y == 0 || y == h-1 || (sides && (x == 0 || x == w-1))) && al > 128 {
					edge++ // solid ink on the mask's edge = clipped
				}
			}
		}
		return
	}
	for _, r := range []rune{0xE627, 0xE71E, 0xF00BA, 0xE5FE} { // go, package.json, readme, folder
		g := a.glyph(r)
		if ink, edge := inkAndEdge(g.narrow, false); ink == 0 || edge > 0 {
			t.Errorf("U+%04X narrow: ink=%d edge-hits=%d (want ink, no clipping)", r, ink, edge)
		}
		if g.wide == nil {
			t.Fatalf("U+%04X: no wide mask for a symbols-font glyph", r)
		}
		if g.wide.Rect.Dx() != 2*a.cellW {
			t.Errorf("U+%04X: wide mask %d px, want two cells (%d)", r, g.wide.Rect.Dx(), 2*a.cellW)
		}
		wi, we := inkAndEdge(g.wide, true)
		ni, _ := inkAndEdge(g.narrow, false)
		if wi <= ni || we > 0 {
			t.Errorf("U+%04X wide: ink=%d (narrow %d) edge-hits=%d — want a bigger, unclipped icon", r, wi, ni, we)
		}
	}
	if g := a.glyph('A'); g.wide != nil {
		t.Error("primary-font glyph got a wide mask; only symbols icons may spill into the next cell")
	}
	// Ordinary text still comes from the primary face (the fallback isn't
	// consulted when the UI font has the glyph).
	if !a.hasGlyph(a.font, 'A') {
		t.Error("primary font lost 'A'")
	}
}

// A symbols icon takes its wide mask only over a blank right neighbour, so it
// never draws over the next character; the neighbour's own background must
// not erase the spill.
func TestBlitRowWideIconsUseBlankNeighbour(t *testing.T) {
	a, err := newGlyphAtlas(1)
	if err != nil {
		t.Fatal(err)
	}
	if a.symFace == nil || a.hasGlyph(a.font, 0xE627) {
		t.Skip("symbols fallback not in play")
	}
	fg, bg := color.NRGBA{255, 255, 255, 255}, color.NRGBA{0, 0, 0, 255}
	render := func(cells []blitCell) *image.RGBA {
		img := image.NewRGBA(image.Rect(0, 0, len(cells)*a.cellW, a.cellH))
		blitRow(img.Pix, img.Stride, a, 0, cells)
		return img
	}
	inkIn := func(img *image.RGBA, cell int) int {
		n := 0
		for y := 0; y < a.cellH; y++ {
			for x := cell * a.cellW; x < (cell+1)*a.cellW; x++ {
				if img.Pix[y*img.Stride+x*4] != 0 {
					n++
				}
			}
		}
		return n
	}

	// icon, space, text: the spill lands in the blank cell.
	img := render([]blitCell{{0xE627, fg, bg}, {' ', fg, bg}, {'x', fg, bg}})
	if inkIn(img, 1) == 0 {
		t.Error("wide icon did not spill into the blank neighbour (or its background erased it)")
	}
	// icon directly followed by text: narrow mask, neighbour untouched by it.
	img = render([]blitCell{{0xE627, fg, bg}, {'x', fg, bg}})
	solo := render([]blitCell{{' ', fg, bg}, {'x', fg, bg}})
	if inkIn(img, 1) != inkIn(solo, 1) {
		t.Error("icon spilled over a non-blank neighbour")
	}
	// last cell of the row: no neighbour, no spill, no out-of-bounds write.
	img = render([]blitCell{{'x', fg, bg}, {0xE627, fg, bg}})
	if inkIn(img, 1) == 0 {
		t.Error("icon at end of row not drawn")
	}
}

// Mouse events must reach nvim in the order they happened, presses and
// releases never dropped; only a backlog of drags may collapse to the newest.
func TestMouseQueueKeepsOrderAndCollapsesDrags(t *testing.T) {
	g, err := newGridEditor()
	if err != nil {
		t.Fatal(err)
	}
	defer g.close()

	var got []mouseEvent
	slow := make(chan struct{}) // holds the worker so a backlog forms
	done := make(chan struct{}, 1)
	g.deliver = func(ev mouseEvent) {
		if ev.action == "press" {
			<-slow
		}
		got = append(got, ev)
		if ev.action == "release" {
			done <- struct{}{}
		}
	}

	g.mouse("left", "press", 30, 5)
	// Let the worker pick up the press and block, so the rest queues behind it.
	time.Sleep(20 * time.Millisecond)
	for c := 31; c <= 45; c++ {
		g.mouse("left", "drag", c, 5)
	}
	g.mouse("left", "release", 45, 5)
	close(slow)

	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("release never delivered")
	}

	if got[0].action != "press" || got[len(got)-1].action != "release" {
		t.Fatalf("first/last = %v / %v, want press / release", got[0], got[len(got)-1])
	}
	if got[len(got)-1].col != 45 {
		t.Fatalf("release at col %d, want 45", got[len(got)-1].col)
	}
	// Drags in between: strictly increasing columns, ending on the newest.
	last := 30
	for _, ev := range got[1 : len(got)-1] {
		if ev.action != "drag" || ev.col <= last {
			t.Fatalf("out-of-order event %v after col %d (all: %v)", ev, last, got)
		}
		last = ev.col
	}
	if last != 45 {
		t.Fatalf("newest drag (col 45) was dropped; last drag col %d (all: %v)", last, got)
	}
	if len(got) == 17 {
		t.Log("no drags collapsed (worker kept up) — ordering still verified")
	}
}
