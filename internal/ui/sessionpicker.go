package ui

import (
	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/canvas"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/dialog"
	"fyne.io/fyne/v2/layout"
	"fyne.io/fyne/v2/theme"
	"fyne.io/fyne/v2/widget"

	"tiramisu/internal/app"
)

// showSessionPicker renders the mandatory startup view: pick, create, or delete
// a window session. Loading one swaps in the tab shell (enterSession).
func (u *UI) showSessionPicker() {
	summaries, _ := u.app.ListWindowSessions()

	title := widget.NewLabelWithStyle("Choose a session", fyne.TextAlignLeading, fyne.TextStyle{Bold: true})

	var list *widget.List
	list = widget.NewList(
		func() int { return len(summaries) },
		func() fyne.CanvasObject {
			return container.NewBorder(nil, nil, nil,
				container.NewHBox(
					widget.NewButtonWithIcon("", theme.DocumentCreateIcon(), nil),
					widget.NewButtonWithIcon("", theme.DeleteIcon(), nil)),
				widget.NewLabel("session"))
		},
		func(i widget.ListItemID, o fyne.CanvasObject) {
			row := o.(*fyne.Container)
			s := summaries[i]
			row.Objects[0].(*widget.Label).SetText(sessionLabel(s))
			btns := row.Objects[1].(*fyne.Container)
			ren := btns.Objects[0].(*widget.Button)
			ren.OnTapped = func() { u.promptRenameSession(s.ID, s.Name, u.showSessionPicker) }
			del := btns.Objects[1].(*widget.Button)
			del.OnTapped = func() {
				dialog.NewConfirm("Delete session",
					"Delete \""+s.Name+"\"? Its tabs and layout are removed (project files are untouched).",
					func(ok bool) {
						if ok {
							_ = u.app.DeleteWindowSession(s.ID)
							u.showSessionPicker()
						}
					}, u.win).Show()
			}
		},
	)
	list.OnSelected = func(i widget.ListItemID) {
		u.loadSession(summaries[i].ID)
	}

	createBtn := widget.NewButtonWithIcon("New session", theme.ContentAddIcon(), func() {
		u.promptNewSession("", "")
	})

	// Present the picker as a compact centered card, styled like the
	// switch-session dialog rather than a full-window list.
	content := container.NewBorder(
		container.New(layout.NewCustomPaddedLayout(0, 8, 0, 0), title),
		container.New(layout.NewCustomPaddedLayout(8, 0, 0, 0), container.NewCenter(createBtn)),
		nil, nil,
		container.NewGridWrap(fyne.NewSize(420, 340), list),
	)
	bg := canvas.NewRectangle(theme.Color(theme.ColorNameOverlayBackground))
	bg.CornerRadius = 8
	card := container.NewStack(bg, container.New(layout.NewCustomPaddedLayout(12, 12, 16, 16), content))
	u.win.SetContent(container.NewCenter(card))
}

// promptNewSession asks for a session name and the folder its tabs open in,
// then creates and enters the session. name/folder pre-fill the form so a
// failed folder check can re-open it with what the user typed.
func (u *UI) promptNewSession(name, folder string) {
	nameEntry := widget.NewEntry()
	nameEntry.SetPlaceHolder("Session name")
	nameEntry.SetText(name)
	folderRow, folderEntry := u.newFolderField(folder, "Folder new tabs open in (optional)")
	form := labeledForm(formRow{"Name", nameEntry}, formRow{"Folder", folderRow})

	d := dialog.NewCustomConfirm("New session", "Create", "Cancel", form, func(ok bool) {
		if !ok {
			return
		}
		name := nameEntry.Text
		if name == "" {
			name = "Session"
		}
		dir := ""
		if folderEntry.Text != "" {
			var err error
			if dir, err = checkDir(folderEntry.Text); err != nil {
				dialog.ShowError(err, u.win)
				u.promptNewSession(nameEntry.Text, folderEntry.Text)
				return
			}
		}
		ws, err := u.app.CreateWindowSession(name, dir)
		if err != nil {
			dialog.ShowError(err, u.win)
			return
		}
		u.enterSession(&ws)
	}, u.win)
	d.Resize(fyne.NewSize(560, 200))
	d.Show()
	u.win.Canvas().Focus(nameEntry)
}

// promptRenameSession renames a saved window session, updating the live
// window title when it's the loaded one, then runs onDone (list refresh).
func (u *UI) promptRenameSession(id, current string, onDone func()) {
	entry := widget.NewEntry()
	entry.SetText(current)
	showFormDialog(u.win, "Rename session", entry, func(ok bool) {
		if !ok || entry.Text == "" || entry.Text == current {
			return
		}
		if err := u.app.RenameWindowSession(id, entry.Text); err != nil {
			dialog.ShowError(err, u.win)
			return
		}
		if u.session != nil && u.session.ID == id {
			u.session.Name = entry.Text
			u.win.SetTitle(entry.Text)
		}
		if onDone != nil {
			onDone()
		}
	})
}

func (u *UI) loadSession(id string) {
	ws, err := u.app.LoadWindowSession(id)
	if err != nil {
		dialog.ShowError(err, u.win)
		return
	}
	u.enterSession(&ws)
}

// showSessionSwitcher lets the user jump to a different session mid-run. In this
// single-window model, switching persists the current session then reloads the
// picker (loading another replaces the tab shell).
func (u *UI) showSessionSwitcher() {
	u.flushSave()
	summaries, _ := u.app.ListWindowSessions()
	if len(summaries) == 0 {
		u.showSessionPicker()
		return
	}
	var d dialog.Dialog
	sel := widget.NewList(
		func() int { return len(summaries) },
		func() fyne.CanvasObject {
			return container.NewBorder(nil, nil, nil,
				widget.NewButtonWithIcon("", theme.DocumentCreateIcon(), nil),
				widget.NewLabel("s"))
		},
		func(i widget.ListItemID, o fyne.CanvasObject) {
			row := o.(*fyne.Container)
			s := summaries[i]
			row.Objects[0].(*widget.Label).SetText(sessionLabel(s))
			row.Objects[1].(*widget.Button).OnTapped = func() {
				d.Hide()
				u.promptRenameSession(s.ID, s.Name, u.showSessionSwitcher)
			}
		},
	)
	d = dialog.NewCustom("Switch session", "Cancel", container.NewGridWrap(fyne.NewSize(360, 320), sel), u.win)
	sel.OnSelected = func(i widget.ListItemID) {
		d.Hide()
		u.loadSession(summaries[i].ID)
	}
	d.Show()
}

func sessionLabel(s app.WindowSessionSummary) string {
	n := "tab"
	if s.TabCount != 1 {
		n = "tabs"
	}
	return s.Name + "  (" + itoa(s.TabCount) + " " + n + ")"
}
