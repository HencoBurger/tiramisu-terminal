package ui

import (
	"bytes"
	"fmt"
	"image"
	"image/color"
	"math"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/canvas"
	"fyne.io/fyne/v2/dialog"
	"fyne.io/fyne/v2/driver/desktop"
	"fyne.io/fyne/v2/widget"

	uv "github.com/charmbracelet/ultraviolet"
	"github.com/charmbracelet/x/ansi"
	vt "github.com/charmbracelet/x/vt"
	"golang.org/x/image/draw"
)

// termView renders a shell terminal directly with the glyph atlas, driven by a
// headless VT emulator (charmbracelet/x/vt) instead of the fyne-io/terminal
// widget — the same fast render path the editor uses, applied to arbitrary shell
// output. PTY bytes feed the emulator; the emulator's cell grid is blitted into
// one image; keystrokes are encoded back to the PTY. Supports scrollback (wheel),
// drag-select + copy-on-select, and guarded paste.
type termView struct {
	widget.BaseWidget

	ui  *UI
	id  string
	at  *glyphAtlas
	img *canvas.Image
	em  *vt.SafeEmulator

	defFg, defBg color.NRGBA

	backend termBackend

	// sendPTY writes bytes to the shell as if typed, and sendReply what the
	// emulator answers it (sendPTY if nil). Indirected so tests can observe
	// what the view sends without a live PTY.
	sendPTY   func([]byte)
	sendReply func([]byte)

	// hooks wired by termPane: raw PTY output (OSC-133 scan), command start
	// (Enter/paste), input activity (which pane is active), and a one-shot
	// first-frame-painted signal (hides the restore spinner).
	outputHook func([]byte)
	onCmdStart func()
	onInput    func()
	onReady    func()
	readyFired bool

	// onEntered gets what the user entered, right before it goes to the
	// program, or "" if that can't be seen (see termentered.go). hidesInput tells whether the program reads
	// a password or the like. Both optional.
	onEntered  func(text string, at time.Time)
	hidesInput func() bool
	typed      typedLine // UI goroutine only

	// emMu guards every access to em. SafeEmulator locks each call
	// individually, but CellAt hands back a live *uv.Cell pointer into the
	// screen buffer — dereferencing it after the call returns races with PTY
	// output writing that same cell, which tears the Content string header.
	// So cell reads and emulator writes are mutually exclusive here, and no
	// cell pointer outlives the lock.
	emMu       sync.Mutex
	stf        stFilter // guards UTF-8 in OSC/DCS strings; under emMu (see stfilter.go)
	promptTail []byte   // prompt-marker scan carry between output chunks; under emMu

	mu       sync.Mutex
	started  bool
	lastCols int
	lastRows int
	// Device-pixel surface: the image is built at exactly this size so it maps
	// 1:1 onto physical pixels instead of being upscaled (see canvasScaleOf).
	scale      float32
	devW, devH int
	// others has the terminal's size while another computer is in control of it:
	// the view then shows that size, scaled down if it doesn't fit. Zero
	// otherwise, when the terminal has the size of the view.
	others          [2]int
	resizeTimer     *time.Timer
	renderScheduled bool
	renderPending   bool

	scrollOff int // lines scrolled up from the live bottom (0 = bottom)

	shiftDown bool // tracked via KeyDown/KeyUp; TypedKey carries no modifiers

	// mouseModes has one bit per mouse-tracking DEC mode (see
	// mouseTrackingModes) the program has on, kept via the emulator's mode
	// callbacks. Non-zero means the program wants mouse reports, so the wheel
	// is sent to it as an SGR/X10 mouse event (Claude CLI scrolls its
	// transcript that way) instead of being turned into scrollback or arrow
	// keys. Bits, not a count: the emulator fires EnableMode on every set, even
	// of a mode already on, so a count drifted up and stayed non-zero after the
	// program turned tracking off — the wheel then typed SGR reports into the
	// shell. Atomic: the callbacks run inside em.Write, which must never take
	// v.mu (Scrolled holds v.mu while calling into the emulator).
	mouseModes atomic.Uint32

	// selection in viewport cell coords
	selecting bool
	selActive bool
	selAnchor cellPos
	selHead   cellPos
}

type cellPos struct{ col, row int }

