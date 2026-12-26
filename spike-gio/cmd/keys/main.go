// Command spike-gio evaluates Gio as a replacement for the Fyne rendering layer.
//
// It answers the three questions that drove every rendering/input bug we hit in
// the Fyne build:
//
//  1. Does text land on the physical pixel grid at fractional scale, or does it
//     get resampled? (The Fyne atlas rendered at logical size and was upscaled,
//     giving a non-integer line pitch and soft glyphs.)
//  2. Do key events carry modifiers, so Shift+Tab and Shift+Arrow are
//     distinguishable? (fyne.KeyEvent has no modifier field, and the glfw driver
//     refuses to build a shortcut for shift-only combos.)
//  3. Does Tab reach the widget, or does the toolkit eat it for focus traversal?
//     (Fyne needs fyne.Tabbable; Gio documents the same caveat on key.Filter.)
//
// Run it, then screenshot: the grid is deliberately terminal-shaped so the line
// pitch and glyph edges can be measured the same way we measured the Fyne
// output.
//
//	go run . # add -keys to log every key event to stdout
package main

import (
	"flag"
	"fmt"
	"image"
	"image/color"
	"log"
	"os"
	"strings"

	"gioui.org/app"
	"gioui.org/font"
	"gioui.org/font/gofont"
	"gioui.org/io/event"
	"gioui.org/io/key"
	"gioui.org/layout"
	"gioui.org/op"
	"gioui.org/op/clip"
	"gioui.org/op/paint"
	"gioui.org/text"
	"gioui.org/unit"
	"gioui.org/widget"
)

var logKeys = flag.Bool("keys", false, "log every key event (name + modifiers) to stdout")

// The grid content mirrors the Fyne screenshots so the two are comparable.
var gridLines = func() []string {
	var out []string
	for i := 1; i <= 26; i++ {
		out = append(out, fmt.Sprintf("line %02d The quick brown fox jumps ILM 0123", i))
	}
	return out
}()

// ANSI-ish palette, same tuned values as internal/ui/termpalette.go, so the
// colour rendering is comparable too.
var palette = []color.NRGBA{
	{R: 0xe0, G: 0x6c, B: 0x75, A: 0xff},
	{R: 0x98, G: 0xc3, B: 0x79, A: 0xff},
	{R: 0xe5, G: 0xc0, B: 0x7b, A: 0xff},
	{R: 0x61, G: 0xaf, B: 0xef, A: 0xff},
	{R: 0xc6, G: 0x78, B: 0xdd, A: 0xff},
	{R: 0x56, G: 0xb6, B: 0xc2, A: 0xff},
}

type keyLog struct {
	lines []string
}

func (k *keyLog) add(s string) {
	k.lines = append(k.lines, s)
	if len(k.lines) > 6 {
		k.lines = k.lines[len(k.lines)-6:]
	}
	if *logKeys {
		fmt.Println("KEY", s)
	}
}

func main() {
	flag.Parse()
	go func() {
		w := new(app.Window)
		w.Option(app.Title("gio spike"), app.Size(unit.Dp(900), unit.Dp(600)))
		if err := loop(w); err != nil {
			log.Fatal(err)
		}
		os.Exit(0)
	}()
	app.Main()
}

