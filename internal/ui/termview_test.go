package ui

import (
	"bytes"
	"image/color"
	"sync"
	"testing"
	"time"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/driver/desktop"
	"fyne.io/fyne/v2/test"

	"github.com/charmbracelet/x/ansi"
	vt "github.com/charmbracelet/x/vt"
)

// newTestView builds just enough of a termView to exercise the render
// snapshot: no UI, no widget, no atlas.
func newTestView() *termView {
	em := vt.NewSafeEmulator(80, 24)
	em.SetScrollbackSize(500)
	return &termView{
		em: em, defFg: termDefaultFg, defBg: termDefaultBg,
		lastCols: 80, lastRows: 24,
		sendPTY: func([]byte) {},
	}
}

// A program asking the terminal a question must get an answer. The emulator
// replies through an unbuffered pipe, so without replyLoop draining it the
// em.Write below never returns and the pane is frozen for good — which is what
// happened when a full-screen TUI queried the terminal at startup.
func TestEmulatorRepliesReachPTY(t *testing.T) {
	v := newTestView()
	got := make(chan []byte, 4)
	v.sendPTY = func(b []byte) { got <- append([]byte{}, b...) }
	go v.replyLoop()

	done := make(chan struct{})
	go func() {
		v.emWrite([]byte("\x1b[6n")) // DSR: report cursor position
		close(done)
	}()

	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("emWrite blocked — nothing is draining the emulator's reply pipe")
	}

	select {
	case b := <-got:
		// CPR reply looks like ESC [ row ; col R
		if !bytes.HasPrefix(b, []byte("\x1b[")) || !bytes.HasSuffix(b, []byte("R")) {
			t.Fatalf("unexpected reply %q, want a cursor position report", b)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("no reply forwarded to the PTY")
	}
}

// Device attributes are the other query TUIs commonly block on at startup.
func TestEmulatorAnswersDeviceAttributes(t *testing.T) {
	v := newTestView()
	got := make(chan []byte, 4)
	v.sendPTY = func(b []byte) { got <- append([]byte{}, b...) }
	go v.replyLoop()

	done := make(chan struct{})
	go func() {
		v.emWrite([]byte("\x1b[c")) // DA1: primary device attributes
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("emWrite blocked on a device attributes query")
	}
	select {
	case <-got:
	case <-time.After(5 * time.Second):
		t.Fatal("no device attributes reply forwarded")
	}
}

// PTY output and the render snapshot run on different goroutines. CellAt hands
// back a live pointer into the screen buffer, so reading cells outside emMu
// races with the emulator writing them — run under -race.
func TestSnapshotGridConcurrentWithOutput(t *testing.T) {
	v := newTestView()
	var wg sync.WaitGroup

	wg.Add(1)
	go func() {
		defer wg.Done()
		for i := 0; i < 2000; i++ {
			v.emWrite([]byte("\x1b[32mhello world\x1b[0m\r\n"))
		}
	}()

	for i := 0; i < 2000; i++ {
		if _, w, h, _, _ := v.snapshotGrid(0); w == 0 || h == 0 {
			t.Fatal("empty snapshot")
		}
	}
	wg.Wait()
}

// A resize restructures the screen buffer, so it must exclude snapshots too.
func TestSnapshotGridConcurrentWithResize(t *testing.T) {
	v := newTestView()
	var wg sync.WaitGroup

	wg.Add(1)
	go func() {
		defer wg.Done()
		for i := 0; i < 400; i++ {
			v.emMu.Lock()
			v.em.Resize(40+i%60, 10+i%30)
			v.emMu.Unlock()
			v.emWrite([]byte("some output line\r\n"))
		}
	}()

	for i := 0; i < 400; i++ {
		v.snapshotGrid(3)
	}
	wg.Wait()
}

// snapshotGrid clamps a scroll offset that outruns the scrollback.
func TestSnapshotGridClampsScrollOff(t *testing.T) {
	v := newTestView()
	v.emWrite([]byte("one\r\ntwo\r\n"))
	if _, _, _, _, off := v.snapshotGrid(9999); off > 500 || off < 0 {
		t.Fatalf("scrollOff not clamped: %d", off)
	}
	if _, _, _, _, off := v.snapshotGrid(-5); off != 0 {
		t.Fatalf("negative scrollOff not clamped: %d", off)
	}
}