func newTermView(u *UI, id string) (*termView, error) {
	return newTermViewOn(u, id, &localTerminal{ui: u, id: id})
}

func newTermViewOn(u *UI, id string, backend termBackend) (*termView, error) {
	// Rebuilt for the real device scale on the first Resize.
	at, err := atlasForScale(1)
	if err != nil {
		return nil, err
	}
	em := vt.NewSafeEmulator(80, 24)
	em.SetScrollbackSize(5000)
	v := &termView{
		ui:       u,
		id:       id,
		backend:  backend,
		at:       at,
		img:      canvas.NewImageFromImage(image.NewRGBA(image.Rect(0, 0, 1, 1))),
		em:       em,
		defFg:    termDefaultFg,
		defBg:    termDefaultBg,
		lastCols: 80,
		lastRows: 24,
	}
	v.sendPTY, v.sendReply = backend.input, backend.reply
	em.SetCallbacks(vt.Callbacks{
		EnableMode:  func(m ansi.Mode) { v.noteMouseMode(m, true) },
		DisableMode: func(m ansi.Mode) { v.noteMouseMode(m, false) },
	})
	v.img.ScaleMode = canvas.ImageScalePixels
	v.img.FillMode = canvas.ImageFillStretch
	v.ExtendBaseWidget(v)
	return v, nil
}

func (v *termView) CreateRenderer() fyne.WidgetRenderer { return widget.NewSimpleRenderer(v.img) }

// start subscribes to PTY output and launches the shell at the best-known grid
// size. Called from onShow (every activation) — idempotent, so revisiting the
// tab doesn't try to start the shell again. Resize afterward just adjusts size.
func (v *termView) start(boot func(cols, rows int)) {
	v.mu.Lock()
	if v.started {
		v.mu.Unlock()
		return
	}
	v.started = true
	cols, rows := v.lastCols, v.lastRows
	v.mu.Unlock()

	// Must be running before any output is fed in: the emulator answers
	// terminal queries through an unbuffered pipe, so an undrained reply
	// wedges em.Write permanently. See replyLoop.
	go v.replyLoop()

	var run func()
	if boot != nil {
		run = func() { boot(cols, rows) }
	}
	v.backend.start(run, v.output, v.sized)
}

// output takes what the program prints. After reset it is for an empty screen.
func (v *termView) output(data []byte, reset bool) {
	if reset {
		v.emWrite([]byte(clearTerminal))
	}
	if len(data) == 0 {
		return
	}
	if v.outputHook != nil {
		v.outputHook(data)
	}
	v.emWriteOutput(data)
	v.scheduleRender()
}

// clearTerminal ends whatever sequence the output broke off in, leaves the
// modes a program set, and clears the screen and the scrollback.
const clearTerminal = "\x18\x1b\\" + restoreModeReset + "\x1b[r\x1b[H\x1b[2J\x1b[3J"

// sized follows the terminal's size while another computer decides on it, and
// goes back to the view's own when that ends.
func (v *termView) sized(cols, rows int, mine bool) {
	v.mu.Lock()
	if mine {
		if v.others == [2]int{} {
			v.mu.Unlock()
			return // Resize sees to it
		}
		v.others = [2]int{}
		cols, rows = v.lastCols, v.lastRows
	} else {
		v.others = [2]int{cols, rows}
	}
	// Resize sets the emulator's size too: under mu, so they can't cross.
	v.emMu.Lock()
	v.em.Resize(cols, rows)
	v.emMu.Unlock()
	v.mu.Unlock()
	v.scheduleRender()
}

// replyLoop forwards emulator-generated replies back to the shell as input:
// device attributes, cursor position reports, mode reports, OSC color queries.
// Programs that ask the terminal a question — full-screen TUIs routinely do at
// startup — block until they get an answer.
//
// Draining is not optional. The emulator writes replies into an unbuffered
// io.Pipe, so the write blocks until someone reads it. That write happens
// inside em.Write, under both the emulator's own lock and emMu, so a single
// unanswered query freezes the pane for good. em.Read deliberately takes no
// lock, which is what makes this loop safe to block in.
func (v *termView) replyLoop() {
	buf := make([]byte, 256)
	for {
		n, err := v.em.Read(buf)
		if n > 0 {
			send := v.sendReply
			// A mouse report comes this way too (see Scrolled), but is the user's.
			if send == nil || bytes.HasPrefix(buf[:n], []byte("\x1b[<")) || bytes.HasPrefix(buf[:n], []byte("\x1b[M")) {
				send = v.sendPTY
			}
			send(buf[:n])
		}
		if err != nil {
			return // emulator closed (see close)
		}
	}
}

