package ui

import (
	"image/color"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/dialog"
	"fyne.io/fyne/v2/theme"
	"fyne.io/fyne/v2/widget"
)

// statusColor maps a tab status to its indicator dot color.
func statusColor(s SessionStatus) color.Color {
	switch s {
	case StatusThink, StatusToolUse:
		return color.NRGBA{R: 0xf5, G: 0xa6, B: 0x23, A: 0xff} // amber — working
	case StatusDone:
		return color.NRGBA{R: 0x3f, G: 0xb9, B: 0x50, A: 0xff} // green
	case StatusError:
		return color.NRGBA{R: 0xe5, G: 0x48, B: 0x48, A: 0xff} // red
	default:
		return theme.Color(theme.ColorNameDisabled) // idle
	}
}

// showFormDialog shows a single-widget OK/Cancel dialog and reports the choice.
func showFormDialog(win fyne.Window, title string, content fyne.CanvasObject, onDone func(ok bool)) {
	d := dialog.NewCustomConfirm(title, "OK", "Cancel", content, onDone, win)
	d.Resize(fyne.NewSize(420, 160))
	d.Show()
}

// labeledForm builds a two-column form container from label/widget pairs.
func labeledForm(rows ...formRow) *fyne.Container {
	items := make([]*widget.FormItem, 0, len(rows))
	for _, r := range rows {
		items = append(items, widget.NewFormItem(r.label, r.field))
	}
	form := widget.NewForm(items...)
	return container.NewVBox(form)
}

type formRow struct {
	label string
	field fyne.CanvasObject
}
