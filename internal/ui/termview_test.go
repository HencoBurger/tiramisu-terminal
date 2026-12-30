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
		// Without an atlas there is no drawing: a render is never due.
		renderScheduled: true,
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

// Ctrl+C after selecting text is a copy reflex. Sending 0x03 regardless
// cancelled whatever was running — a Claude CLI request on every copy.
func TestCtrlCWithSelectionCopiesWithoutInterrupt(t *testing.T) {
	a := test.NewApp()
	a.Clipboard().SetContent("")

	v := newTestView()
	v.renderScheduled = true // no widget or atlas here: keep scheduleRender from rendering
	var sent [][]byte
	v.sendPTY = func(b []byte) { sent = append(sent, append([]byte{}, b...)) }
	v.emWrite([]byte("hello world"))

	v.selActive = true
	v.selAnchor, v.selHead = cellPos{0, 0}, cellPos{4, 0}
	v.TypedShortcut(&fyne.ShortcutCopy{})
	if len(sent) != 0 {
		t.Fatalf("Ctrl+C with a selection sent %q to the program, want nothing", sent)
	}
	if got := a.Clipboard().Content(); got != "hello" {
		t.Fatalf("clipboard = %q, want \"hello\"", got)
	}
	if v.selActive {
		t.Fatal("selection still active after Ctrl+C copied it")
	}

	// Nothing selected any more: the next Ctrl+C interrupts.
	v.TypedShortcut(&fyne.ShortcutCopy{})
	if len(sent) != 1 || string(sent[0]) != "\x03" {
		t.Fatalf("Ctrl+C without a selection sent %q, want 0x03", sent)
	}
}

// Ctrl+Insert reaches the terminal as a Secondary copy. A Mac-style Cmd+C is
// sent as it, and must not interrupt when nothing is selected.
func TestCtrlInsertCopiesAndNeverInterrupts(t *testing.T) {
	a := test.NewApp()
	a.Clipboard().SetContent("before")

	v := newTestView()
	v.renderScheduled = true // no widget or atlas here: keep scheduleRender from rendering
	var sent [][]byte
	v.sendPTY = func(b []byte) { sent = append(sent, append([]byte{}, b...)) }
	v.emWrite([]byte("hello world"))
	ctrlInsert := &fyne.ShortcutCopy{Secondary: true}

	v.TypedShortcut(ctrlInsert)
	if got := a.Clipboard().Content(); got != "before" {
		t.Fatalf("Ctrl+Insert without a selection set the clipboard to %q", got)
	}

	v.selActive = true
	v.selAnchor, v.selHead = cellPos{0, 0}, cellPos{4, 0}
	v.TypedShortcut(ctrlInsert)
	if got := a.Clipboard().Content(); got != "hello" {
		t.Fatalf("clipboard = %q, want \"hello\"", got)
	}
	if len(sent) != 0 {
		t.Fatalf("Ctrl+Insert sent %q to the program, want nothing", sent)
	}
}

// Fyne reports Ctrl+Shift+C/V as custom shortcuts; they used to fall through to
// the Ctrl+<letter> control bytes, so Ctrl+Shift+C interrupted too.
func TestCtrlShiftClipboardKeys(t *testing.T) {
	a := test.NewApp()
	a.Clipboard().SetContent("ls")

	v := newTestView()
	var sent [][]byte
	v.sendPTY = func(b []byte) { sent = append(sent, append([]byte{}, b...)) }
	ctrlShift := fyne.KeyModifierControl | fyne.KeyModifierShift

	v.TypedShortcut(&desktop.CustomShortcut{KeyName: fyne.KeyC, Modifier: ctrlShift})
	if len(sent) != 0 {
		t.Fatalf("Ctrl+Shift+C sent %q to the program, want nothing", sent)
	}
	v.TypedShortcut(&desktop.CustomShortcut{KeyName: fyne.KeyV, Modifier: ctrlShift})
	if len(sent) != 1 || string(sent[0]) != "ls" {
		t.Fatalf("Ctrl+Shift+V sent %q, want the clipboard \"ls\"", sent)
	}

	// Plain Ctrl+<letter> still sends its control byte.
	sent = nil
	v.TypedShortcut(&desktop.CustomShortcut{KeyName: fyne.KeyD, Modifier: fyne.KeyModifierControl})
	if len(sent) != 1 || string(sent[0]) != "\x04" {
		t.Fatalf("Ctrl+D sent %q, want 0x04", sent)
	}
}

// Typing dismisses a selection, so a stale highlight can't turn a later Ctrl+C
// into Copy when the user means interrupt.
func TestTypingClearsSelection(t *testing.T) {
	v := newTestView()
	v.renderScheduled = true
	v.selActive = true
	v.TypedRune('x')
	if v.selActive {
		t.Fatal("selection still active after typing")
	}
}