func (v *termView) close() {
	v.backend.detach()
	// Ends replyLoop: Read returns EOF once the reply pipe is closed.
	v.emMu.Lock()
	_ = v.em.Close()
	v.emMu.Unlock()
	v.backend.close()
}

// emWrite feeds bytes to the emulator under emMu (see the field comment).
func (v *termView) emWrite(b []byte) {
	v.emMu.Lock()
	v.emFeed(b)
	v.emMu.Unlock()
}

// emFeed writes b to the emulator. Every emulator write comes through here,
// so stf sees the parser's exact input stream. Caller holds emMu.
func (v *termView) emFeed(b []byte) { _, _ = v.em.Write(v.stf.filter(b)) }

// mouseModeReset turns off mouse tracking and its report encodings.
const mouseModeReset = "\x1b[?9l\x1b[?1000l\x1b[?1001l\x1b[?1002l\x1b[?1003l" +
	"\x1b[?1005l\x1b[?1006l\x1b[?1015l\x1b[?1016l"

// emWriteOutput is emWrite for PTY output, plus a mouse reset at each shell
// prompt: bash emits OSC 133;D (via PROMPT_COMMAND) before drawing a prompt,
// so whatever ran in the foreground has exited. One that died without turning
// its mouse tracking off — killed, crashed — would otherwise leave the wheel
// typing SGR reports (`65;93;29M`) at the prompt. The reset goes in right
// after the marker, not after the chunk, so a program starting later in the
// same chunk keeps the modes it sets.
func (v *termView) emWriteOutput(b []byte) {
	v.emMu.Lock()
	defer v.emMu.Unlock()
	marks, tail := scanOSC133DMarks(v.promptTail, b)
	v.promptTail = tail
	off := 0
	for _, m := range marks {
		v.emFeed(b[off:m.end])
		off = m.end
		if v.mouseTracking() {
			v.emFeed([]byte(mouseModeReset))
		}
	}
	v.emFeed(b[off:])
}

// ---- rendering ----

// scheduleRender coalesces render requests onto a single chain: at most one
// render runs at a time, and a request arriving mid-render queues exactly one
// more pass so the final frame is never dropped. Renders must not overlap —
// they share the glyph atlas and the emulator snapshot.
func (v *termView) scheduleRender() {
	v.mu.Lock()
	if v.renderScheduled {
		v.renderPending = true
		v.mu.Unlock()
		return
	}
	v.renderScheduled = true
	v.mu.Unlock()
	time.AfterFunc(12*time.Millisecond, v.renderTick)
}

func (v *termView) renderTick() {
	v.render()
	v.mu.Lock()
	again := v.renderPending
	v.renderPending = false
	v.renderScheduled = again
	v.mu.Unlock()
	if again {
		time.AfterFunc(12*time.Millisecond, v.renderTick)
	}
}

// viewportCell maps a viewport row (0 = top of view) to the underlying cell,
// reading from scrollback above the live screen when scrolled up.
func (v *termView) viewportCell(x, y, scrollOff, sbLen int) *uv.Cell {
	global := sbLen - scrollOff + y
	if global < 0 {
		return nil
	}
	if global < sbLen {
		return v.em.ScrollbackCellAt(x, global)
	}
	return v.em.CellAt(x, global-sbLen)
}

// renderCell is one cell of a grid snapshot, with colors already resolved.
type renderCell struct {
	r      rune
	fg, bg color.NRGBA
}

