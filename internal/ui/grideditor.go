package ui

import (
	_ "embed"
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
	"golang.org/x/image/font/sfnt"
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

// nerdSymbolsTTF is the Nerd Fonts "Symbols Only" mono face (see fonts/README.md),
// the atlas's fallback for code points the UI font lacks: the private-use-area
// icons nvim-web-devicons and neo-tree print in the editor, and starship/eza
// style prompts print in the terminal. Without it those cells render as tofu.
//
//go:embed fonts/SymbolsNerdFontMono-Regular.ttf
var nerdSymbolsTTF []byte

// glyphAtlas rasterizes each glyph once into a cached coverage mask sized to the
// fixed monospace cell.
// Both the cache map and the font face are mutable state: xfont.Face keeps
// internal rasterizer buffers, so concurrent DrawString calls corrupt each
// other. mu makes the atlas safe to share across render goroutines.
type glyphAtlas struct {
	face         xfont.Face
	font         *sfnt.Font
	cellW, cellH int
	ascent       int

	// Fallback faces for glyphs the primary font lacks (nil if the bundled
	// symbols font failed to parse): symFace fits one cell, wideFace fits
	// two (see atlasGlyph.wide).
	symFace  xfont.Face
	wideFace xfont.Face
	symFont  *sfnt.Font

	mu    sync.Mutex
	buf   sfnt.Buffer
	cache map[rune]*atlasGlyph
}

// atlasGlyph is one rasterized code point. narrow is the one-cell mask every
// glyph has. wide (two cells) exists only for symbols-font icons: a Nerd Font
// icon is meant to be about a line tall — the "non-Mono" fonts give it a
// double-width advance for that — and the programs that print icons follow
// them with a space, so blitRow draws the wide mask over that blank neighbour
// when it can and the cramped narrow one only when it can't.
type atlasGlyph struct {
	narrow *image.Alpha
	wide   *image.Alpha
}

// atlasCache holds one atlas per rasterization scale. Atlases are immutable
// once built and internally locked, so views on the same scale share one —
// which also means a monitor switch builds a second atlas rather than
// re-rasterizing the first.
var (
	atlasMu    sync.Mutex
	atlasCache = map[int]*glyphAtlas{}
)

// atlasForScale returns the atlas rasterized for a device-pixel ratio, building
// it on first use. Scale is quantized to 1/100 so it can key the cache.
func atlasForScale(scale float32) (*glyphAtlas, error) {
	if scale < 0.1 {
		scale = 1
	}
	key := int(scale*100 + 0.5)
	atlasMu.Lock()
	defer atlasMu.Unlock()
	if a, ok := atlasCache[key]; ok {
		return a, nil
	}
	a, err := newGlyphAtlas(float64(key) / 100)
	if err != nil {
		return nil, err
	}
	atlasCache[key] = a
	return a, nil
}

// canvasScaleOf reports the device pixels per logical unit for the canvas an
// object is on — 1 before it is attached to one. Glyphs are rasterized at this
// scale so the blitted image maps 1:1 onto physical pixels; rasterizing at 1x
// and letting the toolkit upscale is what makes text look soft.
func canvasScaleOf(obj fyne.CanvasObject) float32 {
	a := fyne.CurrentApp()
	if a == nil {
		return 1
	}
	d := a.Driver()
	if d == nil {
		return 1
	}
	c := d.CanvasForObject(obj)
	if c == nil {
		return 1
	}
	if s := c.Scale(); s > 0.1 {
		return s
	}
	return 1
}

// newGlyphAtlas rasterizes the monospace face at scale device pixels per
// logical pixel. cellW/cellH are therefore in device pixels, and every geometry
// calculation downstream is too.
func newGlyphAtlas(scale float64) (*glyphAtlas, error) {
	res := theme.DefaultTheme().Font(fyne.TextStyle{Monospace: true})
	ft, err := opentype.Parse(res.Content())
	if err != nil {
		return nil, err
	}
	size := float64(theme.TextSize())
	if size < 8 {
		size = 14
	}
	if scale < 0.1 {
		scale = 1
	}
	size *= scale
	face, err := opentype.NewFace(ft, &opentype.FaceOptions{Size: size, DPI: 72, Hinting: xfont.HintingFull})
	if err != nil {
		return nil, err
	}
	m := face.Metrics()
	adv, _ := face.GlyphAdvance('M')
	a := &glyphAtlas{
		face:   face,
		font:   ft,
		cellW:  adv.Ceil(),
		cellH:  m.Height.Ceil(),
		ascent: m.Ascent.Ceil(),
		cache:  map[rune]*atlasGlyph{},
	}
	if a.cellW < 1 {
		a.cellW = 8
	}
	if a.cellH < 1 {
		a.cellH = 16
	}
	// The symbols fallback is best-effort: a parse failure just leaves icons
	// as tofu, as before. Its glyphs advance exactly 1 em and are drawn to
	// fill it (the font is meant to be scaled to the host cell), so the faces
	// are sized by the box they must fit — at DPI 72 the em is the point size
	// — not by the text size: narrow fits the cell width; wide fits 1.5
	// cells, so even a full-em icon leaves a gap before the text after it,
	// and stays within the line height.
	if sym, err := opentype.Parse(nerdSymbolsTTF); err == nil {
		narrow := float64(a.cellW)
		wide := float64(minInt(2*a.cellW-a.cellW/2, a.cellH-3))
		if wide < narrow {
			wide = narrow
		}
		nf, err1 := opentype.NewFace(sym, &opentype.FaceOptions{Size: narrow, DPI: 72, Hinting: xfont.HintingNone})
		wf, err2 := opentype.NewFace(sym, &opentype.FaceOptions{Size: wide, DPI: 72, Hinting: xfont.HintingNone})
		if err1 == nil && err2 == nil {
			a.symFace, a.wideFace, a.symFont = nf, wf, sym
		}
	}
	return a, nil
}

func minInt(a, b int) int {
	if a < b {
		return a
	}
	return b
}

// hasGlyph reports whether f maps r to a real glyph (index 0 is .notdef).
// Caller holds a.mu (the sfnt buffer is shared).
func (a *glyphAtlas) hasGlyph(f *sfnt.Font, r rune) bool {
	if f == nil {
		return false
	}
	idx, err := f.GlyphIndex(&a.buf, r)
	return err == nil && idx != 0
}

// fillRect paints the half-open device-pixel rect [x0,x1) x [y0,y1) in an RGBA
// buffer. Used for the strip left over when the widget isn't an exact multiple
// of the cell size — the image must cover the whole widget so the toolkit never
// has to stretch it.
func fillRect(pix []uint8, stride, x0, y0, x1, y1 int, c color.NRGBA) {
	if x1 <= x0 || y1 <= y0 {
		return
	}
	for y := y0; y < y1; y++ {
		o := y*stride + x0*4
		for x := x0; x < x1; x++ {
			pix[o], pix[o+1], pix[o+2], pix[o+3] = c.R, c.G, c.B, 255
			o += 4
		}
	}
}

// mask returns the one-cell coverage mask for r.
func (a *glyphAtlas) mask(r rune) *image.Alpha { return a.glyph(r).narrow }

// glyph rasterizes r on first use and returns its cached masks.
func (a *glyphAtlas) glyph(r rune) *atlasGlyph {
	a.mu.Lock()
	defer a.mu.Unlock()
	if g, ok := a.cache[r]; ok {
		return g
	}
	g := &atlasGlyph{narrow: image.NewAlpha(image.Rect(0, 0, a.cellW, a.cellH))}
	if r != ' ' && r != 0 {
		if a.symFace != nil && !a.hasGlyph(a.font, r) && a.hasGlyph(a.symFont, r) {
			a.drawSymbol(g.narrow, a.symFace, r, true)
			g.wide = image.NewAlpha(image.Rect(0, 0, 2*a.cellW, a.cellH))
			a.drawSymbol(g.wide, a.wideFace, r, false)
		} else {
			d := &xfont.Drawer{Dst: g.narrow, Src: image.Opaque, Face: a.face, Dot: fixed.P(0, a.ascent)}
			d.DrawString(string(r))
		}
	}
	a.cache[r] = g
	return g
}

// drawSymbol draws a symbols-font glyph with its ink box centred vertically —
// icons use varying parts of the em and sit at various heights, so the text
// baseline is the wrong anchor — and either centred horizontally (a one-cell
// mask) or set a hair in from the left (a two-cell mask, so the slack lands
// between the icon and the text after it).
func (a *glyphAtlas) drawSymbol(dst *image.Alpha, face xfont.Face, r rune, centre bool) {
	dot := fixed.P(0, a.ascent)
	if b, _, ok := face.GlyphBounds(r); ok {
		bw, bh := b.Max.X-b.Min.X, b.Max.Y-b.Min.Y
		if centre {
			dot.X = (fixed.I(dst.Rect.Dx())-bw)/2 - b.Min.X
		} else {
			dot.X = fixed.I(a.cellW/8) - b.Min.X
		}
		dot.Y = (fixed.I(dst.Rect.Dy())-bh)/2 - b.Min.Y
	}
	d := &xfont.Drawer{Dst: dst, Src: image.Opaque, Face: face, Dot: dot}
	d.DrawString(string(r))
}

// blitCell is one cell's input to blitRow.
type blitCell struct {
	r      rune
	fg, bg color.NRGBA
}

func blankRune(r rune) bool { return r == 0 || r == ' ' }

// blitRow paints one grid row into pix at device-pixel row oy: every cell's
// background first, then the glyphs — so a symbols-font icon can take its
// wide mask over a blank right neighbour without that neighbour's background
// painting over the spill.
func blitRow(pix []uint8, stride int, at *glyphAtlas, oy int, cells []blitCell) {
	cw, ch := at.cellW, at.cellH
	for x, c := range cells {
		ox := x * cw
		for py := 0; py < ch; py++ {
			o := (oy+py)*stride + ox*4
			for px := 0; px < cw; px++ {
				pix[o], pix[o+1], pix[o+2], pix[o+3] = c.bg.R, c.bg.G, c.bg.B, 255
				o += 4
			}
		}
	}
	for x, c := range cells {
		if blankRune(c.r) {
			continue
		}
		g := at.glyph(c.r)
		m := g.narrow
		if g.wide != nil && x+1 < len(cells) && blankRune(cells[x+1].r) {
			m = g.wide
		}
		mw, fg, ox := m.Rect.Dx(), c.fg, x*cw
		for py := 0; py < ch; py++ {
			mo := py * m.Stride
			o := (oy+py)*stride + ox*4
			for px := 0; px < mw; px++ {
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

	// Device-pixel surface: the image is built at exactly this size so it maps
	// 1:1 onto physical pixels (see canvasScaleOf).
	scale      float32
	devW, devH int

	// Mouse events go to nvim through one worker (mouseLoop) so press/drag/
	// release arrive in the order they happened — a goroutine per event could
	// deliver the release before the last drag, which breaks separator drags
	// (nvim needs the press exactly on the separator, then drags) and leaves
	// selections a cell short. The RPC round-trip stays off the UI goroutine.
	mouseQ    chan mouseEvent
	closeOnce sync.Once
	deliver   func(mouseEvent) // mouseLoop's sink; the nvim call, or a test hook

	typed  []gridKeys // see queueKeys
	typing bool       // typeLoop is running

	// The nvim may have another screen, on another computer; see
	// app.NvimShare. notMine: that one is in use and decides on the size.
	notMine      bool
	gridW, gridH int  // the model's size, for the UI goroutine
	far          bool // nvim is on another computer, and so is its clipboard
}

// mouseEvent is one queued nvim_input_mouse call.
type mouseEvent struct {
	button, action string
	row, col       int
}

func newGridEditor() (*grideditor, error) {
	at, err := atlasForScale(1)
	if err != nil {
		return nil, err
	}
	g := &grideditor{
		at:       at,
		img:      canvas.NewImageFromImage(image.NewRGBA(image.Rect(0, 0, 1, 1))),
		hl:       map[int]gridAttr{},
		defFg:    color.NRGBA{200, 200, 200, 255},
		defBg:    color.NRGBA{30, 30, 30, 255},
		mouseQ:   make(chan mouseEvent, 256),
		lastCols: 80,
		lastRows: 24,
	}
	g.deliver = g.sendMouse
	go g.mouseLoop()
	g.img.ScaleMode = canvas.ImageScalePixels
	g.img.FillMode = canvas.ImageFillStretch
	g.ExtendBaseWidget(g)
	return g, nil
}

func (g *grideditor) CreateRenderer() fyne.WidgetRenderer { return widget.NewSimpleRenderer(g.img) }

// attach wires the nvim connection and starts the UI stream at the current size.
func (g *grideditor) attach(client *app.NvimClient) {
	g.mu.Lock()
	g.client, g.notMine = client, false
	cols, rows := g.lastCols, g.lastRows
	g.attached = true
	g.mu.Unlock()
	_ = client.AttachUI(cols, rows)
}

// onTurn hears whether this screen or another one is in use from now on.
func (g *grideditor) onTurn(mine bool) {
	g.mu.Lock()
	g.notMine = !mine
	client, cols, rows := g.client, g.lastCols, g.lastRows
	g.mu.Unlock()
	if client == nil {
		return
	}
	if mine {
		_ = client.ResizeUI(cols, rows)
	} else {
		client.YieldSize()
	}
}

// use takes the turn when the user does something here.
func (g *grideditor) use() {
	g.mu.Lock()
	client, take := g.client, g.notMine
	g.notMine = false
	g.mu.Unlock()
	if take && client != nil {
		go client.TakeTurn()
	}
}

// onYank puts what was copied in an nvim elsewhere on this clipboard.
func (g *grideditor) onYank(text string) {
	g.mu.Lock()
	mine := !g.notMine
	g.mu.Unlock()
	if mine {
		fyne.Do(func() { fyne.CurrentApp().Clipboard().SetContent(text) })
	}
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
	g.mu.Lock()
	g.gridW, g.gridH = w, h
	g.mu.Unlock()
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
	// at/devW/devH are set from the UI goroutine in Resize.
	g.mu.Lock()
	at := g.at
	devW, devH := g.devW, g.devH
	g.mu.Unlock()

	cw, ch := at.cellW, at.cellH
	// The surface spans the whole widget in device pixels so it maps 1:1; fall
	// back to the exact grid extent before the first Resize.
	scaleMode := canvas.ImageScalePixels
	if devW <= 0 || devH <= 0 {
		devW, devH = g.w*cw, g.h*ch
	} else if over := max(float64(g.w*cw)/float64(devW), float64(g.h*ch)/float64(devH)); over > 1 {
		// Another screen's size, which is larger: shrink it to fit.
		devW, devH = max(int(float64(devW)*over), g.w*cw), max(int(float64(devH)*over), g.h*ch)
		scaleMode = canvas.ImageScaleSmooth
	}
	buf := image.NewRGBA(image.Rect(0, 0, devW, devH))
	pix, stride := buf.Pix, buf.Stride

	row := make([]blitCell, g.w)
	for y := 0; y < g.h; y++ {
		for x := 0; x < g.w; x++ {
			c := g.cells[y][x]
			fg, bg := g.colorsFor(c.hl)
			if y == g.curRow && x == g.curCol {
				fg, bg = bg, fg
			}
			row[x] = blitCell{c.r, fg, bg}
		}
		blitRow(pix, stride, at, y*ch, row)
	}
	// Sub-cell remainder on the right/bottom edges.
	fillRect(pix, stride, g.w*cw, 0, devW, devH, g.defBg)
	fillRect(pix, stride, 0, g.h*ch, g.w*cw, devH, g.defBg)

	fyne.Do(func() {
		g.img.Image, g.img.ScaleMode = buf, scaleMode
		g.img.Refresh()
		g.syncScale()
	})
}

// syncScale re-runs the size math when the canvas scale changed under us.
// Dragging a window to a monitor with a different DPI keeps the widget's
// logical size, so Resize may never fire — but the image would then be built
// for the old scale and get stretched. Called on every frame swap, so the
// surface always matches the scale it is about to be drawn at.
// UI goroutine only (it queries the canvas).
func (g *grideditor) syncScale() {
	cur := canvasScaleOf(g)
	g.mu.Lock()
	stale := cur != g.scale
	g.mu.Unlock()
	if stale {
		g.Resize(g.Size()) // sets scale/atlas/devW/devH and re-attaches nvim's grid
	}
}

// ---- widget: focus, keyboard, shortcuts, mouse ----

func (g *grideditor) send(keys string) {
	g.use()
	g.queueKeys(gridKeys{keys: keys})
}

// gridKeys is something typed or pasted that nvim hasn't got yet.
type gridKeys struct{ keys, paste string }

// queueKeys passes keys on in the order they were typed, off the UI goroutine.
func (g *grideditor) queueKeys(k gridKeys) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.client == nil {
		return
	}
	g.typed = append(g.typed, k)
	if !g.typing {
		g.typing = true
		go g.typeLoop()
	}
}

func (g *grideditor) typeLoop() {
	for {
		g.mu.Lock()
		k, n, ok := nextKeys(g.typed)
		g.typed = g.typed[n:]
		client := g.client
		if !ok || client == nil {
			g.typed, g.typing = nil, false
			g.mu.Unlock()
			return
		}
		g.mu.Unlock()
		if k.paste != "" {
			client.Paste(k.paste)
		} else {
			client.Input(k.keys)
		}
	}
}

// nextKeys joins the keys that can be sent at once: each call takes a round
// trip, which is long to another computer. Ctrl+C goes alone, as nvim drops what
// came along with an interrupt.
func nextKeys(typed []gridKeys) (k gridKeys, n int, ok bool) {
	for _, t := range typed {
		alone := t.paste != "" || t.keys == "<C-c>"
		if n > 0 && alone {
			break
		}
		k.keys, k.paste = k.keys+t.keys, t.paste
		n++
		if alone {
			break
		}
	}
	return k, n, n > 0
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
		if g.far {
			g.use()
			if text := fyne.CurrentApp().Clipboard().Content(); text != "" {
				g.queueKeys(gridKeys{paste: text})
			}
			return
		}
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

// mouse queues an event for nvim; a full queue drops it rather than stalling
// the UI goroutine (the worker is only ever behind if nvim is wedged).
func (g *grideditor) mouse(button, action string, col, row int) {
	g.use()
	select {
	case g.mouseQ <- mouseEvent{button, action, row, col}:
	default:
	}
}

// mouseLoop delivers queued mouse events to nvim in order. A run of queued
// drags collapses to the newest one: nvim only needs the current pointer
// cell, and replaying a backlog would lag the selection or resize behind the
// pointer. Presses and releases are never skipped.
func (g *grideditor) mouseLoop() {
	for ev := range g.mouseQ {
		for ev.action == "drag" {
			var next mouseEvent
			select {
			case next = <-g.mouseQ:
			default:
			}
			if next.action == "" {
				break // nothing else queued (or the queue closed)
			}
			if next.action == "drag" {
				ev = next
				continue
			}
			g.deliver(ev) // the last drag before a press/release
			ev = next
		}
		g.deliver(ev)
	}
}

func (g *grideditor) sendMouse(ev mouseEvent) {
	if c := g.currentClient(); c != nil {
		c.InputMouse(ev.button, ev.action, "", ev.row, ev.col)
	}
}

// close stops the mouse worker. Safe to call more than once; the widget is
// unusable for input afterwards (events are dropped).
func (g *grideditor) close() {
	g.closeOnce.Do(func() { close(g.mouseQ) })
}

// cellAt maps a widget position to a grid cell using the real cell size, so a
// pointer lands on the column nvim drew there — a proportional mapping over
// the widget width drifted up to a cell to the right, enough to miss the
// one-column window separator nvim needs a press on to start a resize.
func (g *grideditor) cellAt(pos fyne.Position) (col, row int) {
	// Use the dimensions we asked nvim for (UI-thread owned) rather than the
	// model's w/h, which the redraw goroutine mutates — avoids a data race and
	// tracks the requested size even before nvim's grid_resize lands.
	g.mu.Lock()
	cols, rows, scale, at := g.lastCols, g.lastRows, g.scale, g.at
	if g.notMine && g.gridW > 0 {
		cols, rows = g.gridW, g.gridH
	}
	g.mu.Unlock()
	if at == nil || cols == 0 || rows == 0 || at.cellW == 0 || at.cellH == 0 {
		return 0, 0
	}
	cw, ch := at.cellW, at.cellH
	if scale <= 0 {
		scale = 1
	}
	col = int(pos.X * scale / float32(cw))
	row = int(pos.Y * scale / float32(ch))
	col = clampInt(col, 0, cols-1)
	row = clampInt(row, 0, rows-1)
	return col, row
}

func clampInt(v, lo, hi int) int {
	if v < lo {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}

// Resize recomputes the grid size from the pixel size and tells nvim (debounced,
// so dragging the window doesn't spam try_resize).
func (g *grideditor) Resize(size fyne.Size) {
	g.BaseWidget.Resize(size)

	// Work in device pixels: the atlas is rasterized for this scale, so cell
	// metrics and the surface are physical, not logical.
	scale := canvasScaleOf(g)
	at, err := atlasForScale(scale)
	if err != nil {
		at = g.at // keep the current atlas rather than losing the grid
	}
	devW := int(float64(size.Width)*float64(scale) + 0.5)
	devH := int(float64(size.Height)*float64(scale) + 0.5)
	cols := devW / at.cellW
	rows := devH / at.cellH
	if cols < 1 || rows < 1 {
		return
	}
	g.mu.Lock()
	g.at, g.scale = at, scale
	g.devW, g.devH = devW, devH
	g.lastCols, g.lastRows = cols, rows
	attached := g.attached && !g.notMine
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
