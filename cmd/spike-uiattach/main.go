// Command spike-uiattach is a throwaway measurement spike for the editor
// rendering rewrite: instead of running nvim in a PTY and screen-scraping its
// ANSI output through the fyne-io/terminal emulator, it runs `nvim --embed` and
// attaches as a UI via nvim_ui_attach (ext_linegrid). nvim then streams
// structured redraw events (grid_line/grid_scroll/hl_attr_define/flush) which we
// apply to a grid model and render.
//
// Renderer: a glyph-atlas rasterizer. Each glyph is rasterized once into a
// cached coverage mask; every flush blits all cells into a single *image.RGBA
// and hands Fyne ONE canvas.Image — not ~4,400 per-cell objects like the
// TextGrid path (which capped at ~28fps). It prints per-flush render time so we
// can see whether this clears 60fps (SPIKE_BENCH=1 auto-scrolls to measure).
//
// Run from a real terminal (opens a window):
//
//	go run ./cmd/spike-uiattach
//
// Keys: i to insert, Esc, Ctrl+B file tree, Ctrl+P find files, :q to quit nvim.
package main

import (
	"fmt"
	"image"
	"image/color"
	"log"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"fyne.io/fyne/v2"
	fyneapp "fyne.io/fyne/v2/app"
	"fyne.io/fyne/v2/canvas"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/driver/desktop"
	"fyne.io/fyne/v2/theme"
	"fyne.io/fyne/v2/widget"

	xfont "golang.org/x/image/font"
	"golang.org/x/image/font/opentype"
	"golang.org/x/image/math/fixed"

	"github.com/neovim/go-client/nvim"
)

// attr is a resolved highlight definition (colors are 0xRRGGBB, or -1 = default).
type attr struct {
	fg, bg        int
	reverse, bold bool
	italic        bool
}

type cell struct {
	r  rune
	hl int
}

// atlas rasterizes glyphs once into cached coverage masks (one byte of alpha per
// pixel), sized to the fixed monospace cell.
type atlas struct {
	face         xfont.Face
	cellW, cellH int
	ascent       int
	cache        map[rune]*image.Alpha
}

