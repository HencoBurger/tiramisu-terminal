package ui

import (
	"encoding/base64"
	"image"
	"image/color"
	"sync"
	"time"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/canvas"
	"fyne.io/fyne/v2/driver/desktop"
	"fyne.io/fyne/v2/widget"

	uv "github.com/charmbracelet/ultraviolet"
	vt "github.com/charmbracelet/x/vt"
)

// termView renders a shell terminal directly with the glyph atlas, driven by a
// headless VT emulator (charmbracelet/x/vt) instead of the fyne-io/terminal
// widget — the same fast render path the editor uses, applied to arbitrary shell
// output. PTY bytes feed the emulator; the emulator's cell grid is blitted into
// one image; keystrokes are encoded back to the PTY.
//
// MVP: no split-aware scrollback, OSC-133 notifications, mouse selection, or
// paste guard yet (those live on the fyne-io/terminal path). Gated by
// TIRAMISU_ATLAS_TERM in termpanel.
type termView struct {
	widget.BaseWidget

	ui  *UI
	id  string
	at  *glyphAtlas
	img *canvas.Image
	em  *vt.SafeEmulator

	defFg, defBg color.NRGBA

	mu              sync.Mutex
	started         bool
	lastCols        int
	lastRows        int
	unsub           func()
	resizeTimer     *time.Timer
	renderScheduled bool
}

func newTermView(u *UI, id string) (*termView, error) {
	at, err := newGlyphAtlas()
	if err != nil {
		return nil, err
	}
	v := &termView{
		ui:       u,
		id:       id,
		at:       at,
		img:      canvas.NewImageFromImage(image.NewRGBA(image.Rect(0, 0, 1, 1))),
		em:       vt.NewSafeEmulator(80, 24),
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
// size (default until Resize has run). Called from onShow. Boot runs off the UI
// goroutine; Resize afterward just adjusts the PTY/emulator size.
func (v *termView) start(boot func(cols, rows int)) {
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
		_, _ = v.em.Write(data)
		v.scheduleRender()
	})

	v.mu.Lock()
	cols, rows := v.lastCols, v.lastRows
	v.started = true
	v.mu.Unlock()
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

// ---- rendering ----

// scheduleRender coalesces bursty PTY output into ~<80fps repaints.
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

func (v *termView) render() {
	w, h := v.em.Width(), v.em.Height()
	if w == 0 || h == 0 {
		return
	}
	cw, ch := v.at.cellW, v.at.cellH
	buf := image.NewRGBA(image.Rect(0, 0, w*cw, h*ch))
	pix, stride := buf.Pix, buf.Stride
	cur := v.em.CursorPosition()

	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			r := ' '
			fg, bg := v.defFg, v.defBg
			if cell := v.em.CellAt(x, y); cell != nil {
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
			if x == cur.X && y == cur.Y {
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
	})
}

// ---- widget: focus, keyboard, mouse, resize ----

func (v *termView) write(b []byte) {
	if len(b) == 0 {
		return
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
		v.write(b)
	}
}

// TypedShortcut handles ctrl-combos as terminal control bytes (Ctrl+C = SIGINT,
// etc.); Paste writes the clipboard. Fyne otherwise swallows Ctrl+C/V/X/A.
func (v *termView) TypedShortcut(s fyne.Shortcut) {
	switch s.ShortcutName() {
	case "Paste":
		if txt := fyne.CurrentApp().Clipboard().Content(); txt != "" {
			v.write([]byte(txt))
		}
	case "Copy": // no selection model yet → interrupt, the terminal meaning
		v.write([]byte{0x03})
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

func (v *termView) MouseDown(*desktop.MouseEvent) {
	if c := fyne.CurrentApp().Driver().CanvasForObject(v); c != nil {
		c.Focus(v)
	}
}
func (v *termView) MouseUp(*desktop.MouseEvent) {}

// Resize recomputes the grid from the pixel size and launches the shell on the
// first size (via boot), or resizes the PTY + emulator afterwards (debounced).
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