func loop(w *app.Window) error {
	shaper := text.NewShaper(text.WithCollection(gofont.Collection()))
	mono := font.Font{Typeface: "Go Mono"}
	var ops op.Ops
	var kl keyLog
	tag := new(bool) // focus/event tag
	reported := false

	for {
		switch e := w.Event().(type) {
		case app.DestroyEvent:
			return e.Err
		case app.FrameEvent:
			gtx := app.NewContext(&ops, e)

			// Report the real device scale once: this is the number the Fyne
			// renderer never consulted.
			if !reported {
				reported = true
				fmt.Printf("SCALE PxPerDp=%.3f PxPerSp=%.3f  window=%dx%d px\n",
					gtx.Metric.PxPerDp, gtx.Metric.PxPerSp,
					gtx.Constraints.Max.X, gtx.Constraints.Max.Y)
			}

			// Claim keyboard focus and register for keys. Tab and Shift+Tab are
			// only delivered because they are named explicitly — Gio documents
			// this on key.Filter, the same opt-in Fyne needs via AcceptsTab.
			event.Op(gtx.Ops, tag)
			gtx.Execute(key.FocusCmd{Tag: tag})
			filters := []event.Filter{
				key.Filter{Focus: tag, Name: key.NameTab, Optional: key.ModShift | key.ModCtrl},
				key.Filter{Focus: tag, Name: key.NameRightArrow, Optional: key.ModShift | key.ModCtrl},
				key.Filter{Focus: tag, Name: key.NameLeftArrow, Optional: key.ModShift | key.ModCtrl},
				key.Filter{Focus: tag, Name: key.NameUpArrow, Optional: key.ModShift | key.ModCtrl},
				key.Filter{Focus: tag, Name: key.NameDownArrow, Optional: key.ModShift | key.ModCtrl},
				key.Filter{Focus: tag, Optional: key.ModShift | key.ModCtrl},
			}
			for {
				ev, ok := gtx.Event(filters...)
				if !ok {
					break
				}
				if ke, ok := ev.(key.Event); ok && ke.State == key.Press {
					kl.add(describe(ke))
				}
			}

			paint.Fill(gtx.Ops, color.NRGBA{R: 0x1e, G: 0x1e, B: 0x22, A: 0xff})
			drawGrid(gtx, shaper, mono, &kl)
			e.Frame(gtx.Ops)
		}
	}
}

// describe renders a key event the way a terminal would need to encode it —
// this is exactly the information Fyne does not provide.
func describe(e key.Event) string {
	var mods []string
	if e.Modifiers.Contain(key.ModCtrl) {
		mods = append(mods, "Ctrl")
	}
	if e.Modifiers.Contain(key.ModShift) {
		mods = append(mods, "Shift")
	}
	if e.Modifiers.Contain(key.ModAlt) {
		mods = append(mods, "Alt")
	}
	name := string(e.Name)
	if name == "\t" || e.Name == key.NameTab {
		name = "Tab"
	}
	enc := ""
	if e.Name == key.NameTab && e.Modifiers.Contain(key.ModShift) {
		enc = "  -> CSI Z (backtab)"
	}
	if len(mods) == 0 {
		return name + enc
	}
	return strings.Join(mods, "+") + "+" + name + enc
}

func drawGrid(gtx layout.Context, sh *text.Shaper, f font.Font, kl *keyLog) {
	const fontSize = unit.Sp(14)
	lineH := gtx.Sp(fontSize) * 4 / 3 // approximate cell height in px

	y := 0
	for i, s := range gridLines {
		col := color.NRGBA{R: 0xdc, G: 0xdf, B: 0xe4, A: 0xff}
		if i%3 == 1 {
			col = palette[i%len(palette)]
		}
		drawLine(gtx, sh, f, fontSize, s, col, y)
		y += lineH
	}

	// Key readout panel, so a screenshot shows what arrived.
	y += lineH
	drawLine(gtx, sh, f, fontSize, "--- key events (press Tab / Shift+Tab / Shift+Arrow) ---",
		color.NRGBA{R: 0xe5, G: 0xc0, B: 0x7b, A: 0xff}, y)
	y += lineH
	for _, l := range kl.lines {
		drawLine(gtx, sh, f, fontSize, "  "+l, color.NRGBA{R: 0x98, G: 0xc3, B: 0x79, A: 0xff}, y)
		y += lineH
	}
}

func drawLine(gtx layout.Context, sh *text.Shaper, f font.Font, size unit.Sp, s string, col color.NRGBA, y int) {
	defer op.Offset(image.Pt(8, y)).Push(gtx.Ops).Pop()
	paint.ColorOp{Color: col}.Add(gtx.Ops)
	m := op.Record(gtx.Ops)
	paint.ColorOp{Color: col}.Add(gtx.Ops)
	material := m.Stop()
	cs := gtx.Constraints
	gtx.Constraints.Min = image.Point{}
	defer clip.Rect(image.Rect(0, 0, cs.Max.X, gtx.Sp(size)*2)).Push(gtx.Ops).Pop()
	widget.Label{MaxLines: 1}.Layout(gtx, sh, f, size, s, material)
}