// A program that turns on mouse tracking (Claude CLI: alt screen + ?1000h
// ?1006h) scrolls itself from wheel reports. Sending it arrow keys instead —
// the alt-screen fallback — moves its input cursor and never scrolls.
func TestWheelReportedToProgramWithMouseTracking(t *testing.T) {
	v := newTestView()
	v.em.SetCallbacks(vt.Callbacks{
		EnableMode:  func(m ansi.Mode) { v.noteMouseMode(m, true) },
		DisableMode: func(m ansi.Mode) { v.noteMouseMode(m, false) },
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

// The emulator fires EnableMode on every set, even of a mode already on. A
// program that re-sends its mouse modes (Claude CLI does on redraw) and then
// turns them off once must leave tracking off, or the wheel types SGR reports
// into the shell that follows.
func TestMouseTrackingSurvivesRepeatedEnable(t *testing.T) {
	v := newTestView()
	v.em.SetCallbacks(vt.Callbacks{
		EnableMode:  func(m ansi.Mode) { v.noteMouseMode(m, true) },
		DisableMode: func(m ansi.Mode) { v.noteMouseMode(m, false) },
	})
	v.emWrite([]byte("\x1b[?1000h\x1b[?1006h\x1b[?1000h\x1b[?1002h\x1b[?1000h"))
	if !v.mouseTracking() {
		t.Fatal("mouse tracking not noticed")
	}
	v.emWrite([]byte("\x1b[?1000l\x1b[?1002l\x1b[?1006l"))
	if v.mouseTracking() {
		t.Fatal("mouse tracking still on after one reset of each mode")
	}
}

// Replayed scrollback re-applies the modes of the program that was running
// at save time; restoreModeReset must hand the new shell a terminal with
// mouse tracking (and the alt screen) off.
func TestRestoreModeResetClearsReplayedModes(t *testing.T) {
	v := newTestView()
	v.em.SetCallbacks(vt.Callbacks{
		EnableMode:  func(m ansi.Mode) { v.noteMouseMode(m, true) },
		DisableMode: func(m ansi.Mode) { v.noteMouseMode(m, false) },
	})
	v.emWrite([]byte("$ claude\r\n\x1b[?1049h\x1b[?1000h\x1b[?1002h\x1b[?1006h\x1b[?2004h> hi"))
	v.emWrite([]byte(restoreModeReset))
	if v.mouseTracking() {
		t.Fatal("mouse tracking survived the restore reset")
	}
	if v.em.IsAltScreen() {
		t.Fatal("alt screen survived the restore reset")
	}
	sent := 0
	v.sendPTY = func([]byte) { sent++ }
	v.Scrolled(&fyne.ScrollEvent{Scrolled: fyne.Delta{DY: -10}})
	if sent != 0 {
		t.Fatalf("wheel at a restored shell sent %d writes to the PTY, want scrollback only", sent)
	}
}

// A program killed with mouse tracking on never resets it; the next shell
// prompt marker must, or the wheel types SGR reports at the prompt. A program
// that starts after the marker in the same chunk keeps its modes, and a marker
// split across chunks still counts.
func TestPromptMarkerResetsMouseTracking(t *testing.T) {
	v := newTestView()
	v.em.SetCallbacks(vt.Callbacks{
		EnableMode:  func(m ansi.Mode) { v.noteMouseMode(m, true) },
		DisableMode: func(m ansi.Mode) { v.noteMouseMode(m, false) },
	})
	const marker = "\x1b]133;D;137\x07"
	const prompt = marker + "$ "

	v.emWriteOutput([]byte("\x1b[?1000h\x1b[?1006h> working"))
	if !v.mouseTracking() {
		t.Fatal("mouse tracking not noticed")
	}
	v.emWriteOutput([]byte("Killed\r\n" + prompt))
	if v.mouseTracking() {
		t.Fatal("mouse tracking survived the prompt marker")
	}

	v.emWriteOutput([]byte(prompt + "claude\r\n\x1b[?1000h\x1b[?1006h"))
	if !v.mouseTracking() {
		t.Fatal("reset at the marker clobbered modes set later in the chunk")
	}

	for cut := 1; cut < len(marker); cut++ {
		v.emWriteOutput([]byte("\x1b[?1002h" + prompt[:cut]))
		if !v.mouseTracking() {
			t.Fatalf("cut=%d: reset before the marker was complete", cut)
		}
		v.emWriteOutput([]byte(prompt[cut:]))
		if v.mouseTracking() {
			t.Fatalf("cut=%d: split marker didn't reset mouse tracking", cut)
		}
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
