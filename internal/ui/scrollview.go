package ui

import (
	"fmt"
	"strings"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/canvas"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/theme"
	"fyne.io/fyne/v2/widget"
)

// escEntry is an Entry whose Escape key triggers a callback (closing the
// scrollback viewer) instead of being swallowed.
type escEntry struct {
	widget.Entry
	onEsc func()
}

func newEscEntry(onEsc func()) *escEntry {
	e := &escEntry{onEsc: onEsc}
	e.ExtendBaseWidget(e)
	return e
}

func (e *escEntry) TypedKey(ev *fyne.KeyEvent) {
	if ev.Name == fyne.KeyEscape && e.onEsc != nil {
		e.onEsc()
		return
	}
	e.Entry.TypedKey(ev)
}

// newScrollbackView renders captured terminal history as a searchable,
// virtualized text list: search on top (Esc or the Live button return to the
// live terminal), monospace lines below, opened scrolled to the bottom.
func newScrollbackView(u *UI, raw []byte, onClose func()) fyne.CanvasObject {
	lines := ansiToLines(raw)
	if len(lines) == 0 {
		lines = []string{"(no scrollback captured yet)"}
	}
	var matches []int
	cur := -1
	matchLbl := widget.NewLabel("")

	var list *widget.List
	list = widget.NewList(
		func() int { return len(lines) },
		func() fyne.CanvasObject {
			l := widget.NewLabel("line")
			l.TextStyle = fyne.TextStyle{Monospace: true}
			l.Wrapping = fyne.TextWrapOff
			return l
		},
		func(i widget.ListItemID, o fyne.CanvasObject) {
			l := o.(*widget.Label)
			bold := cur >= 0 && cur < len(matches) && matches[cur] == i
			if l.TextStyle.Bold != bold {
				l.TextStyle = fyne.TextStyle{Monospace: true, Bold: bold}
			}
			l.SetText(lines[i])
		},
	)

	updateMatches := func() {
		if len(matches) == 0 {
			matchLbl.SetText("")
			return
		}
		matchLbl.SetText(fmt.Sprintf("%d/%d", cur+1, len(matches)))
	}
	jump := func(delta int) {
		if len(matches) == 0 {
			return
		}
		cur = (cur + delta + len(matches)) % len(matches)
		list.ScrollTo(matches[cur])
		list.Refresh()
		updateMatches()
	}

	search := newEscEntry(onClose)
	search.SetPlaceHolder("Search history…  (Enter to search, Esc for live view)")
	search.OnSubmitted = func(q string) {
		matches = matches[:0]
		cur = -1
		if q != "" {
			lq := strings.ToLower(q)
			for i, ln := range lines {
				if strings.Contains(strings.ToLower(ln), lq) {
					matches = append(matches, i)
				}
			}
		}
		if len(matches) > 0 {
			cur = 0
			list.ScrollTo(matches[0])
		}
		list.Refresh()
		updateMatches()
	}

	up := widget.NewButtonWithIcon("", theme.MenuDropUpIcon(), func() { jump(-1) })
	down := widget.NewButtonWithIcon("", theme.MenuDropDownIcon(), func() { jump(1) })
	live := widget.NewButton("Live", onClose)
	live.Importance = widget.HighImportance

	top := container.NewBorder(nil, nil, nil,
		container.NewHBox(matchLbl, up, down, live), search)
	bg := canvas.NewRectangle(theme.Color(theme.ColorNameBackground))
	view := container.NewStack(bg, container.NewBorder(top, nil, nil, nil, list))

	// Bottom-scroll and focus once the overlay has been laid out (queued to
	// the next frame; a direct call here would run before sizing).
	u.do(func() {
		list.ScrollToBottom()
		u.win.Canvas().Focus(search)
	})
	return view
}
