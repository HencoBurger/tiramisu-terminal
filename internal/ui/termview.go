package ui

import (
	"encoding/base64"
	"fmt"
	"image"
	"image/color"
	"strings"
	"sync"
	"time"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/canvas"
	"fyne.io/fyne/v2/dialog"
	"fyne.io/fyne/v2/driver/desktop"
	"fyne.io/fyne/v2/widget"

	uv "github.com/charmbracelet/ultraviolet"
	vt "github.com/charmbracelet/x/vt"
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

	// hooks wired by termPane: raw PTY output (OSC-133 scan), command start
	// (Enter/paste), input activity (which pane is active), and a one-shot
	// first-frame-painted signal (hides the restore spinner).
	outputHook func([]byte)
	onCmdStart func()
	onInput    func()
	onReady    func()
	readyFired bool

	mu              sync.Mutex
	started         bool
	lastCols        int
	lastRows        int
	unsub           func()
	resizeTimer     *time.Timer
	renderScheduled bool

	ringMu sync.Mutex
	ring   []byte // raw PTY output captured for scrollback persistence

	scrollOff int // lines scrolled up from the live bottom (0 = bottom)

	// selection in viewport cell coords
	selecting bool
	selActive bool
	selAnchor cellPos
	selHead   cellPos
}

type cellPos struct{ col, row int }

func newTermView(u *UI, id string) (*termView, error) {
	at, err := newGlyphAtlas()
	if err != nil {
		return nil, err
	}
	em := vt.NewSafeEmulator(80, 24)
	em.SetScrollbackSize(5000)
	v := &termView{
		ui:       u,
		id:       id,
		at:       at,
		img:      canvas.NewImageFromImage(image.NewRGBA(image.Rect(0, 0, 1, 1))),
		em:       em,
		defFg:    color.NRGBA{200, 200, 200, 255},
		defBg:    color.NRGBA{30, 30, 30, 255},
		lastCols: 80,
		lastRows: 24,
	}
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

	v.unsub = v.ui.app.Bus.Subscribe("terminal:output", func(args []any) {
		if len(args) != 2 {
			return
		}
		if sid, _ := args[0].(string); sid != v.id {
			return
		}
		b64, _ := args[1].(string)
		data, err := base64.StdEncoding.DecodeString(b64)
		if err != nil || len(data) == 0 {
			return
		}
		if v.outputHook != nil {
			v.outputHook(data)
		}
		v.captureRing(data)
		_, _ = v.em.Write(data)
		v.scheduleRender()
	})

	if boot != nil {
		go boot(cols, rows)
	}
}

func (v *termView) close() {
	if v.unsub != nil {
		v.unsub()
	}
	_ = v.ui.app.TerminalStop(v.id)
}

// captureRing tees raw PTY output into a bounded ring for scrollback persistence.
func (v *termView) captureRing(data []byte) {
	v.ringMu.Lock()
	v.ring = append(v.ring, data...)
	if len(v.ring) > maxRingBytes {
		v.ring = v.ring[len(v.ring)-maxRingBytes:]
	}
	v.ringMu.Unlock()
}

func (v *termView) snapshotRing() []byte {
	v.ringMu.Lock()
	defer v.ringMu.Unlock()
	return append([]byte{}, v.ring...)
}

// ---- rendering ----

func (v *termView) scheduleRender() {
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.renderScheduled {
		return
	}
	v.renderScheduled = true
	time.AfterFunc(12*time.Millisecond, func() {
		v.mu.Lock()
		v.renderScheduled = false
		v.mu.Unlock()
		v.render()
	})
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

func (v *termView) render() {
	w, h := v.em.Width(), v.em.Height()
	if w == 0 || h == 0 {
		return
	}
	v.mu.Lock()
	scrollOff := v.scrollOff
	if sbLen := v.em.ScrollbackLen(); scrollOff > sbLen {
		scrollOff = sbLen
		v.scrollOff = sbLen
	}
	selActive := v.selActive
	selStart, selEnd := normSel(v.selAnchor, v.selHead)
	v.mu.Unlock()

	sbLen := v.em.ScrollbackLen()
	cur := v.em.CursorPosition()
	cw, ch := v.at.cellW, v.at.cellH
	buf := image.NewRGBA(image.Rect(0, 0, w*cw, h*ch))
	pix, stride := buf.Pix, buf.Stride

	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			r := ' '
			fg, bg := v.defFg, v.defBg
			if cell := v.viewportCell(x, y, scrollOff, sbLen); cell != nil {
				if cell.Content != "" {
					if rs := []rune(cell.Content); len(rs) > 0 {
						r = rs[0]
					}
				}
				fg = toNRGBA(cell.Style.Fg, v.defFg)
				bg = toNRGBA(cell.Style.Bg, v.defBg)
				if cell.Style.Attrs&uv.AttrReverse != 0 {
					fg, bg = bg, fg
				}
			}
			if selActive && inSel(x, y, selStart, selEnd) {
				fg, bg = bg, fg
			}
			if scrollOff == 0 && x == cur.X && y == cur.Y {
				fg, bg = bg, fg
			}
			ox, oy := x*cw, y*ch
			for py := 0; py < ch; py++ {
				o := (oy+py)*stride + ox*4
				for px := 0; px < cw; px++ {
					pix[o], pix[o+1], pix[o+2], pix[o+3] = bg.R, bg.G, bg.B, 255
					o += 4
				}
			}
			m := v.at.mask(r)
			for py := 0; py < ch; py++ {
				mo := py * m.Stride
				o := (oy+py)*stride + ox*4
				for px := 0; px < cw; px++ {
					if a := uint32(m.Pix[mo]); a != 0 {
						inv := 255 - a
						pix[o] = uint8((uint32(fg.R)*a + uint32(pix[o])*inv) / 255)
						pix[o+1] = uint8((uint32(fg.G)*a + uint32(pix[o+1])*inv) / 255)
						pix[o+2] = uint8((uint32(fg.B)*a + uint32(pix[o+2])*inv) / 255)
					}
					mo++
					o += 4
				}
			}
		}
	}

	fyne.Do(func() {
		v.img.Image = buf
		v.img.Refresh()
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

// ---- input ----

func (v *termView) write(b []byte) {
	if len(b) == 0 {
		return
	}
	// Any keystroke jumps back to the live bottom.
	v.mu.Lock()
	changed := v.scrollOff != 0
	v.scrollOff = 0
	v.mu.Unlock()
	if changed {
		v.scheduleRender()
	}
	if v.onInput != nil {
		v.onInput()
	}
	_ = v.ui.app.TerminalInput(v.id, base64.StdEncoding.EncodeToString(b))
}

func (v *termView) FocusGained() {}
func (v *termView) FocusLost()   {}
func (v *termView) TypedRune(r rune) {
	v.write([]byte(string(r)))
}
func (v *termView) TypedKey(k *fyne.KeyEvent) {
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
		v.write([]byte{0x03}) // no selection here → interrupt, the terminal meaning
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
			if b, ok := ctrlByte(cs.KeyName); ok {
				v.write([]byte{b})
			}
		}
	}
}

