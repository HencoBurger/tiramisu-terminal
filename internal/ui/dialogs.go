package ui

import (
	"errors"
	"image/color"
	"os"
	"path/filepath"
	"strings"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/canvas"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/dialog"
	"fyne.io/fyne/v2/storage"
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
	case StatusWaiting:
		return color.NRGBA{R: 0x4c, G: 0x9d, B: 0xff, A: 0xff} // blue — needs you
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

// pickFolder shows the native directory chooser, opened at start when that is
// an existing directory (else the chooser's own default), and returns the
// selected path ("" on cancel).
func (u *UI) pickFolder(start string, onPick func(path string)) {
	d := dialog.NewFolderOpen(func(list fyne.ListableURI, err error) {
		if err != nil || list == nil {
			onPick("")
			return
		}
		onPick(list.Path())
	}, u.win)
	if dir := expandHome(start); dir != "" {
		if uri, err := storage.ListerForURI(storage.NewFileURI(dir)); err == nil {
			d.SetLocation(uri)
		}
	}
	d.Resize(fyne.NewSize(700, 500))
	d.Show()
}

// newFolderField is a path entry paired with a Browse… button that fills it
// from the folder chooser. Callers read entry.Text (run through expandHome)
// and hook entry.OnChanged as with any entry.
func (u *UI) newFolderField(initial, placeholder string) (row fyne.CanvasObject, entry *widget.Entry) {
	entry = widget.NewEntry()
	entry.SetPlaceHolder(placeholder)
	entry.SetText(initial)
	browse := widget.NewButtonWithIcon("Browse…", theme.FolderOpenIcon(), func() {
		u.pickFolder(entry.Text, func(path string) {
			if path != "" {
				entry.SetText(path)
			}
		})
	})
	return container.NewBorder(nil, nil, nil, browse, entry), entry
}

// expandHome trims a typed path and expands a leading "~" to the home dir.
func expandHome(p string) string {
	p = strings.TrimSpace(p)
	if p == "~" || strings.HasPrefix(p, "~/") {
		if home, err := os.UserHomeDir(); err == nil {
			p = home + p[1:]
		}
	}
	return p
}

// checkDir validates a folder typed by the user: it must exist and be a
// directory. Returns the cleaned absolute path.
func checkDir(p string) (string, error) {
	p = expandHome(p)
	if p == "" {
		return "", errors.New("choose a folder")
	}
	abs, err := filepath.Abs(p)
	if err != nil {
		return "", err
	}
	info, err := os.Stat(abs)
	if os.IsNotExist(err) {
		return "", errors.New("folder does not exist: " + abs)
	}
	if err != nil {
		return "", err
	}
	if !info.IsDir() {
		return "", errors.New(abs + " is not a folder")
	}
	return abs, nil
}

// headerBar puts a panel's top row of controls (chat header, editor toolbar)
// on its own tinted ground with a divider under it, so it reads as the
// panel's toolbar rather than blending into both the tab strip above and the
// content below.
func headerBar(content fyne.CanvasObject) fyne.CanvasObject {
	bg := canvas.NewRectangle(theme.Color(colorNameHeaderBar))
	return container.NewBorder(nil, widget.NewSeparator(), nil, nil,
		container.NewStack(bg, container.NewPadded(content)))
}
