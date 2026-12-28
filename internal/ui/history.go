package ui

import (
	"strings"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/dialog"
	"fyne.io/fyne/v2/theme"
	"fyne.io/fyne/v2/widget"

	"tiramisu/internal/app"
)

var historyKinds = []struct {
	label string
	kind  app.InputKind
}{{"Everything", ""}, {"Claude", app.InputClaude}, {"Terminal", app.InputShell}, {"Chat", app.InputChat}}

const thisTab, thisSession, allSessions = "This tab", "This session", "All sessions"

// historyView lists what the user has entered, to look it up and use it again.
type historyView struct {
	ui     *UI
	target *termView // the terminal to enter a text in again; may be nil

	session, tab string            // on screen; "" if there is none, or nothing is entered there
	names, tabs  map[string]string // of sessions, and of the open tabs, by id

	all, shown []app.InputEntry
	picked     int // in shown; -1 is none

	search              *widget.Entry
	kind, where         *widget.Select
	count               *widget.Label
	list                *widget.List
	text                *widget.Label
	copy, insert, erase *widget.Button
	dlg                 dialog.Dialog
}

func (u *UI) showHistory() {
	h := newHistoryView(u)
	h.dlg = dialog.NewCustom("History", "Close", h.object(), u.win)
	size := u.win.Canvas().Size()
	h.dlg.Resize(fyne.NewSize(min(1000, size.Width*0.9), min(720, size.Height*0.9)))
	h.dlg.Show()
	u.win.Canvas().Focus(h.search)
	h.load()
}

func newHistoryView(u *UI) *historyView {
	h := &historyView{ui: u, picked: -1, names: map[string]string{}, tabs: map[string]string{}}
	if u.session != nil && u.remote == nil {
		h.session = u.session.ID
	}
	sessions, _ := u.app.ListWindowSessions()
	for _, s := range sessions {
		h.names[s.ID] = s.Name
	}
	u.mu.Lock()
	for _, v := range u.views {
		for _, t := range v.tabs {
			h.tabs[t.State.ID] = t.State.Name
		}
	}
	u.mu.Unlock()
	if t := u.activeTab(); t != nil {
		if t.State.Type == "terminal" || t.State.Type == "chat" {
			h.tab = t.State.ID
		}
		if tp, ok := t.content.(*terminalPanel); ok {
			if p := tp.activePane(); p != nil {
				h.target = p.view
			}
		}
	}
	h.search = widget.NewEntry()
	h.search.SetPlaceHolder("Search…")
	h.search.OnChanged = func(string) { h.filter() }
	h.count = widget.NewLabel("Loading…")
	h.text = widget.NewLabel("")
	h.text.Wrapping = fyne.TextWrapWord
	h.text.Selectable = true
	h.list = widget.NewList(
		func() int { return len(h.shown) },
		func() fyne.CanvasObject {
			when, text := widget.NewLabel("Dec 27 2026 09:30"), widget.NewLabel("")
			text.Truncation = fyne.TextTruncateEllipsis
			return container.NewBorder(nil, nil, when, nil, text)
		},
		func(i widget.ListItemID, o fyne.CanvasObject) {
			row, e := o.(*fyne.Container), h.shown[i]
			row.Objects[0].(*widget.Label).SetText(strings.Join(strings.Fields(firstRunes(e.Text, 300)), " "))
			row.Objects[1].(*widget.Label).SetText(e.Time().Format("Jan 02 2006 15:04"))
		})
	h.list.OnSelected = h.pick
	h.copy = widget.NewButtonWithIcon("Copy", theme.ContentCopyIcon(), func() {
		fyne.CurrentApp().Clipboard().SetContent(h.shown[h.picked].Text)
	})
	h.insert = widget.NewButtonWithIcon("Put in terminal", theme.MailForwardIcon(), func() {
		text := h.shown[h.picked].Text
		h.dlg.Hide()
		h.ui.win.Canvas().Focus(h.target)
		h.target.insert(strings.TrimRight(text, "\n"))
	})
	h.insert.Importance = widget.HighImportance
	h.erase = widget.NewButtonWithIcon("Remove", theme.DeleteIcon(), func() { h.remove(h.shown[h.picked]) })
	names := make([]string, len(historyKinds))
	for i, k := range historyKinds {
		names[i] = k.label
	}
	h.kind = widget.NewSelect(names, nil)
	h.kind.SetSelected(names[0])
	h.kind.OnChanged = func(string) { h.filter() }
	places := []string{thisSession, allSessions}
	if h.session != "" && h.tab != "" {
		places = append([]string{thisTab}, places...)
	}
	h.where = widget.NewSelect(places, nil)
	h.where.SetSelected(thisSession)
	if h.session == "" {
		h.where.SetSelected(allSessions)
		h.where.Disable()
	}
	h.where.OnChanged = func(string) { h.filter() }
	h.filter()
	return h
}