// snapshotGrid copies the visible grid out of the emulator under emMu and
// resolves each cell's colors, so the blit below never touches emulator memory
// (see the emMu field comment). Returns the row-major grid, its dimensions, the
// cursor position, and scrollOff clamped to the current scrollback length.
func (v *termView) snapshotGrid(scrollOff int) (grid []renderCell, w, h int, cur uv.Position, off int) {
	v.emMu.Lock()
	defer v.emMu.Unlock()

	w, h = v.em.Width(), v.em.Height()
	if w <= 0 || h <= 0 {
		return nil, 0, 0, cur, scrollOff
	}
	sbLen := v.em.ScrollbackLen()
	if scrollOff > sbLen {
		scrollOff = sbLen
	}
	if scrollOff < 0 {
		scrollOff = 0
	}
	cur = v.em.CursorPosition()

	grid = make([]renderCell, w*h)
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			rc := renderCell{r: ' ', fg: v.defFg, bg: v.defBg}
			if cell := v.viewportCell(x, y, scrollOff, sbLen); cell != nil {
				for _, r := range cell.Content { // first rune, without allocating
					rc.r = r
					break
				}
				at := cell.Style.Attrs
				rc.fg = termColor(cell.Style.Fg, v.defFg, at&uv.AttrBold != 0, at&uv.AttrFaint != 0)
				rc.bg = termColor(cell.Style.Bg, v.defBg, false, false)
				if at&uv.AttrReverse != 0 {
					rc.fg, rc.bg = rc.bg, rc.fg
				}
			}
			grid[y*w+x] = rc
		}
	}
	return grid, w, h, cur, scrollOff
}

func (v *termView) render() {
	v.mu.Lock()
	scrollOff := v.scrollOff
	selActive := v.selActive
	selStart, selEnd := normSel(v.selAnchor, v.selHead)
	at := v.at
	devW, devH := v.devW, v.devH
	v.mu.Unlock()

	grid, w, h, cur, clamped := v.snapshotGrid(scrollOff)
	if w == 0 || h == 0 {
		return
	}
	if clamped != scrollOff {
		v.mu.Lock()
		if v.scrollOff == scrollOff { // don't stomp a scroll that landed meanwhile
			v.scrollOff = clamped
		}
		v.mu.Unlock()
		scrollOff = clamped
	}

	cw, ch := at.cellW, at.cellH
	// The surface spans the whole widget in device pixels so it maps 1:1; fall
	// back to the exact grid extent before the first Resize. A grid that is
	// larger, being another computer's, is scaled down in proportion.
	viewW, viewH := devW, devH
	shrink := shrinkOf(w*cw, h*ch, devW, devH)
	if shrink > 1 {
		devW, devH = int(math.Ceil(float64(devW)*shrink)), int(math.Ceil(float64(devH)*shrink))
	}
	devW, devH = max(devW, w*cw), max(devH, h*ch)
	buf := image.NewRGBA(image.Rect(0, 0, devW, devH))
	pix, stride := buf.Pix, buf.Stride

	row := make([]blitCell, w)
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			c := grid[y*w+x]
			fg, bg := c.fg, c.bg
			if selActive && inSel(x, y, selStart, selEnd) {
				fg, bg = bg, fg
			}
			if scrollOff == 0 && x == cur.X && y == cur.Y {
				fg, bg = bg, fg
			}
			row[x] = blitCell{c.r, fg, bg}
		}
		blitRow(pix, stride, at, y*ch, row)
	}
	// Sub-cell remainder on the right/bottom edges.
	fillRect(pix, stride, w*cw, 0, devW, devH, v.defBg)
	fillRect(pix, stride, 0, h*ch, w*cw, devH, v.defBg)

	if shrink > 1 {
		small := image.NewRGBA(image.Rect(0, 0, viewW, viewH))
		draw.BiLinear.Scale(small, small.Bounds(), buf, buf.Bounds(), draw.Src, nil)
		buf = small
	}

	fyne.Do(func() {
		v.img.Image = buf
		v.img.Refresh()
		v.syncScale()
		v.mu.Lock()
		fire := !v.readyFired && v.onReady != nil
		if fire {
			v.readyFired = true
		}
		cb := v.onReady
		v.mu.Unlock()
		if fire {
			cb()
		}
	})
}

// shrinkOf is how many times larger than the view a grid is, in the direction
// where it is worst; 1 if it fits or the view has no size yet.
func shrinkOf(gridW, gridH, devW, devH int) float64 {
	if devW <= 0 || devH <= 0 {
		return 1
	}
	return max(1, float64(gridW)/float64(devW), float64(gridH)/float64(devH))
}

// ---- input ----

