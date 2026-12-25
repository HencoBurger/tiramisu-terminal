package ui

import (
	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/dialog"
	"fyne.io/fyne/v2/widget"

	"tiramisu/internal/app"
)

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
		if v := u.viewFor(id); v != nil {
			u.mu.Lock()
			v.session.Name = entry.Text
			u.mu.Unlock()
			v.applyColor() // an auto colour follows the name
			if v == u.sessionView {
				u.win.SetTitle(entry.Text)
			}
		}
		u.sidebar.reload()
		if onDone != nil {
			onDone()
		}
	})
}

// confirmStopSession asks before ending a running session's tab processes.
func (u *UI) confirmStopSession(v *sessionView) {
	d := dialog.NewConfirm("Stop session",
		"Stop \""+v.session.Name+"\"? Everything running in its tabs is ended. The tabs and layout are kept and come back when you open it again.",
		func(ok bool) {
			if ok {
				u.stopSession(v)
			}
		}, u.win)
	d.SetConfirmText("Stop")
	d.SetDismissText("Keep running")
	d.Show()
}

// confirmDeleteSession removes a saved session, stopping it first if it runs.
func (u *UI) confirmDeleteSession(id, name string) {
	dialog.NewConfirm("Delete session",
		"Delete \""+name+"\"? Its tabs and layout are removed (project files are untouched).",
		func(ok bool) {
			if !ok {
				return
			}
			if v := u.viewFor(id); v != nil {
				u.stopSession(v)
			}
			// The keyring may have to ask the user to unlock it.
			go func() {
				err := u.app.DeleteWindowSession(id)
				u.do(func() {
					u.sidebar.reload()
					if err != nil {
						dialog.ShowError(err, u.win)
					}
				})
			}()
		}, u.win).Show()
}

// showSessionSwitcher is the keyboard route to the drawer's job: pick a
// session to put on screen, without opening the drawer.
func (u *UI) showSessionSwitcher() {
	summaries, _ := u.app.ListWindowSessions()
	if len(summaries) == 0 {
		u.promptNewSession("", "")
		return
	}
	var d dialog.Dialog
	sel := widget.NewList(
		func() int { return len(summaries) },
		func() fyne.CanvasObject { return widget.NewLabel("s") },
		func(i widget.ListItemID, o fyne.CanvasObject) {
			o.(*widget.Label).SetText(sessionLabel(summaries[i]))
		},
	)
	d = dialog.NewCustom("Switch session", "Cancel", container.NewGridWrap(fyne.NewSize(360, 320), sel), u.win)
	sel.OnSelected = func(i widget.ListItemID) {
		d.Hide()
		u.selectSession(summaries[i].ID)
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
