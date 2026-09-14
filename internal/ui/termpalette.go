package ui

import (
	"image/color"
	_ "unsafe" // for go:linkname

	"github.com/charmbracelet/x/ansi"
	_ "github.com/fyne-io/terminal"
)

// termANSI is the palette for ANSI indices 0-15, shared by both display
// backends. One Half Dark-ish, tuned for readability on the app's #1e1e22
// background: the raw VGA palette that both the VT emulator and the terminal
// widget fall back to (#800000 red, #000080 blue) is near-illegible there.
// Brights are genuinely lighter than their base so bold output stays
// distinguishable — the atlas has no bold face to lean on.
//
// Indices 16-255 are the standard xterm cube/grayscale ramp and pass through
// untouched; only 0-15 are ever remapped.
var termANSI = [16]color.NRGBA{
	{0x28, 0x2c, 0x34, 0xff}, // 0  black — lifted off the background so it stays visible
	{0xe0, 0x6c, 0x75, 0xff}, // 1  red
	{0x98, 0xc3, 0x79, 0xff}, // 2  green
	{0xe5, 0xc0, 0x7b, 0xff}, // 3  yellow
	{0x61, 0xaf, 0xef, 0xff}, // 4  blue
	{0xc6, 0x78, 0xdd, 0xff}, // 5  magenta
	{0x56, 0xb6, 0xc2, 0xff}, // 6  cyan
	{0xdc, 0xdf, 0xe4, 0xff}, // 7  white
	{0x5c, 0x63, 0x70, 0xff}, // 8  bright black
	{0xef, 0x8a, 0x92, 0xff}, // 9  bright red
	{0xb3, 0xd6, 0x8f, 0xff}, // 10 bright green
	{0xf0, 0xd0, 0x9a, 0xff}, // 11 bright yellow
	{0x8a, 0xc6, 0xf5, 0xff}, // 12 bright blue
	{0xd7, 0x9b, 0xea, 0xff}, // 13 bright magenta
	{0x7f, 0xcd, 0xd6, 0xff}, // 14 bright cyan
	{0xff, 0xff, 0xff, 0xff}, // 15 bright white
}

// termDefaultFg / termDefaultBg are the colors for cells that carry no explicit
// SGR color. The background matches theme.ColorNameBackground so the terminal
// is the same shade as the rest of the app.
var (
	termDefaultFg = termANSI[7]
	termDefaultBg = color.NRGBA{0x1e, 0x1e, 0x22, 0xff}
)

// termColor resolves a VT cell color to a concrete RGBA. nil means "no SGR
// color set" — the caller's default. ANSI 0-15 come from termANSI; 256-color
// indices and true color resolve themselves. bold promotes a base color to its
// bright counterpart (the usual terminal convention, and the only way bold
// reads differently here); faint blends toward the background.
func termColor(c color.Color, def color.NRGBA, bold, faint bool) color.NRGBA {
	out := def
	if c != nil {
		if i, ok := ansiIndex(c); ok && i >= 0 && i < 16 {
			if bold && i < 8 {
				i += 8
			}
			out = termANSI[i]
		} else {
			r, g, b, _ := c.RGBA()
			out = color.NRGBA{R: uint8(r >> 8), G: uint8(g >> 8), B: uint8(b >> 8), A: 0xff}
		}
	}
	if faint {
		out = blend(out, termDefaultBg, 0.45)
	}
	return out
}

// ansiIndex reports the palette index behind a cell color, for the basic and
// 256-color types the emulator stores. True color has no index.
func ansiIndex(c color.Color) (int, bool) {
	switch v := c.(type) {
	case ansi.BasicColor:
		return int(v), true
	case ansi.IndexedColor:
		return int(v), true
	}
	return 0, false
}

// blend mixes toward dst by t (0 = src, 1 = dst).
func blend(src, dst color.NRGBA, t float64) color.NRGBA {
	mix := func(a, b uint8) uint8 { return uint8(float64(a) + (float64(b)-float64(a))*t) }
	return color.NRGBA{R: mix(src.R, dst.R), G: mix(src.G, dst.G), B: mix(src.B, dst.B), A: 0xff}
}

// The fyne-io/terminal widget (the TIRAMISU_PTY fallback backend) hardcodes the
// CGA palette for ANSI 30-37 and exposes no palette API or OSC 4 handling.
// Linkname into its palette var is the contained alternative to forking: if
// upstream renames the var this fails at link time, loudly, instead of
// drifting. Index 0 stays as-is — on that path it is effectively
// background-only.
//
//go:linkname termBasicColors github.com/fyne-io/terminal.basicColors
var termBasicColors []color.Color

func init() {
	for i := 1; i < 8 && i < len(termBasicColors); i++ {
		termBasicColors[i] = termANSI[i]
	}
}