func (v *termView) write(b []byte) {
	if len(b) == 0 {
		return
	}
	// Any keystroke jumps back to the live bottom and dismisses a selection,
	// so a stale highlight can't turn a later Ctrl+C into Copy (see Copy).
	v.mu.Lock()
	changed := v.scrollOff != 0 || v.selActive
	v.scrollOff = 0
	v.selActive = false
	v.mu.Unlock()
	if changed {
		v.scheduleRender()
	}
	if v.onInput != nil {
		v.onInput()
	}
	if v.onEntered != nil {
		v.noteTyped(b)
	}
	v.sendPTY(b)
}

func (v *termView) FocusGained() {}

func (v *termView) FocusLost() {
	// Don't leave shift latched if focus moves while it's held.
	v.mu.Lock()
	v.shiftDown = false
	v.mu.Unlock()
}

// AcceptsTab keeps Tab in the terminal. Without it Fyne treats Tab as focus
// traversal and never delivers it (see window.capturesTab), which costs the
// shell its completion key and full-screen apps their navigation.
func (v *termView) AcceptsTab() bool { return true }

// KeyDown/KeyUp track modifier state, which fyne.KeyEvent does not carry.
// Shift is never reported as a shortcut modifier either — the glfw driver
// explicitly skips building a CustomShortcut for shift-only combos — so
// watching the shift keys themselves is the only way to tell Tab from
// Shift+Tab.
func (v *termView) KeyDown(k *fyne.KeyEvent) { v.trackShift(k.Name, true) }
func (v *termView) KeyUp(k *fyne.KeyEvent)   { v.trackShift(k.Name, false) }

func (v *termView) trackShift(name fyne.KeyName, down bool) {
	if name != desktop.KeyShiftLeft && name != desktop.KeyShiftRight {
		return
	}
	v.mu.Lock()
	v.shiftDown = down
	v.mu.Unlock()
}

func (v *termView) TypedRune(r rune) {
	v.write([]byte(string(r)))
}

func (v *termView) TypedKey(k *fyne.KeyEvent) {
	if k.Name == fyne.KeyTab {
		v.mu.Lock()
		shift := v.shiftDown
		v.mu.Unlock()
		if shift {
			v.write(termBacktab) // CSI Z, the standard Shift+Tab encoding
			return
		}
	}
	if b, ok := termKeyBytes[k.Name]; ok {
		if (k.Name == fyne.KeyReturn || k.Name == fyne.KeyEnter) && v.onCmdStart != nil {
			v.onCmdStart()
		}
		v.write(b)
	}
}

// TypedShortcut handles ctrl-combos as terminal control bytes (Ctrl+C = SIGINT,
// etc.); Paste writes the clipboard (guarded for multiline). Fyne otherwise
// swallows Ctrl+C/V/X/A.
func (v *termView) TypedShortcut(s fyne.Shortcut) {
	switch s.ShortcutName() {
	case "Paste":
		v.paste()
	case "Copy":
		// With text selected Ctrl+C copies (the VS Code / Windows Terminal
		// rule); otherwise it interrupts. Sending 0x03 regardless cancelled
		// whatever was running — e.g. a Claude CLI request — on every copy.
		// Ctrl+Insert (Secondary) only ever copies: it has no meaning as a
		// control byte, and key remappers send it for a Mac-style Cmd+C.
		copied := v.copyActiveSelection()
		if c, ok := s.(*fyne.ShortcutCopy); ok && c.Secondary {
			return
		}
		if !copied {
			v.write([]byte{0x03})
		}
	case "Cut":
		v.write([]byte{0x18})
	case "SelectAll":
		v.write([]byte{0x01})
	case "Undo":
		v.write([]byte{0x1a})
	case "Redo":
		v.write([]byte{0x19})
	default:
		if cs, ok := s.(*desktop.CustomShortcut); ok && cs.Modifier&fyne.KeyModifierControl != 0 {
			// Ctrl+Shift+C/V are the Linux terminal clipboard keys. Fyne
			// reports them as custom shortcuts, so without this they fell
			// through to ctrlByte and Ctrl+Shift+C sent an interrupt.
			if cs.Modifier&fyne.KeyModifierShift != 0 {
				switch cs.KeyName {
				case fyne.KeyC:
					v.copyActiveSelection()
					return
				case fyne.KeyV:
					v.paste()
					return
				}
				// The focused widget gets shortcuts instead of the window.
				if v.ui.runShortcut(cs) {
					return
				}
			}
			if b, ok := ctrlByte(cs.KeyName); ok {
				v.write([]byte{b})
			}
		}
	}
}