// The glyph atlas is shared across render goroutines; both the cache map and
// the font face need the lock. Run under -race.
func TestGlyphAtlasConcurrentMask(t *testing.T) {
	at, err := newGlyphAtlas(1)
	if err != nil {
		t.Skip("no usable font:", err)
	}
	var wg sync.WaitGroup
	for g := 0; g < 4; g++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for r := rune('a'); r < 'a'+400; r++ {
				if m := at.mask(r); m == nil {
					t.Error("nil mask")
				}
			}
		}()
	}
	wg.Wait()
}

// Fyne only delivers Tab to a widget that declares fyne.Tabbable, and only
// reports shift state to one that implements desktop.Keyable. Miss either and
// Tab silently becomes focus traversal.
var (
	_ fyne.Tabbable   = (*termView)(nil)
	_ desktop.Keyable = (*termView)(nil)
)

// Shift+Tab must reach the shell as CSI Z, and plain Tab as \t. Fyne reports no
// modifiers on TypedKey, so the shift keys are tracked via KeyDown/KeyUp.
func TestShiftTabSendsBacktab(t *testing.T) {
	v := newTestView()
	var sent [][]byte
	v.sendPTY = func(b []byte) { sent = append(sent, append([]byte{}, b...)) }

	if !v.AcceptsTab() {
		t.Fatal("AcceptsTab false — Fyne would eat Tab for focus traversal")
	}

	v.TypedKey(&fyne.KeyEvent{Name: fyne.KeyTab})
	if len(sent) != 1 || string(sent[0]) != "\t" {
		t.Fatalf("plain Tab sent %q, want \\t", sent)
	}

	sent = nil
	v.KeyDown(&fyne.KeyEvent{Name: desktop.KeyShiftLeft})
	v.TypedKey(&fyne.KeyEvent{Name: fyne.KeyTab})
	if len(sent) != 1 || string(sent[0]) != "\x1b[Z" {
		t.Fatalf("Shift+Tab sent %q, want CSI Z", sent)
	}

	// Releasing shift goes back to a plain tab.
	sent = nil
	v.KeyUp(&fyne.KeyEvent{Name: desktop.KeyShiftLeft})
	v.TypedKey(&fyne.KeyEvent{Name: fyne.KeyTab})
	if len(sent) != 1 || string(sent[0]) != "\t" {
		t.Fatalf("Tab after shift release sent %q, want \\t", sent)
	}

	// The right-hand shift key counts too.
	sent = nil
	v.KeyDown(&fyne.KeyEvent{Name: desktop.KeyShiftRight})
	v.TypedKey(&fyne.KeyEvent{Name: fyne.KeyTab})
	if len(sent) != 1 || string(sent[0]) != "\x1b[Z" {
		t.Fatalf("RightShift+Tab sent %q, want CSI Z", sent)
	}

	// Losing focus while shift is held must not latch it.
	v.FocusLost()
	sent = nil
	v.TypedKey(&fyne.KeyEvent{Name: fyne.KeyTab})
	if len(sent) != 1 || string(sent[0]) != "\t" {
		t.Fatalf("Tab after FocusLost sent %q, want \\t (shift latched)", sent)
	}
}

// Ctrl+V with no text on the clipboard (an image, say) must reach the shell
// as a literal Ctrl+V so the running program — Claude CLI — can read the
// clipboard itself; swallowing it made screenshot paste a silent no-op.
func TestPasteWithoutTextForwardsCtrlV(t *testing.T) {
	a := test.NewApp()
	a.Clipboard().SetContent("")

	v := newTestView()
	var sent [][]byte
	v.sendPTY = func(b []byte) { sent = append(sent, append([]byte{}, b...)) }

	v.TypedShortcut(&fyne.ShortcutPaste{})
	if len(sent) != 1 || string(sent[0]) != "\x16" {
		t.Fatalf("empty-clipboard paste sent %q, want a literal Ctrl+V (0x16)", sent)
	}

	// Text still pastes as text.
	sent = nil
	a.Clipboard().SetContent("ls")
	v.TypedShortcut(&fyne.ShortcutPaste{})
	if len(sent) != 1 || string(sent[0]) != "ls" {
		t.Fatalf("text paste sent %q, want \"ls\"", sent)
	}
}