// paste writes the clipboard to the shell, confirming first for multiline pastes
// (the same guard as the PTY terminal) unless disabled.
func (v *termView) paste() {
	txt := fyne.CurrentApp().Clipboard().Content()
	if txt == "" {
		return
	}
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

// copySelection extracts the selected text (viewport-mapped, trailing spaces
// trimmed per line) and puts it on the clipboard — copy-on-select.
func (v *termView) copySelection() {
	w := v.em.Width()
	v.mu.Lock()
	scrollOff := v.scrollOff
	start, end := normSel(v.selAnchor, v.selHead)
	v.mu.Unlock()
	sbLen := v.em.ScrollbackLen()

	var b strings.Builder
	for row := start.row; row <= end.row; row++ {
		c0, c1 := 0, w-1
		if row == start.row {
			c0 = start.col
		}
		if row == end.row {
			c1 = end.col
		}
		var line strings.Builder
		for x := c0; x <= c1 && x < w; x++ {
			s := " "
			if cell := v.viewportCell(x, row, scrollOff, sbLen); cell != nil && cell.Content != "" {
				s = cell.Content
			}
			line.WriteString(s)
		}
		b.WriteString(strings.TrimRight(line.String(), " "))
		if row != end.row {
			b.WriteByte('\n')
		}
	}
	if txt := b.String(); txt != "" {
		fyne.CurrentApp().Clipboard().SetContent(txt)
	}
}

func (v *termView) Scrolled(ev *fyne.ScrollEvent) {
	if v.em.IsAltScreen() {
		// full-screen app (vim/less/htop): drive it with arrow keys
		key := []byte("\x1b[A")
		if ev.Scrolled.DY < 0 {
			key = []byte("\x1b[B")
		}
		for i := 0; i < 3; i++ {
			_ = v.ui.app.TerminalInput(v.id, base64.StdEncoding.EncodeToString(key))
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

func (v *termView) cellAt(pos fyne.Position) (col, row int) {
	sz := v.Size()
	v.mu.Lock()
	cols, rows := v.lastCols, v.lastRows
	v.mu.Unlock()
	if sz.Width <= 0 || sz.Height <= 0 || cols == 0 || rows == 0 {
		return 0, 0
	}
	col = int(pos.X / sz.Width * float32(cols))
	row = int(pos.Y / sz.Height * float32(rows))
	if col < 0 {
		col = 0
	}
	if row < 0 {
		row = 0
	}
	if col >= cols {
		col = cols - 1
	}
	if row >= rows {
		row = rows - 1
	}
	return col, row
}

// Resize adjusts the PTY + emulator to the new pixel size (debounced).
func (v *termView) Resize(size fyne.Size) {
	v.BaseWidget.Resize(size)
	cols := int(size.Width) / v.at.cellW
	rows := int(size.Height) / v.at.cellH
	if cols < 1 || rows < 1 {
		return
	}
	v.mu.Lock()
	v.lastCols, v.lastRows = cols, rows
	v.em.Resize(cols, rows)
	started := v.started
	if v.resizeTimer != nil {
		v.resizeTimer.Stop()
	}
	if started {
		id := v.id
		v.resizeTimer = time.AfterFunc(40*time.Millisecond, func() {
			_ = v.ui.app.TerminalResize(id, cols, rows)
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

// toNRGBA converts a terminal cell color (nil = default) to 8-bit RGBA.
func toNRGBA(c color.Color, def color.NRGBA) color.NRGBA {
	if c == nil {
		return def
	}
	r, g, b, _ := c.RGBA()
	return color.NRGBA{R: uint8(r >> 8), G: uint8(g >> 8), B: uint8(b >> 8), A: 255}
}

// ctrlByte maps a Ctrl+<letter> shortcut to its control byte (Ctrl+A=1..Ctrl+Z=26).
func ctrlByte(k fyne.KeyName) (byte, bool) {
	s := string(k)
	if len(s) == 1 && s[0] >= 'A' && s[0] <= 'Z' {
		return s[0] - 'A' + 1, true
	}
	return 0, false
}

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