// paste writes the clipboard to the shell, confirming first for multiline pastes
// (the same guard as the PTY terminal) unless disabled. With no text on the
// clipboard (an image, say) it forwards a literal Ctrl+V instead, so the
// program running in the shell can read the clipboard itself — this is how
// Claude Code picks up a pasted screenshot.
func (v *termView) paste() {
	txt := fyne.CurrentApp().Clipboard().Content()
	if txt == "" {
		v.write([]byte{0x16})
		return
	}
	v.insert(txt)
}

// insert enters a text as if it was pasted, with the same guard.
func (v *termView) insert(txt string) {
	if strings.Contains(strings.TrimRight(txt, "\n"), "\n") && !v.ui.app.GetGlobalConfig().DisablePasteWarning {
		lines := strings.Count(strings.TrimRight(txt, "\n"), "\n") + 1
		v.ui.do(func() {
			dialog.NewConfirm("Paste",
				fmt.Sprintf("Paste %d lines into the terminal?", lines),
				func(ok bool) {
					if ok {
						if v.onCmdStart != nil {
							v.onCmdStart()
						}
						v.write([]byte(txt))
					}
					if c := fyne.CurrentApp().Driver().CanvasForObject(v); c != nil {
						c.Focus(v)
					}
				}, v.ui.win).Show()
		})
		return
	}
	v.write([]byte(txt))
}

// ---- mouse: focus, selection (copy-on-select), wheel scrollback ----

func (v *termView) MouseDown(ev *desktop.MouseEvent) {
	if c := fyne.CurrentApp().Driver().CanvasForObject(v); c != nil {
		c.Focus(v)
	}
	switch ev.Button {
	case desktop.MouseButtonPrimary:
		col, row := v.cellAt(ev.Position)
		v.mu.Lock()
		v.selecting = true
		v.selActive = false
		v.selAnchor = cellPos{col, row}
		v.selHead = v.selAnchor
		v.mu.Unlock()
		v.scheduleRender()
	case desktop.MouseButtonSecondary:
		v.paste()
	}
}

func (v *termView) MouseUp(*desktop.MouseEvent) {
	v.mu.Lock()
	clear := v.selecting && !v.selActive // a plain click clears any selection
	if clear {
		v.selActive = false
	}
	v.selecting = false
	v.mu.Unlock()
	if clear {
		v.scheduleRender()
	}
}

func (v *termView) Dragged(ev *fyne.DragEvent) {
	col, row := v.cellAt(ev.Position)
	v.mu.Lock()
	if v.selecting {
		v.selActive = true
		v.selHead = cellPos{col, row}
	}
	v.mu.Unlock()
	v.scheduleRender()
}

func (v *termView) DragEnd() {
	v.mu.Lock()
	copyIt := v.selActive
	v.selecting = false
	v.mu.Unlock()
	if copyIt {
		v.copySelection()
	}
}

// copyActiveSelection copies the highlighted selection, if there is one, and
// clears it, reporting whether it did. Copy-on-select already put the text on
// the clipboard, but Ctrl+C after selecting is a reflex and must not interrupt.
func (v *termView) copyActiveSelection() bool {
	v.mu.Lock()
	active := v.selActive && !v.selecting
	if active {
		v.selActive = false
	}
	v.mu.Unlock()
	if !active {
		return false
	}
	v.copySelection()
	v.scheduleRender()
	return true
}

// copySelection extracts the selected text (viewport-mapped; see
// selectionText for how wrapped rows and indents are handled) and puts it on
// the clipboard — copy-on-select.
func (v *termView) copySelection() {
	v.mu.Lock()
	scrollOff := v.scrollOff
	start, end := normSel(v.selAnchor, v.selHead)
	v.mu.Unlock()

	// Cell reads stay under emMu — viewportCell returns live emulator memory —
	// but the clipboard write below must not: it hops to the main thread, which
	// may itself be waiting on emMu in Resize.
	v.emMu.Lock()
	w := v.em.Width()
	sbLen := v.em.ScrollbackLen()
	txt := selectionText(w, start, end, func(x, y int) *uv.Cell {
		return v.viewportCell(x, y, scrollOff, sbLen)
	})
	v.emMu.Unlock()

	if txt != "" {
		fyne.CurrentApp().Clipboard().SetContent(txt)
	}
}