// A program that turns on mouse tracking (Claude CLI: alt screen + ?1000h
// ?1006h) scrolls itself from wheel reports. Sending it arrow keys instead —
// the alt-screen fallback — moves its input cursor and never scrolls.
func TestWheelReportedToProgramWithMouseTracking(t *testing.T) {
	v := newTestView()
	v.em.SetCallbacks(vt.Callbacks{
		EnableMode:  func(m ansi.Mode) { v.noteMouseMode(m, 1) },
		DisableMode: func(m ansi.Mode) { v.noteMouseMode(m, -1) },
	})
	got := make(chan []byte, 16)
	v.sendPTY = func(b []byte) { got <- append([]byte{}, b...) }
	go v.replyLoop()

	recv := func() string {
		select {
		case b := <-got:
			return string(b)
		case <-time.After(5 * time.Second):
			t.Fatal("nothing reached the PTY")
			return ""
		}
	}
	wheel := func(dy float32) {
		v.Scrolled(&fyne.ScrollEvent{Scrolled: fyne.Delta{DY: dy}})
	}

	// Alt screen without mouse tracking: wheel → arrow keys (3 per notch).
	v.emWrite([]byte("\x1b[?1049h"))
	wheel(10)
	if s := recv(); s != "\x1b[A" {
		t.Fatalf("alt-screen wheel up sent %q, want cursor-up", s)
	}
	recv()
	recv()

	// Mouse tracking on: the wheel becomes an SGR mouse report, not keys.
	v.emWrite([]byte("\x1b[?1000h\x1b[?1002h\x1b[?1006h"))
	if !v.mouseTracking() {
		t.Fatal("mouse tracking not noticed after ?1000h")
	}
	wheel(10)
	if s := recv(); s != "\x1b[<64;1;1M" {
		t.Fatalf("wheel up sent %q, want SGR wheel-up report", s)
	}
	wheel(-10)
	if s := recv(); s != "\x1b[<65;1;1M" {
		t.Fatalf("wheel down sent %q, want SGR wheel-down report", s)
	}

	// Program exits and resets its modes → back to the arrow-key fallback.
	v.emWrite([]byte("\x1b[?1000l\x1b[?1002l\x1b[?1006l"))
	if v.mouseTracking() {
		t.Fatal("mouse tracking still on after ?1000l ?1002l")
	}
	wheel(-10)
	if s := recv(); s != "\x1b[B" {
		t.Fatalf("wheel down after reset sent %q, want cursor-down", s)
	}
}

// Non-shift keys must not disturb the tracked shift state.
func TestTrackShiftIgnoresOtherKeys(t *testing.T) {
	v := newTestView()
	v.sendPTY = func([]byte) {}
	v.KeyDown(&fyne.KeyEvent{Name: desktop.KeyShiftLeft})
	v.KeyDown(&fyne.KeyEvent{Name: fyne.KeyA})
	v.KeyUp(&fyne.KeyEvent{Name: fyne.KeyA})
	v.mu.Lock()
	held := v.shiftDown
	v.mu.Unlock()
	if !held {
		t.Fatal("an unrelated key press cleared the shift state")
	}
}

