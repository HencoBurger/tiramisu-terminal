// Command spike-uiattach is a throwaway measurement spike for the editor
// rendering rewrite: instead of running nvim in a PTY and screen-scraping its
// ANSI output through the fyne-io/terminal emulator, it runs `nvim --embed` and
// attaches as a UI via nvim_ui_attach (ext_linegrid). nvim then streams
// structured redraw events (grid_line/grid_scroll/hl_attr_define/flush) which we
// apply to a grid model and render through a Fyne widget.TextGrid.
//
// The point is to MEASURE: it prints per-flush render time so we can tell
// whether TextGrid rendering itself is the wall (→ we need a custom draw path)
// or whether the old slowness was just the emulator's redundant refreshes.
//
// Run it from a real terminal (it opens a window):
//
//	go run ./cmd/spike-uiattach
//
// Keys: i to insert, Esc, Ctrl+B file tree, Ctrl+P find files, :q to quit nvim.
package main

import (
	"fmt"
	"image/color"
	"log"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"fyne.io/fyne/v2"
	fyneapp "fyne.io/fyne/v2/app"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/driver/desktop"
	"fyne.io/fyne/v2/theme"
	"fyne.io/fyne/v2/widget"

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

type editor struct {
	v   *nvim.Nvim
	tg  *widget.TextGrid
	win fyne.Window

	// grid model, all mutated on the single redraw goroutine.
	w, h           int
	cells          [][]cell
	curRow, curCol int
	hl             map[int]attr
	defFg, defBg   color.Color

	cellW, cellH float32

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

	// --embed makes nvim speak msgpack-RPC over stdio (no PTY). Prepend the
	// app's runtime dir so the bundled neo-tree/telescope + codedark load.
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
	e := &editor{
		v:     v,
		tg:    widget.NewTextGrid(),
		hl:    map[int]attr{},
		defFg: color.White,
		defBg: color.Black,
	}
	// Cell metrics from the monospace font (approximate; good enough to size the
	// grid we ask nvim for).
	m := fyne.MeasureText("W", theme.TextSize(), fyne.TextStyle{Monospace: true})
	e.cellW, e.cellH = m.Width, m.Height
	if e.cellW < 1 {
		e.cellW = 8
	}
	if e.cellH < 1 {
		e.cellH = 16
	}

	// Register the redraw handler BEFORE attaching so no events are missed.
	if err := v.RegisterHandler("redraw", func(updates ...[]interface{}) {
		e.onRedraw(updates)
	}); err != nil {
		log.Fatalf("register redraw handler: %v", err)
	}

	win := a.NewWindow("spike: nvim --embed (ui_attach)")
	e.win = win
	win.SetContent(container.New(&fitLayout{onResize: e.onResize}, e.tg))
	win.Resize(fyne.NewSize(1000, 640))

	// Initial grid size from the intended window size.
	cols := int(1000 / e.cellW)
	rows := int(640 / e.cellH)
	e.resizeModel(cols, rows)
	if err := v.AttachUI(cols, rows, map[string]interface{}{"ext_linegrid": true}); err != nil {
		log.Fatalf("ui_attach: %v", err)
	}

	// Best-effort: theme + bundled plugins (defaults; icons may be tofu here —
	// this spike measures render speed, not polish).
	go func() {
		var ok bool
		_ = v.ExecLua(setupLua, &ok)
	}()

	// SPIKE_BENCH=1 auto-drives a scroll storm over a big file so render timing
	// can be measured without a human at the keyboard.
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
					e.defFg = rgb(fg)
				}
				if bg := asInt(a[1]); bg >= 0 {
					e.defBg = rgb(bg)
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
	// Preserve overlap so an in-place resize doesn't blank the screen before the
	// follow-up grid_line events arrive.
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

func (e *editor) colors(hl int) (fg, bg color.Color) {
	fg, bg = e.defFg, e.defBg
	if a, ok := e.hl[hl]; ok {
		if a.fg >= 0 {
			fg = rgb(a.fg)
		}
		if a.bg >= 0 {
			bg = rgb(a.bg)
		}
		if a.reverse {
			fg, bg = bg, fg
		}
	}
	return fg, bg
}

// render rebuilds the TextGrid rows off-thread, then swaps + refreshes on the
// Fyne main thread, timing the (blocking) refresh so we can report the real
// per-frame render cost.
func (e *editor) render() {
	rows := make([]widget.TextGridRow, e.h)
	for y := 0; y < e.h; y++ {
		cs := make([]widget.TextGridCell, e.w)
		for x := 0; x < e.w; x++ {
			c := e.cells[y][x]
			fg, bg := e.colors(c.hl)
			if y == e.curRow && x == e.curCol { // block cursor: invert
				fg, bg = bg, fg
			}
			style := &widget.CustomTextGridStyle{FGColor: fg, BGColor: bg}
			if a, ok := e.hl[c.hl]; ok {
				style.TextStyle = fyne.TextStyle{Monospace: true, Bold: a.bold, Italic: a.italic}
			} else {
				style.TextStyle = fyne.TextStyle{Monospace: true}
			}
			cs[x] = widget.TextGridCell{Rune: c.r, Style: style}
		}
		rows[y] = widget.TextGridRow{Cells: cs}
	}

	start := time.Now()
	fyne.DoAndWait(func() {
		e.tg.Rows = rows
		e.tg.Refresh()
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
	// Ctrl+letter → <C-x> so mappings like Ctrl+B / Ctrl+P reach nvim.
	for r := 'a'; r <= 'z'; r++ {
		key := fyne.KeyName(strings.ToUpper(string(r)))
		ch := r
		c.AddShortcut(&desktop.CustomShortcut{KeyName: key, Modifier: fyne.KeyModifierControl},
			func(fyne.Shortcut) { e.input(fmt.Sprintf("<C-%c>", ch)) })
	}
}

func (e *editor) input(keys string) {
	go func() { _, _ = e.v.Input(keys) }()
}

// bench auto-drives a scroll storm so per-flush render time can be measured
// headlessly (SPIKE_BENCH=1). It opens a large source file and pages up/down.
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

// onResize recomputes the grid size from the pixel size and asks nvim to resize,
// debounced so a drag doesn't spam try_resize.
func (e *editor) onResize(size fyne.Size) {
	cols := int(size.Width / e.cellW)
	rows := int(size.Height / e.cellH)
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

func rgb(n int) color.Color {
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
pcall(vim.cmd.colorscheme, 'codedark')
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
