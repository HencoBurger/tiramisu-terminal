package ui

import (
	"image"
	"image/color"
	"strings"
	"sync"
	"time"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/canvas"
	"fyne.io/fyne/v2/driver/desktop"
	"fyne.io/fyne/v2/theme"
	"fyne.io/fyne/v2/widget"

	xfont "golang.org/x/image/font"
	"golang.org/x/image/font/opentype"
	"golang.org/x/image/math/fixed"

	"tiramisu/internal/app"
)

// grideditor renders an embedded nvim (nvim_ui_attach, ext_linegrid) directly:
// it applies nvim's structured redraw events to a grid model and blits the whole
// grid into a single image via a cached glyph atlas — no terminal emulator, no
// per-cell canvas objects. It is a focusable widget that forwards keyboard,
// shortcuts, and mouse to nvim. See cmd/spike-uiattach for the measurement that
// motivated this (~1.5ms/frame vs TextGrid's ~35ms).

type gridAttr struct {
	fg, bg        int // 0xRRGGBB, or -1 = default
	reverse, bold bool
	italic        bool
}

type gridCell struct {
	r  rune
	hl int
}

// glyphAtlas rasterizes each glyph once into a cached coverage mask sized to the
// fixed monospace cell.
type glyphAtlas struct {
	face         xfont.Face
	cellW, cellH int
	ascent       int
	cache        map[rune]*image.Alpha
}

func newGlyphAtlas() (*glyphAtlas, error) {
	res := theme.DefaultTheme().Font(fyne.TextStyle{Monospace: true})
	ft, err := opentype.Parse(res.Content())
	if err != nil {
		return nil, err
	}
	size := float64(theme.TextSize())
	if size < 8 {
		size = 14
	}
	face, err := opentype.NewFace(ft, &opentype.FaceOptions{Size: size, DPI: 72, Hinting: xfont.HintingFull})
	if err != nil {
		return nil, err
	}
	m := face.Metrics()
	adv, _ := face.GlyphAdvance('M')
	a := &glyphAtlas{
		face:   face,
		cellW:  adv.Ceil(),
		cellH:  m.Height.Ceil(),
		ascent: m.Ascent.Ceil(),
		cache:  map[rune]*image.Alpha{},
	}
	if a.cellW < 1 {
		a.cellW = 8
	}
	if a.cellH < 1 {
		a.cellH = 16
	}
	return a, nil
}

func (a *glyphAtlas) mask(r rune) *image.Alpha {
	if m, ok := a.cache[r]; ok {
		return m
	}
	m := image.NewAlpha(image.Rect(0, 0, a.cellW, a.cellH))
	if r != ' ' && r != 0 {
		d := &xfont.Drawer{Dst: m, Src: image.Opaque, Face: a.face, Dot: fixed.P(0, a.ascent)}
		d.DrawString(string(r))
	}
	a.cache[r] = m
	return m
}

type grideditor struct {
	widget.BaseWidget

	at  *glyphAtlas
	img *canvas.Image

	mu     sync.Mutex
	client *app.NvimClient

	// grid model, mutated only on the redraw goroutine.
	w, h           int
	cells          [][]gridCell
	curRow, curCol int
	hl             map[int]gridAttr
	defFg, defBg   color.NRGBA

	lastCols, lastRows int
	attached           bool
	resizeTimer        *time.Timer
}

func newGridEditor() (*grideditor, error) {
	at, err := newGlyphAtlas()
	if err != nil {
		return nil, err
	}
	g := &grideditor{
		at:       at,
		img:      canvas.NewImageFromImage(image.NewRGBA(image.Rect(0, 0, 1, 1))),
		hl:       map[int]gridAttr{},
		defFg:    color.NRGBA{200, 200, 200, 255},
		defBg:    color.NRGBA{30, 30, 30, 255},
		lastCols: 80,
		lastRows: 24,
	}
	g.img.ScaleMode = canvas.ImageScalePixels
	g.img.FillMode = canvas.ImageFillStretch
	g.ExtendBaseWidget(g)
	return g, nil
}

func (g *grideditor) CreateRenderer() fyne.WidgetRenderer { return widget.NewSimpleRenderer(g.img) }

// attach wires the nvim connection and starts the UI stream at the current size.
func (g *grideditor) attach(client *app.NvimClient) {
	g.mu.Lock()
	g.client = client
	cols, rows := g.lastCols, g.lastRows
	g.attached = true
	g.mu.Unlock()
	_ = client.AttachUI(cols, rows)
}

