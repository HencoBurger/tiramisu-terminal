// Command render answers the crispness question headlessly: it rasterizes a
// terminal-shaped grid of monospace text through Gio's GPU pipeline at a chosen
// device scale and writes a PNG.
//
// This is the direct counterpart to the Fyne measurements. There the atlas
// rasterized glyphs at *logical* size and the toolkit upscaled the finished
// bitmap, which produced a fractional line pitch (24.5px at scale 1.5) and soft
// edges. Gio is handed the scale up front via unit.Metric, so the question is
// whether its output lands on whole pixels instead.
//
// It needs only EGL — no X11, no window, no compositor.
//
//	go run ./cmd/render -scale 1.5 -out gio15.png
package main

import (
	"flag"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"log"
	"os"

	"gioui.org/font"
	"gioui.org/font/gofont"
	"gioui.org/gpu/headless"
	"gioui.org/layout"
	"gioui.org/op"
	"gioui.org/op/clip"
	"gioui.org/op/paint"
	"gioui.org/text"
	"gioui.org/unit"
	"gioui.org/widget"
)

func main() {
	scale := flag.Float64("scale", 1.0, "device pixel ratio (PxPerDp/PxPerSp)")
	wDp := flag.Int("w", 900, "window width in dp")
	hDp := flag.Int("h", 600, "window height in dp")
	out := flag.String("out", "gio.png", "output PNG path")
	flag.Parse()

	// Physical surface size, exactly as a real window at this scale would be.
	pxW := int(float64(*wDp)*(*scale) + 0.5)
	pxH := int(float64(*hDp)*(*scale) + 0.5)

	win, err := headless.NewWindow(pxW, pxH)
	if err != nil {
		log.Fatalf("headless window (needs EGL): %v", err)
	}
	defer win.Release()

	shaper := text.NewShaper(text.WithCollection(gofont.Collection()))
	mono := font.Font{Typeface: "Go Mono"}

	var ops op.Ops
	gtx := layout.Context{
		Ops:         &ops,
		Metric:      unit.Metric{PxPerDp: float32(*scale), PxPerSp: float32(*scale)},
		Constraints: layout.Exact(image.Pt(pxW, pxH)),
	}

	paint.Fill(gtx.Ops, color.NRGBA{R: 0x1e, G: 0x1e, B: 0x22, A: 0xff})

	const fontSize = unit.Sp(14)
	lineH := gtx.Sp(fontSize) * 4 / 3
	fmt.Printf("scale=%.2f surface=%dx%dpx  sp(14)=%dpx  lineHeight=%dpx\n",
		*scale, pxW, pxH, gtx.Sp(fontSize), lineH)

	fg := color.NRGBA{R: 0xdc, G: 0xdf, B: 0xe4, A: 0xff}
	y := 0
	for i := 1; i <= 26 && y+lineH < pxH; i++ {
		drawLine(gtx, shaper, mono, fontSize,
			fmt.Sprintf("line %02d The quick brown fox jumps ILM 0123", i), fg, y)
		y += lineH
	}

	if err := win.Frame(gtx.Ops); err != nil {
		log.Fatalf("frame: %v", err)
	}
	img := image.NewRGBA(image.Rect(0, 0, pxW, pxH))
	if err := win.Screenshot(img); err != nil {
		log.Fatalf("screenshot: %v", err)
	}
	f, err := os.Create(*out)
	if err != nil {
		log.Fatal(err)
	}
	defer f.Close()
	if err := png.Encode(f, img); err != nil {
		log.Fatal(err)
	}
	fmt.Println("wrote", *out)
}

func drawLine(gtx layout.Context, sh *text.Shaper, f font.Font, size unit.Sp, s string, col color.NRGBA, y int) {
	defer op.Offset(image.Pt(8, y)).Push(gtx.Ops).Pop()
	m := op.Record(gtx.Ops)
	paint.ColorOp{Color: col}.Add(gtx.Ops)
	material := m.Stop()
	cs := gtx.Constraints
	gtx.Constraints.Min = image.Point{}
	defer clip.Rect(image.Rect(0, 0, cs.Max.X, gtx.Sp(size)*2)).Push(gtx.Ops).Pop()
	widget.Label{MaxLines: 1}.Layout(gtx, sh, f, size, s, material)
}
