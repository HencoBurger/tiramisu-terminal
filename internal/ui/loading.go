package ui

import (
	"image/color"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/canvas"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/widget"
)

// newLoadingOverlay is a centered spinner + label over an opaque backdrop, shown
// over a tab while its previous state restores (e.g. nvim starting and reopening
// files). Callers add the object to their root Stack and, once ready, remove it
// and call the returned stop func so the spinner animation doesn't keep running
// off-screen.
func newLoadingOverlay(label string) (obj fyne.CanvasObject, stop func()) {
	bg := canvas.NewRectangle(color.NRGBA{R: 24, G: 24, B: 27, A: 255})
	act := widget.NewActivity()
	act.Start()
	spinner := container.NewGridWrap(fyne.NewSize(44, 44), act)
	lbl := widget.NewLabelWithStyle(label, fyne.TextAlignCenter, fyne.TextStyle{})
	center := container.NewCenter(container.NewVBox(container.NewCenter(spinner), lbl))
	return container.NewStack(bg, center), act.Stop
}