// mouseTrackingModes are the modes that make the emulator report the mouse
// (the ones SendMouse checks); index i is bit i of mouseModes.
var mouseTrackingModes = [...]ansi.DECMode{
	ansi.ModeMouseX10, ansi.ModeMouseNormal, ansi.ModeMouseHighlight,
	ansi.ModeMouseButtonEvent, ansi.ModeMouseAnyEvent,
}

// noteMouseMode is the emulator mode callback filter: it keeps mouseModes in
// step with the mouse-tracking modes the program toggles.
func (v *termView) noteMouseMode(m ansi.Mode, on bool) {
	for i, mm := range mouseTrackingModes {
		if m == ansi.Mode(mm) {
			if bit := uint32(1) << i; on {
				v.mouseModes.Or(bit)
			} else {
				v.mouseModes.And(^bit)
			}
			return
		}
	}
}

// mouseTracking reports whether the program asked for mouse reports.
func (v *termView) mouseTracking() bool { return v.mouseModes.Load() > 0 }

func (v *termView) Scrolled(ev *fyne.ScrollEvent) {
	if v.mouseTracking() {
		// The program handles scrolling itself (Claude CLI, TUIs with mouse
		// support): report the wheel at the pointer's cell. The emulator
		// encodes it for whichever mode/encoding is on and pushes it through
		// the reply pipe, which replyLoop forwards to the PTY. Clicks and
		// drags stay local so select-to-copy keeps working (as Shift+drag
		// would in a stock terminal).
		col, row := v.cellAt(ev.Position)
		btn := uv.MouseWheelUp
		if ev.Scrolled.DY < 0 {
			btn = uv.MouseWheelDown
		}
		v.em.SendMouse(uv.MouseWheelEvent{X: col, Y: row, Button: btn})
		return
	}
	if v.em.IsAltScreen() {
		// full-screen app (vim/less/htop): drive it with arrow keys
		key := []byte("\x1b[A")
		if ev.Scrolled.DY < 0 {
			key = []byte("\x1b[B")
		}
		for i := 0; i < 3; i++ {
			v.sendPTY(key)
		}
		return
	}
	v.mu.Lock()
	sbLen := v.em.ScrollbackLen()
	if ev.Scrolled.DY > 0 {
		v.scrollOff += 3
	} else {
		v.scrollOff -= 3
	}
	if v.scrollOff < 0 {
		v.scrollOff = 0
	}
	if v.scrollOff > sbLen {
		v.scrollOff = sbLen
	}
	v.mu.Unlock()
	v.scheduleRender()
}

// cellAt maps a widget position to a grid cell by the real cell size (see
// grideditor.cellAt for why not proportionally).
func (v *termView) cellAt(pos fyne.Position) (col, row int) {
	v.mu.Lock()
	cols, rows, scale, at := v.lastCols, v.lastRows, v.scale, v.at
	if v.others != [2]int{} {
		cols, rows = v.others[0], v.others[1]
	}
	devW, devH := v.devW, v.devH
	v.mu.Unlock()
	if at == nil || cols == 0 || rows == 0 || at.cellW == 0 || at.cellH == 0 {
		return 0, 0
	}
	cw, ch := at.cellW, at.cellH
	if scale <= 0 {
		scale = 1
	}
	scale *= float32(shrinkOf(cols*cw, rows*ch, devW, devH))
	col = int(pos.X * scale / float32(cw))
	row = int(pos.Y * scale / float32(ch))
	return clampInt(col, 0, cols-1), clampInt(row, 0, rows-1)
}

// syncScale re-runs the size math when the canvas scale changed under us.
// Dragging a window to a monitor with a different DPI keeps the widget's
// logical size, so Resize may never fire — but the image would then be built
// for the old scale and get stretched. Called on every frame swap, so the
// surface always matches the scale it is about to be drawn at.
// UI goroutine only (it queries the canvas).
func (v *termView) syncScale() {
	cur := canvasScaleOf(v)
	v.mu.Lock()
	stale := cur != v.scale
	v.mu.Unlock()
	if stale {
		v.Resize(v.Size()) // sets scale/atlas/devW/devH and reschedules a render
	}
}