func (g *grideditor) currentClient() *app.NvimClient {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.client
}

// ---- redraw protocol (runs on the go-client serve goroutine) ----

func (g *grideditor) onRedraw(updates ...[]interface{}) {
	for _, ev := range updates {
		if len(ev) == 0 {
			continue
		}
		name := mpStr(ev[0])
		tuples := ev[1:]
		switch name {
		case "grid_resize":
			for _, t := range tuples {
				a := t.([]interface{})
				g.resizeModel(mpInt(a[1]), mpInt(a[2]))
			}
		case "grid_clear":
			g.clearModel()
		case "default_colors_set":
			for _, t := range tuples {
				a := t.([]interface{})
				if fg := mpInt(a[0]); fg >= 0 {
					g.defFg = rgbColor(fg)
				}
				if bg := mpInt(a[1]); bg >= 0 {
					g.defBg = rgbColor(bg)
				}
			}
		case "hl_attr_define":
			for _, t := range tuples {
				g.defineHL(t.([]interface{}))
			}
		case "grid_line":
			for _, t := range tuples {
				g.gridLine(t.([]interface{}))
			}
		case "grid_scroll":
			for _, t := range tuples {
				g.gridScroll(t.([]interface{}))
			}
		case "grid_cursor_goto":
			for _, t := range tuples {
				a := t.([]interface{})
				g.curRow, g.curCol = mpInt(a[1]), mpInt(a[2])
			}
		case "flush":
			g.render()
		}
	}
}

func (g *grideditor) resizeModel(w, h int) {
	if w < 1 || h < 1 {
		return
	}
	cells := make([][]gridCell, h)
	for y := range cells {
		row := make([]gridCell, w)
		for x := range row {
			row[x] = gridCell{r: ' '}
		}
		cells[y] = row
	}
	for y := 0; y < h && y < g.h; y++ {
		for x := 0; x < w && x < g.w; x++ {
			cells[y][x] = g.cells[y][x]
		}
	}
	g.cells, g.w, g.h = cells, w, h
}

func (g *grideditor) clearModel() {
	for y := range g.cells {
		for x := range g.cells[y] {
			g.cells[y][x] = gridCell{r: ' '}
		}
	}
}

func (g *grideditor) defineHL(a []interface{}) {
	id := mpInt(a[0])
	m := mpStrMap(a[1])
	at := gridAttr{fg: -1, bg: -1}
	if v, ok := m["foreground"]; ok {
		at.fg = mpInt(v)
	}
	if v, ok := m["background"]; ok {
		at.bg = mpInt(v)
	}
	if v, ok := m["reverse"]; ok {
		at.reverse = mpBool(v)
	}
	if v, ok := m["bold"]; ok {
		at.bold = mpBool(v)
	}
	if v, ok := m["italic"]; ok {
		at.italic = mpBool(v)
	}
	g.hl[id] = at
}

func (g *grideditor) gridLine(a []interface{}) {
	row, col := mpInt(a[1]), mpInt(a[2])
	cells, _ := a[3].([]interface{})
	hl := 0
	for _, c := range cells {
		cs, _ := c.([]interface{})
		if len(cs) == 0 {
			continue
		}
		text := mpStr(cs[0])
		if len(cs) >= 2 && cs[1] != nil {
			hl = mpInt(cs[1])
		}
		repeat := 1
		if len(cs) >= 3 {
			repeat = mpInt(cs[2])
		}
		r := ' '
		if rs := []rune(text); len(rs) > 0 {
			r = rs[0]
		}
		for i := 0; i < repeat; i++ {
			if row >= 0 && row < g.h && col >= 0 && col < g.w {
				g.cells[row][col] = gridCell{r: r, hl: hl}
			}
			col++
		}
	}
}

func (g *grideditor) gridScroll(a []interface{}) {
	top, bot := mpInt(a[1]), mpInt(a[2])
	left, right := mpInt(a[3]), mpInt(a[4])
	rows := mpInt(a[5])
	if right > g.w {
		right = g.w
	}
	if bot > g.h {
		bot = g.h
	}
	if rows > 0 {
		for y := top; y < bot-rows; y++ {
			copy(g.cells[y][left:right], g.cells[y+rows][left:right])
		}
	} else if rows < 0 {
		for y := bot - 1; y >= top-rows; y-- {
			copy(g.cells[y][left:right], g.cells[y+rows][left:right])
		}
	}
}

