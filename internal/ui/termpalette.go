package ui

import (
	"image/color"
	_ "unsafe" // for go:linkname

	_ "github.com/fyne-io/terminal"
)

// The terminal widget hardcodes the CGA palette for ANSI colors 30-37 —
// #0000AA blue is illegible on our dark background — and exposes no palette
// API or OSC 4 handling. Linkname into its palette var is the contained
// alternative to forking: if upstream renames the var this fails at link
// time, loudly, instead of drifting.
//
//go:linkname termBasicColors github.com/fyne-io/terminal.basicColors
var termBasicColors []color.Color

func init() {
	// One Half Dark-ish palette, tuned for readability on #1e1e22. Index 0
	// (black) stays: it's effectively background-only on a dark theme.
	termBasicColors[1] = &color.RGBA{R: 0xe0, G: 0x6c, B: 0x75, A: 0xff} // red
	termBasicColors[2] = &color.RGBA{R: 0x98, G: 0xc3, B: 0x79, A: 0xff} // green
	termBasicColors[3] = &color.RGBA{R: 0xe5, G: 0xc0, B: 0x7b, A: 0xff} // yellow
	termBasicColors[4] = &color.RGBA{R: 0x61, G: 0xaf, B: 0xef, A: 0xff} // blue
	termBasicColors[5] = &color.RGBA{R: 0xc6, G: 0x78, B: 0xdd, A: 0xff} // magenta
	termBasicColors[6] = &color.RGBA{R: 0x56, G: 0xb6, B: 0xc2, A: 0xff} // cyan
	termBasicColors[7] = &color.RGBA{R: 0xdc, G: 0xdf, B: 0xe4, A: 0xff} // white
}