// Resize adjusts the PTY + emulator to the new pixel size (debounced).
func (v *termView) Resize(size fyne.Size) {
	v.BaseWidget.Resize(size)

	// Work in device pixels: the atlas is rasterized for this scale, so cell
	// metrics and the surface are physical, not logical.
	scale := canvasScaleOf(v)
	at, err := atlasForScale(scale)
	if err != nil {
		at = v.at // keep the current atlas rather than losing the grid
	}
	devW := int(float64(size.Width)*float64(scale) + 0.5)
	devH := int(float64(size.Height)*float64(scale) + 0.5)
	cols := devW / at.cellW
	rows := devH / at.cellH
	if cols < 1 || rows < 1 {
		return
	}
	// em.Resize restructures the screen buffer, so it takes emMu like any other
	// emulator mutation (lock order is always mu → emMu).
	v.mu.Lock()
	if v.others == [2]int{} { // else see sized
		v.emMu.Lock()
		v.em.Resize(cols, rows)
		v.emMu.Unlock()
	}
	v.at, v.scale = at, scale
	v.devW, v.devH = devW, devH
	v.lastCols, v.lastRows = cols, rows
	started := v.started
	if v.resizeTimer != nil {
		v.resizeTimer.Stop()
	}
	if started {
		v.resizeTimer = time.AfterFunc(40*time.Millisecond, func() {
			v.backend.resize(cols, rows)
		})
	}
	v.mu.Unlock()
	v.scheduleRender()
}

// ---- helpers ----

// normSel orders two selection endpoints into reading order (start <= end).
func normSel(a, b cellPos) (start, end cellPos) {
	if b.row < a.row || (b.row == a.row && b.col < a.col) {
		return b, a
	}
	return a, b
}

// inSel reports whether cell (x,y) falls within the linear text selection.
func inSel(x, y int, start, end cellPos) bool {
	if y < start.row || y > end.row {
		return false
	}
	if start.row == end.row {
		return x >= start.col && x <= end.col
	}
	if y == start.row {
		return x >= start.col
	}
	if y == end.row {
		return x <= end.col
	}
	return true
}

// ctrlByte maps a Ctrl+<letter> shortcut to its control byte (Ctrl+A=1..Ctrl+Z=26).
func ctrlByte(k fyne.KeyName) (byte, bool) {
	s := string(k)
	if len(s) == 1 && s[0] >= 'A' && s[0] <= 'Z' {
		return s[0] - 'A' + 1, true
	}
	return 0, false
}

// termBacktab is CSI Z (cursor backward tabulation) — how terminals encode
// Shift+Tab. Readline, vim's <S-Tab>, and TUI apps that cycle backwards all
// expect this; plain \t would read as an ordinary Tab.
var termBacktab = []byte("\x1b[Z")

var termKeyBytes = map[fyne.KeyName][]byte{
	fyne.KeyReturn: {'\r'}, fyne.KeyEnter: {'\r'},
	fyne.KeyBackspace: {0x7f}, fyne.KeyTab: {'\t'}, fyne.KeyEscape: {0x1b},
	fyne.KeyUp: []byte("\x1b[A"), fyne.KeyDown: []byte("\x1b[B"),
	fyne.KeyRight: []byte("\x1b[C"), fyne.KeyLeft: []byte("\x1b[D"),
	fyne.KeyHome: []byte("\x1b[H"), fyne.KeyEnd: []byte("\x1b[F"),
	fyne.KeyPageUp: []byte("\x1b[5~"), fyne.KeyPageDown: []byte("\x1b[6~"),
	fyne.KeyDelete: []byte("\x1b[3~"), fyne.KeyInsert: []byte("\x1b[2~"),
	fyne.KeyF1: []byte("\x1bOP"), fyne.KeyF2: []byte("\x1bOQ"),
	fyne.KeyF3: []byte("\x1bOR"), fyne.KeyF4: []byte("\x1bOS"),
	fyne.KeyF5: []byte("\x1b[15~"), fyne.KeyF6: []byte("\x1b[17~"),
	fyne.KeyF7: []byte("\x1b[18~"), fyne.KeyF8: []byte("\x1b[19~"),
	fyne.KeyF9: []byte("\x1b[20~"), fyne.KeyF10: []byte("\x1b[21~"),
	fyne.KeyF11: []byte("\x1b[23~"), fyne.KeyF12: []byte("\x1b[24~"),
}