func newAtlas() (*atlas, error) {
	res := theme.DefaultTheme().Font(fyne.TextStyle{Monospace: true})
	ft, err := opentype.Parse(res.Content())
	if err != nil {
		return nil, err
	}
	face, err := opentype.NewFace(ft, &opentype.FaceOptions{Size: 15, DPI: 72, Hinting: xfont.HintingFull})
	if err != nil {
		return nil, err
	}
	m := face.Metrics()
	adv, _ := face.GlyphAdvance('M')
	a := &atlas{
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

func (a *atlas) mask(r rune) *image.Alpha {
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

type editor struct {
	v   *nvim.Nvim
	at  *atlas
	img *canvas.Image
	win fyne.Window

	// grid model, all mutated on the single redraw goroutine.
	w, h           int
	cells          [][]cell
	curRow, curCol int
	hl             map[int]attr
	defFg, defBg   color.NRGBA

	resizeMu    sync.Mutex
	resizeTimer *time.Timer

	// render timing
	statMu           sync.Mutex
	nFlush           int
	totalRender, max time.Duration
}

func main() {
	log.SetPrefix("spike-uiattach: ")

	home, _ := os.UserHomeDir()
	rtp := filepath.Join(home, ".tiramisu", "nvim") // where the app extracts plugins + theme

	v, err := nvim.NewChildProcess(
		nvim.ChildProcessArgs(
			"--embed",
			"--cmd", "set packpath^="+rtp,
			"--cmd", "set runtimepath^="+rtp,
		),
		nvim.ChildProcessCommand("nvim"),
	)
	if err != nil {
		log.Fatalf("start nvim --embed: %v", err)
	}

	a := fyneapp.New()
	at, err := newAtlas()
	if err != nil {
		log.Fatalf("build glyph atlas: %v", err)
	}
	e := &editor{
		v:     v,
		at:    at,
		img:   canvas.NewImageFromImage(image.NewRGBA(image.Rect(0, 0, 1, 1))),
		hl:    map[int]attr{},
		defFg: color.NRGBA{200, 200, 200, 255},
		defBg: color.NRGBA{30, 30, 30, 255},
	}
	e.img.ScaleMode = canvas.ImageScalePixels
	e.img.FillMode = canvas.ImageFillStretch

	if err := v.RegisterHandler("redraw", func(updates ...[]interface{}) {
		e.onRedraw(updates)
	}); err != nil {
		log.Fatalf("register redraw handler: %v", err)
	}

	win := a.NewWindow("spike: nvim --embed (ui_attach, atlas renderer)")
	e.win = win
	// gridView shows the rendered image and forwards mouse (click/drag/wheel) to
	// nvim, so selection/copy/paste work exactly as in the current editor —
	// through nvim's Visual mode + the "+" register, not a terminal emulator.
	win.SetContent(container.New(&fitLayout{onResize: e.onResize}, newGridView(e)))
	win.Resize(fyne.NewSize(1000, 640))

	cols := 1000 / e.at.cellW
	rows := 640 / e.at.cellH
	e.resizeModel(cols, rows)
	if err := v.AttachUI(cols, rows, map[string]interface{}{"ext_linegrid": true}); err != nil {
		log.Fatalf("ui_attach: %v", err)
	}

	go func() {
		var ok bool
		_ = v.ExecLua(setupLua, &ok)
	}()

	if os.Getenv("SPIKE_BENCH") != "" {
		go e.bench()
	}

	e.wireInput(win)
	win.ShowAndRun()
}

// ---- redraw protocol ----

func (e *editor) onRedraw(updates [][]interface{}) {
	for _, ev := range updates {
		if len(ev) == 0 {
			continue
		}
		name := asStr(ev[0])
		tuples := ev[1:]
		switch name {
		case "grid_resize":
			for _, t := range tuples {
				a := t.([]interface{})
				e.resizeModel(asInt(a[1]), asInt(a[2]))
			}
		case "grid_clear":
			e.clear()
		case "default_colors_set":
			for _, t := range tuples {
				a := t.([]interface{})
				if fg := asInt(a[0]); fg >= 0 {
					e.defFg = nrgb(fg)
				}
				if bg := asInt(a[1]); bg >= 0 {
					e.defBg = nrgb(bg)
				}
			}
		case "hl_attr_define":
			for _, t := range tuples {
				e.defineHL(t.([]interface{}))
			}
		case "grid_line":
			for _, t := range tuples {
				e.gridLine(t.([]interface{}))
			}
		case "grid_scroll":
			for _, t := range tuples {
				e.gridScroll(t.([]interface{}))
			}
		case "grid_cursor_goto":
			for _, t := range tuples {
				a := t.([]interface{})
				e.curRow, e.curCol = asInt(a[1]), asInt(a[2])
			}
		case "flush":
			e.render()
		}
	}
}

func (e *editor) resizeModel(w, h int) {
	if w < 1 || h < 1 {
		return
	}
	cells := make([][]cell, h)
	for y := range cells {
		row := make([]cell, w)
		for x := range row {
			row[x] = cell{r: ' '}
		}
		cells[y] = row
	}
	for y := 0; y < h && y < e.h; y++ {
		for x := 0; x < w && x < e.w; x++ {
			cells[y][x] = e.cells[y][x]
		}
	}
	e.cells, e.w, e.h = cells, w, h
}

func (e *editor) clear() {
	for y := range e.cells {
		for x := range e.cells[y] {
			e.cells[y][x] = cell{r: ' '}
		}
	}
}

func (e *editor) defineHL(a []interface{}) {
	id := asInt(a[0])
	m := asStrMap(a[1])
	at := attr{fg: -1, bg: -1}
	if v, ok := m["foreground"]; ok {
		at.fg = asInt(v)
	}
	if v, ok := m["background"]; ok {
		at.bg = asInt(v)
	}
	if v, ok := m["reverse"]; ok {
		at.reverse = asBool(v)
	}
	if v, ok := m["bold"]; ok {
		at.bold = asBool(v)
	}
	if v, ok := m["italic"]; ok {
		at.italic = asBool(v)
	}
	e.hl[id] = at
}

func (e *editor) gridLine(a []interface{}) {
	row, col := asInt(a[1]), asInt(a[2])
	cells, _ := a[3].([]interface{})
	hl := 0
	for _, c := range cells {
		cs, _ := c.([]interface{})
		if len(cs) == 0 {
			continue
		}
		text := asStr(cs[0])
		if len(cs) >= 2 && cs[1] != nil {
			hl = asInt(cs[1])
		}
		repeat := 1
		if len(cs) >= 3 {
			repeat = asInt(cs[2])
		}
		r := ' '
		if rs := []rune(text); len(rs) > 0 {
			r = rs[0]
		}
		for i := 0; i < repeat; i++ {
			if row >= 0 && row < e.h && col >= 0 && col < e.w {
				e.cells[row][col] = cell{r: r, hl: hl}
			}
			col++
		}
	}
}

func (e *editor) gridScroll(a []interface{}) {
	top, bot := asInt(a[1]), asInt(a[2])
	left, right := asInt(a[3]), asInt(a[4])
	rows := asInt(a[5])
	if right > e.w {
		right = e.w
	}
	if bot > e.h {
		bot = e.h
	}
	if rows > 0 { // content moves up
		for y := top; y < bot-rows; y++ {
			copy(e.cells[y][left:right], e.cells[y+rows][left:right])
		}
	} else if rows < 0 { // content moves down
		for y := bot - 1; y >= top-rows; y-- {
			copy(e.cells[y][left:right], e.cells[y+rows][left:right])
		}
	}
}

func (e *editor) rgba(hl int) (fg, bg color.NRGBA) {
	fg, bg = e.defFg, e.defBg
	if a, ok := e.hl[hl]; ok {
		if a.fg >= 0 {
			fg = nrgb(a.fg)
		}
		if a.bg >= 0 {
			bg = nrgb(a.bg)
		}
		if a.reverse {
			fg, bg = bg, fg
		}
	}
	return
}

// render draws the whole grid into a fresh RGBA (bg fill + alpha-blended glyph
// per cell) and hands Fyne one image, timing the blocking refresh.
func (e *editor) render() {
	start := time.Now() // time the full frame: CPU rasterization + refresh dispatch
	cw, ch := e.at.cellW, e.at.cellH
	buf := image.NewRGBA(image.Rect(0, 0, e.w*cw, e.h*ch))
	pix, stride := buf.Pix, buf.Stride

	for y := 0; y < e.h; y++ {
		for x := 0; x < e.w; x++ {
			c := e.cells[y][x]
			fg, bg := e.rgba(c.hl)
			if y == e.curRow && x == e.curCol { // block cursor: invert
				fg, bg = bg, fg
			}
			ox, oy := x*cw, y*ch
			// background fill
			for py := 0; py < ch; py++ {
				o := (oy+py)*stride + ox*4
				for px := 0; px < cw; px++ {
					pix[o], pix[o+1], pix[o+2], pix[o+3] = bg.R, bg.G, bg.B, 255
					o += 4
				}
			}
			// glyph, alpha-blended over the background
			m := e.at.mask(c.r)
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

	fyne.DoAndWait(func() {
		e.img.Image = buf
		e.img.Refresh()
	})
	e.recordRender(time.Since(start))
}

func (e *editor) recordRender(d time.Duration) {
	e.statMu.Lock()
	e.nFlush++
	e.totalRender += d
	if d > e.max {
		e.max = d
	}
	if e.nFlush%30 == 0 {
		avg := e.totalRender / time.Duration(e.nFlush)
		log.Printf("render: %d flushes, avg %.1fms, max %.1fms (grid %dx%d = %d cells)",
			e.nFlush, float64(avg.Microseconds())/1000, float64(e.max.Microseconds())/1000, e.w, e.h, e.w*e.h)
		e.totalRender, e.max = 0, 0
		e.nFlush = 0
	}
	e.statMu.Unlock()
}

// ---- input & resize ----

func (e *editor) wireInput(win fyne.Window) {
	c := win.Canvas()
	c.SetOnTypedRune(func(r rune) {
		e.input(escapeRune(r))
	})
	special := map[fyne.KeyName]string{
		fyne.KeyEscape: "<Esc>", fyne.KeyReturn: "<CR>", fyne.KeyEnter: "<CR>",
		fyne.KeyBackspace: "<BS>", fyne.KeyTab: "<Tab>", fyne.KeyDelete: "<Del>",
		fyne.KeyUp: "<Up>", fyne.KeyDown: "<Down>", fyne.KeyLeft: "<Left>", fyne.KeyRight: "<Right>",
		fyne.KeyHome: "<Home>", fyne.KeyEnd: "<End>", fyne.KeyPageUp: "<PageUp>", fyne.KeyPageDown: "<PageDown>",
	}
	c.SetOnTypedKey(func(k *fyne.KeyEvent) {
		if s, ok := special[k.Name]; ok {
			e.input(s)
		}
	})
	// Fyne's glfw driver turns Ctrl+C/V/X/A/Z/Y into standard shortcut types,
	// so they never arrive as CustomShortcut — skip them here.
	std := map[rune]bool{'a': true, 'c': true, 'v': true, 'x': true, 'z': true, 'y': true}
	for r := 'a'; r <= 'z'; r++ {
		if std[r] {
			continue
		}
		key := fyne.KeyName(strings.ToUpper(string(r)))
		ch := r
		c.AddShortcut(&desktop.CustomShortcut{KeyName: key, Modifier: fyne.KeyModifierControl},
			func(fyne.Shortcut) { e.input(fmt.Sprintf("<C-%c>", ch)) })
	}
	// Register the standard shortcuts and forward the matching Ctrl-key to nvim,
	// where <C-c>/<C-x> yank/delete to "+ and <C-v>/<C-a> paste/select-all.
	c.AddShortcut(&fyne.ShortcutCopy{}, func(fyne.Shortcut) { e.input("<C-c>") })
	c.AddShortcut(&fyne.ShortcutCut{}, func(fyne.Shortcut) { e.input("<C-x>") })
	c.AddShortcut(&fyne.ShortcutPaste{}, func(fyne.Shortcut) { e.input("<C-v>") })
	c.AddShortcut(&fyne.ShortcutSelectAll{}, func(fyne.Shortcut) { e.input("<C-a>") })
}

func (e *editor) input(keys string) {
	go func() { _, _ = e.v.Input(keys) }()
}

// mouse forwards a mouse action to nvim at grid cell (col,row), so drag-select,
// click-to-position, and wheel-scroll behave like the real editor.
func (e *editor) mouse(button, action string, col, row int) {
	go func() { _ = e.v.InputMouse(button, action, "", 0, row, col) }()
}

// gridView renders the atlas image and routes mouse events to nvim.
type gridView struct {
	widget.BaseWidget
	e *editor
}

func newGridView(e *editor) *gridView {
	g := &gridView{e: e}
	g.ExtendBaseWidget(g)
	return g
}

func (g *gridView) CreateRenderer() fyne.WidgetRenderer { return widget.NewSimpleRenderer(g.e.img) }

// cellAt maps a pointer position to a grid cell using the widget's actual size,
// so it stays correct when the image is stretched or on a HiDPI display.
func (g *gridView) cellAt(pos fyne.Position) (col, row int) {
	sz := g.Size()
	if sz.Width <= 0 || sz.Height <= 0 || g.e.w == 0 || g.e.h == 0 {
		return 0, 0
	}
	col = int(pos.X / sz.Width * float32(g.e.w))
	row = int(pos.Y / sz.Height * float32(g.e.h))
	if col < 0 {
		col = 0
	}
	if row < 0 {
		row = 0
	}
	return col, row
}

func (g *gridView) MouseDown(ev *desktop.MouseEvent) {
	col, row := g.cellAt(ev.Position)
	g.e.mouse("left", "press", col, row)
}

func (g *gridView) MouseUp(ev *desktop.MouseEvent) {
	col, row := g.cellAt(ev.Position)
	g.e.mouse("left", "release", col, row)
}

func (g *gridView) Dragged(ev *fyne.DragEvent) {
	col, row := g.cellAt(ev.Position)
	g.e.mouse("left", "drag", col, row)
}

func (g *gridView) DragEnd() {}

func (g *gridView) Scrolled(ev *fyne.ScrollEvent) {
	action := "up"
	if ev.Scrolled.DY < 0 {
		action = "down"
	}
	col, row := g.cellAt(ev.Position)
	g.e.mouse("wheel", action, col, row)
}

// bench auto-drives a scroll storm so per-flush render time can be measured
// headlessly (SPIKE_BENCH=1).
func (e *editor) bench() {
	time.Sleep(1500 * time.Millisecond)
	_, _ = e.v.Input("<Esc>:edit internal/app/agent.go<CR>")
	time.Sleep(800 * time.Millisecond)
	log.Printf("bench: scroll storm start")
	for i := 0; i < 60; i++ {
		_, _ = e.v.Input("<C-d>")
		time.Sleep(30 * time.Millisecond)
		_, _ = e.v.Input("<C-u>")
		time.Sleep(30 * time.Millisecond)
	}
	log.Printf("bench: scroll storm done")
}

func (e *editor) onResize(size fyne.Size) {
	cols := int(size.Width) / e.at.cellW
	rows := int(size.Height) / e.at.cellH
	if cols < 1 || rows < 1 {
		return
	}
	e.resizeMu.Lock()
	if e.resizeTimer != nil {
		e.resizeTimer.Stop()
	}
	e.resizeTimer = time.AfterFunc(50*time.Millisecond, func() {
		_ = e.v.TryResizeUI(cols, rows)
	})
	e.resizeMu.Unlock()
}

// ---- helpers ----

func nrgb(n int) color.NRGBA {
	return color.NRGBA{R: uint8(n >> 16), G: uint8(n >> 8), B: uint8(n), A: 255}
}

func escapeRune(r rune) string {
	if r == '<' {
		return "<lt>"
	}
	return string(r)
}

func asInt(v interface{}) int {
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

func asStr(v interface{}) string {
	switch s := v.(type) {
	case string:
		return s
	case []byte:
		return string(s)
	}
	return ""
}

func asBool(v interface{}) bool {
	b, _ := v.(bool)
	return b
}

func asStrMap(v interface{}) map[string]interface{} {
	switch m := v.(type) {
	case map[string]interface{}:
		return m
	case map[interface{}]interface{}:
		out := make(map[string]interface{}, len(m))
		for k, val := range m {
			out[asStr(k)] = val
		}
		return out
	}
	return map[string]interface{}{}
}

// fitLayout stretches its single child to fill and reports each resize.
type fitLayout struct{ onResize func(fyne.Size) }

func (l *fitLayout) Layout(objs []fyne.CanvasObject, size fyne.Size) {
	if l.onResize != nil {
		l.onResize(size)
	}
	for _, o := range objs {
		o.Resize(size)
		o.Move(fyne.NewPos(0, 0))
	}
}

func (l *fitLayout) MinSize([]fyne.CanvasObject) fyne.Size { return fyne.NewSize(300, 200) }

const setupLua = `
pcall(function()
  vim.o.mouse = 'a'          -- mouse-drag -> nvim Visual selection
  vim.o.termguicolors = true
  vim.o.number = true
  pcall(vim.cmd.colorscheme, 'codedark')
  local map = vim.keymap.set
  -- Copy/paste through the system clipboard (needs xclip / wl-clipboard),
  -- identical to the real editor so selection+copy+paste is testable here.
  map('v', '<C-c>', '"+y', {silent=true})
  map('v', '<C-x>', '"+d', {silent=true})
  map('n', '<C-v>', function() if vim.bo.modifiable then vim.cmd('normal! "+p') end end, {silent=true})
  map('i', '<C-v>', '<C-r><C-o>+', {silent=true})
  map({'n','i'}, '<C-a>', '<Esc>ggVG')
end)
pcall(function() require('neo-tree').setup({}) end)
pcall(function()
  local map = vim.keymap.set
  if pcall(require, 'neo-tree.command') then
    map('n', '<C-b>', function() require('neo-tree.command').execute({toggle=true, source='filesystem', position='left', reveal=true}) end, {silent=true})
  end
  if pcall(require, 'telescope.builtin') then
    map('n', '<C-p>', function() require('telescope.builtin').find_files() end, {silent=true})
  end
end)
return true`