// Glyphs must be rasterized at device resolution: at 2x the cells are twice the
// size, so the blitted image maps onto physical pixels instead of being
// upscaled by the toolkit (which is what made text look soft).
func TestGlyphAtlasScalesWithDeviceRatio(t *testing.T) {
	a1, err := newGlyphAtlas(1)
	if err != nil {
		t.Skip("no usable font:", err)
	}
	a2, err := newGlyphAtlas(2)
	if err != nil {
		t.Fatalf("2x atlas: %v", err)
	}
	if a2.cellW <= a1.cellW || a2.cellH <= a1.cellH {
		t.Fatalf("2x cell %dx%d not larger than 1x %dx%d",
			a2.cellW, a2.cellH, a1.cellW, a1.cellH)
	}
	// Allow a pixel of rounding slack from Ceil on each metric.
	if got, want := a2.cellH, a1.cellH*2; got < want-2 || got > want+2 {
		t.Errorf("2x cellH = %d, want about %d", got, want)
	}
	// The mask must be the full device-size cell, or glyphs would be blitted
	// into a smaller box than the geometry reserves.
	if b := a2.mask('M').Bounds(); b.Dx() != a2.cellW || b.Dy() != a2.cellH {
		t.Errorf("2x mask %v, want %dx%d", b, a2.cellW, a2.cellH)
	}
}

// One atlas per scale, shared across views — rasterizing per view would burn
// memory and CPU for identical output.
func TestAtlasForScaleCaches(t *testing.T) {
	a, err := atlasForScale(1.5)
	if err != nil {
		t.Skip("no usable font:", err)
	}
	b, err := atlasForScale(1.5)
	if err != nil {
		t.Fatal(err)
	}
	if a != b {
		t.Error("same scale built two atlases")
	}
	c, err := atlasForScale(2)
	if err != nil {
		t.Fatal(err)
	}
	if c == a {
		t.Error("different scales shared one atlas")
	}
}

// ANSI 0-15 must come from the tuned palette, not the VGA table the emulator
// defaults to (#000080 blue is unreadable on our background).
func TestTermColorRemapsBasicANSI(t *testing.T) {
	blue := termColor(ansi.BasicColor(4), termDefaultFg, false, false)
	if blue != termANSI[4] {
		t.Fatalf("ANSI blue = %v, want tuned %v", blue, termANSI[4])
	}
	if blue.B < 0x80 {
		t.Fatalf("ANSI blue still the dark VGA shade: %v", blue)
	}
	// Bold promotes a base color to its bright counterpart.
	if got := termColor(ansi.BasicColor(1), termDefaultFg, true, false); got != termANSI[9] {
		t.Fatalf("bold red = %v, want bright red %v", got, termANSI[9])
	}
	// Bright colors are already bright — bold must not shift them again.
	if got := termColor(ansi.BasicColor(9), termDefaultFg, true, false); got != termANSI[9] {
		t.Fatalf("bold bright red = %v, want %v", got, termANSI[9])
	}
}

// 256-color indices above 15 and true color pass through untouched.
func TestTermColorPassesThroughNonBasic(t *testing.T) {
	if got := termColor(ansi.IndexedColor(6), termDefaultFg, false, false); got != termANSI[6] {
		t.Fatalf("indexed 6 = %v, want tuned cyan %v", got, termANSI[6])
	}
	// 196 is xterm red (#ff0000) — must survive as-is.
	if got := termColor(ansi.IndexedColor(196), termDefaultFg, false, false); got.R != 0xff || got.G != 0 || got.B != 0 {
		t.Fatalf("indexed 196 = %v, want #ff0000", got)
	}
	want := color.NRGBA{0x12, 0x34, 0x56, 0xff}
	if got := termColor(color.RGBA{0x12, 0x34, 0x56, 0xff}, termDefaultFg, false, false); got != want {
		t.Fatalf("true color = %v, want %v", got, want)
	}
}

// A nil color means "no SGR color set" — the caller's default applies, and
// faint dims it toward the background.
func TestTermColorDefaultAndFaint(t *testing.T) {
	if got := termColor(nil, termDefaultFg, false, false); got != termDefaultFg {
		t.Fatalf("nil color = %v, want default %v", got, termDefaultFg)
	}
	faint := termColor(nil, termDefaultFg, false, true)
	if faint == termDefaultFg {
		t.Fatal("faint did not dim the default foreground")
	}
	if faint.R >= termDefaultFg.R || faint.R <= termDefaultBg.R {
		t.Fatalf("faint %v not between background and foreground", faint)
	}
}