func (h *historyView) object() fyne.CanvasObject {
	clear := widget.NewButton("Clear all…", h.clear)
	split := container.NewVSplit(h.list, container.NewVScroll(h.text))
	split.Offset = 0.7
	return container.NewBorder(
		container.NewBorder(nil, nil, container.NewHBox(h.where, h.kind), h.count, h.search),
		container.NewBorder(nil, nil, clear, container.NewHBox(h.erase, h.copy, h.insert)),
		nil, nil, split)
}

// load reads the record off the UI goroutine: it can be years of it.
func (h *historyView) load() {
	go func() {
		all, err := h.ui.app.InputHistory()
		h.ui.do(func() {
			h.all = all
			h.filter()
			if err != nil {
				dialog.ShowError(err, h.ui.win)
			}
		})
	}()
}

func (h *historyView) filter() {
	kind := app.InputKind("")
	for _, k := range historyKinds {
		if k.label == h.kind.Selected {
			kind = k.kind
		}
	}
	words := strings.Fields(strings.ToLower(h.search.Text))
	h.shown = nil
	for _, e := range h.all {
		if h.where.Selected != allSessions && e.Session != h.session || h.where.Selected == thisTab && e.Tab != h.tab {
			continue
		}
		if (kind == "" || e.Kind == kind) && hasWords(strings.ToLower(e.Text), words) {
			h.shown = append(h.shown, e)
		}
	}
	h.count.SetText(itoa(len(h.shown)) + " of " + itoa(len(h.all)))
	h.list.UnselectAll()
	h.list.Refresh()
	h.list.ScrollToTop()
	if len(h.shown) > 0 {
		h.pick(0)
	} else {
		h.pick(-1)
	}
}

func hasWords(text string, words []string) bool {
	for _, w := range words {
		if !strings.Contains(text, w) {
			return false
		}
	}
	return true
}

func (h *historyView) pick(i int) {
	h.picked = i
	for _, b := range []*widget.Button{h.copy, h.insert, h.erase} {
		b.Enable()
		if i < 0 || b == h.insert && h.target == nil {
			b.Disable()
		}
	}
	if i < 0 {
		h.text.SetText("")
		return
	}
	e := h.shown[i]
	where := string(e.Kind)
	if name := h.tabs[e.Tab]; name != "" {
		where = name + "  ·  " + where
	} else if e.Tab != "" {
		where = "a closed tab  ·  " + where
	}
	if name := h.names[e.Session]; name != "" {
		where = name + "  ·  " + where
	} else if e.Session != "" {
		where = "a deleted session  ·  " + where
	}
	if e.Dir != "" {
		where += "  ·  " + e.Dir
	}
	h.text.SetText(e.Time().Format("Monday 2 January 2006, 15:04:05") + "  ·  " + where + "\n\n" + firstRunes(e.Text, 20000))
}

func (h *historyView) remove(e app.InputEntry) {
	if err := h.ui.app.DeleteInput(e); err != nil {
		dialog.ShowError(err, h.ui.win)
		return
	}
	h.load()
}

func (h *historyView) clear() {
	d := dialog.NewConfirm("Clear history",
		"Remove everything from Tiramisu's history, of all sessions? This can't be undone.\nClaude and your shell keep histories of their own; those stay.",
		func(ok bool) {
			if !ok {
				return
			}
			if err := h.ui.app.ClearInputHistory(); err != nil {
				dialog.ShowError(err, h.ui.win)
			}
			h.load()
		}, h.ui.win)
	d.SetConfirmText("Clear")
	d.Show()
}

func firstRunes(s string, n int) string {
	if r := []rune(s); len(r) > n {
		return string(r[:n]) + "…"
	}
	return s
}