func (g *grideditor) colorsFor(hl int) (fg, bg color.NRGBA) {
	fg, bg = g.defFg, g.defBg
	if a, ok := g.hl[hl]; ok {
		if a.fg >= 0 {
			fg = rgbColor(a.fg)
		}
		if a.bg >= 0 {
			bg = rgbColor(a.bg)
		}
		if a.reverse {
			fg, bg = bg, fg
		}
	}
	return
}

// render blits the whole grid into a fresh image (bg fill + alpha-blended glyph
// per cell) and swaps it in on the UI goroutine. A fresh buffer per frame keeps
// the async swap race-free.
func (g *grideditor) render() {
	if g.w == 0 || g.h == 0 {
		return
	}
	cw, ch := g.at.cellW, g.at.cellH
	buf := image.NewRGBA(image.Rect(0, 0, g.w*cw, g.h*ch))
	pix, stride := buf.Pix, buf.Stride

	for y := 0; y < g.h; y++ {
		for x := 0; x < g.w; x++ {
			c := g.cells[y][x]
			fg, bg := g.colorsFor(c.hl)
			if y == g.curRow && x == g.curCol {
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
			m := g.at.mask(c.r)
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
		g.img.Image = buf
		g.img.Refresh()
	})
}

// ---- widget: focus, keyboard, shortcuts, mouse ----

func (g *grideditor) send(keys string) {
	if c := g.currentClient(); c != nil {
		go c.Input(keys)
	}
}

// Focusable
func (g *grideditor) FocusGained() {}
func (g *grideditor) FocusLost()   {}
func (g *grideditor) TypedRune(r rune) {
	if r == '<' {
		g.send("<lt>")
		return
	}
	g.send(string(r))
}
func (g *grideditor) TypedKey(k *fyne.KeyEvent) {
	if s, ok := gridSpecialKeys[k.Name]; ok {
		g.send(s)
	}
}

// Shortcutable — receives standard (Copy/Paste/…) and custom (Ctrl+letter)
// shortcuts when focused; Fyne's driver would otherwise swallow Ctrl+C/V/X/A.
func (g *grideditor) TypedShortcut(s fyne.Shortcut) {
	switch s.ShortcutName() {
	case "Copy":
		g.send("<C-c>")
	case "Paste":
		g.send("<C-v>")
	case "Cut":
		g.send("<C-x>")
	case "SelectAll":
		g.send("<C-a>")
	case "Undo":
		g.send("<C-z>")
	case "Redo":
		g.send("<C-y>")
	default:
		if cs, ok := s.(*desktop.CustomShortcut); ok {
			if keys := shortcutToKeys(cs); keys != "" {
				g.send(keys)
			}
		}
	}
}

// mouseButton maps a Fyne mouse button to nvim's button name. Middle/other are
// dropped: nvim's middle-click pastes the primary selection, which raises a
// blocking E21 on a non-modifiable buffer (the file tree).
func mouseButton(b desktop.MouseButton) string {
	switch b {
	case desktop.MouseButtonPrimary:
		return "left"
	case desktop.MouseButtonSecondary:
		return "right"
	}
	return ""
}

// Mouseable + Draggable + Scrollable
func (g *grideditor) MouseDown(ev *desktop.MouseEvent) {
	if c := fyne.CurrentApp().Driver().CanvasForObject(g); c != nil {
		c.Focus(g)
	}
	btn := mouseButton(ev.Button)
	if btn == "" {
		return
	}
	col, row := g.cellAt(ev.Position)
	g.mouse(btn, "press", col, row)
}
func (g *grideditor) MouseUp(ev *desktop.MouseEvent) {
	btn := mouseButton(ev.Button)
	if btn == "" {
		return
	}
	col, row := g.cellAt(ev.Position)
	g.mouse(btn, "release", col, row)
}
func (g *grideditor) Dragged(ev *fyne.DragEvent) {
	col, row := g.cellAt(ev.Position)
	g.mouse("left", "drag", col, row)
}
func (g *grideditor) DragEnd() {}
func (g *grideditor) Scrolled(ev *fyne.ScrollEvent) {
	action := "up"
	if ev.Scrolled.DY < 0 {
		action = "down"
	}
	col, row := g.cellAt(ev.Position)
	g.mouse("wheel", action, col, row)
}

func (g *grideditor) mouse(button, action string, col, row int) {
	if c := g.currentClient(); c != nil {
		go c.InputMouse(button, action, "", row, col)
	}
}

func (g *grideditor) cellAt(pos fyne.Position) (col, row int) {
	sz := g.Size()
	// Use the dimensions we asked nvim for (UI-thread owned) rather than the
	// model's w/h, which the redraw goroutine mutates — avoids a data race and
	// tracks the requested size even before nvim's grid_resize lands.
	g.mu.Lock()
	cols, rows := g.lastCols, g.lastRows
	g.mu.Unlock()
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
	return col, row
}

// Resize recomputes the grid size from the pixel size and tells nvim (debounced,
// so dragging the window doesn't spam try_resize).
func (g *grideditor) Resize(size fyne.Size) {
	g.BaseWidget.Resize(size)
	cols := int(size.Width) / g.at.cellW
	rows := int(size.Height) / g.at.cellH
	if cols < 1 || rows < 1 {
		return
	}
	g.mu.Lock()
	g.lastCols, g.lastRows = cols, rows
	attached := g.attached
	client := g.client
	if g.resizeTimer != nil {
		g.resizeTimer.Stop()
	}
	if attached && client != nil {
		g.resizeTimer = time.AfterFunc(40*time.Millisecond, func() {
			_ = client.ResizeUI(cols, rows)
		})
	}
	g.mu.Unlock()
}

// ---- helpers ----

var gridSpecialKeys = map[fyne.KeyName]string{
	fyne.KeyEscape: "<Esc>", fyne.KeyReturn: "<CR>", fyne.KeyEnter: "<CR>",
	fyne.KeyBackspace: "<BS>", fyne.KeyTab: "<Tab>", fyne.KeyDelete: "<Del>",
	fyne.KeyUp: "<Up>", fyne.KeyDown: "<Down>", fyne.KeyLeft: "<Left>", fyne.KeyRight: "<Right>",
	fyne.KeyHome: "<Home>", fyne.KeyEnd: "<End>", fyne.KeyPageUp: "<PageUp>", fyne.KeyPageDown: "<PageDown>",
	fyne.KeyF1: "<F1>", fyne.KeyF2: "<F2>", fyne.KeyF3: "<F3>", fyne.KeyF4: "<F4>",
	fyne.KeyF5: "<F5>", fyne.KeyF6: "<F6>", fyne.KeyF7: "<F7>", fyne.KeyF8: "<F8>",
	fyne.KeyF9: "<F9>", fyne.KeyF10: "<F10>", fyne.KeyF11: "<F11>", fyne.KeyF12: "<F12>",
}

func shortcutToKeys(cs *desktop.CustomShortcut) string {
	key := string(cs.KeyName)
	if len(key) == 1 {
		key = strings.ToLower(key)
	}
	mod := ""
	if cs.Modifier&fyne.KeyModifierControl != 0 {
		mod += "C-"
	}
	if cs.Modifier&fyne.KeyModifierAlt != 0 {
		mod += "M-"
	}
	if cs.Modifier&fyne.KeyModifierSuper != 0 {
		mod += "D-"
	}
	if mod == "" {
		return ""
	}
	return "<" + mod + key + ">"
}

func rgbColor(n int) color.NRGBA {
	return color.NRGBA{R: uint8(n >> 16), G: uint8(n >> 8), B: uint8(n), A: 255}
}

func mpInt(v interface{}) int {
	switch n := v.(type) {
	case int64:
		return int(n)
	case uint64:
		return int(n)
	case int:
		return n
	case float64:
		return int(n)
	}
	return 0
}

func mpStr(v interface{}) string {
	switch s := v.(type) {
	case string:
		return s
	case []byte:
		return string(s)
	}
	return ""
}

func mpBool(v interface{}) bool {
	b, _ := v.(bool)
	return b
}

func mpStrMap(v interface{}) map[string]interface{} {
	switch m := v.(type) {
	case map[string]interface{}:
		return m
	case map[interface{}]interface{}:
		out := make(map[string]interface{}, len(m))
		for k, val := range m {
			out[mpStr(k)] = val
		}
		return out
	}
	return map[string]interface{}{}
}
