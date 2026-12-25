package ui

import (
	"fmt"
	"slices"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/dialog"
	"fyne.io/fyne/v2/layout"
	"fyne.io/fyne/v2/theme"
	"fyne.io/fyne/v2/widget"

	"tiramisu/internal/app"
)

// sessionOf returns the id of the session a terminal pane is in, or "". Safe
// from any goroutine.
func (u *UI) sessionOf(owner string) string {
	u.mu.Lock()
	defer u.mu.Unlock()
	for _, v := range u.views {
		for _, t := range v.tabs {
			if t.State.ID == paneTab(owner) && v.session != nil {
				return v.session.ID
			}
		}
	}
	return ""
}

// showSecrets lets the user manage a session's logins and keys. Stored values
// are never shown.
func (u *UI) showSecrets(id, name string) {
	// The keyring may have to ask the user to unlock it.
	go func() {
		list, err := u.app.SessionSecrets(id)
		u.do(func() {
			if err != nil {
				dialog.ShowError(err, u.win)
				return
			}
			u.secretsDialog(id, name, list)
		})
	}()
}

func (u *UI) secretsDialog(id, name string, list []app.SessionSecret) {
	rows := container.NewVBox()
	var rebuild func()
	// save stores a changed list, then shows it.
	save := func(changed []app.SessionSecret, done func()) {
		go func() {
			err := u.app.SetSessionSecrets(id, changed)
			fresh, _ := u.app.SessionSecrets(id)
			u.do(func() {
				if err != nil {
					dialog.ShowError(err, u.win)
					return
				}
				list = fresh
				rebuild()
				if done != nil {
					done()
				}
			})
		}()
	}
	rebuild = func() {
		rows.RemoveAll()
		if len(list) == 0 {
			empty := widget.NewLabel("Nothing stored yet.")
			rows.Add(empty)
		}
		for i, s := range list {
			edit := widget.NewButtonWithIcon("", theme.DocumentCreateIcon(), func() {
				u.secretForm(s, func(changed app.SessionSecret, done func()) {
					next := slices.Clone(list)
					next[i] = changed
					save(next, done)
				})
			})
			del := widget.NewButtonWithIcon("", theme.DeleteIcon(), func() {
				dialog.NewConfirm("Delete secret", "Delete \""+s.Name+"\"?", func(ok bool) {
					if ok {
						save(slices.Delete(slices.Clone(list), i, i+1), nil)
					}
				}, u.win).Show()
			})
			edit.Importance, del.Importance = widget.LowImportance, widget.LowImportance
			title := widget.NewLabel(s.Name)
			title.TextStyle.Bold = true
			title.Truncation = fyne.TextTruncateEllipsis
			about := widget.NewLabel(describeSecret(s))
			about.Truncation = fyne.TextTruncateEllipsis
			buttons := container.NewHBox(edit, del)
			rows.Add(container.New(layout.NewBorderLayout(nil, nil, nil, buttons), buttons, container.NewGridWithColumns(2, title, about)))
		}
		rows.Refresh()
	}
	rebuild()

	add := widget.NewButtonWithIcon("Add…", theme.ContentAddIcon(), func() {
		u.secretForm(app.SessionSecret{Login: true}, func(s app.SessionSecret, done func()) {
			save(append(slices.Clone(list), s), done)
		})
	})
	intro := widget.NewLabel("Claude knows these by name and can have Tiramisu type them into the app on the stage. It doesn't see the values, except of those you pass to the terminals. They are kept in your system keyring.")
	intro.Wrapping = fyne.TextWrapWord
	d := dialog.NewCustom("Secrets of "+name, "Close",
		container.NewBorder(intro, container.NewHBox(add), nil, nil, container.NewVScroll(rows)), u.win)
	d.Resize(fyne.NewSize(620, 420))
	d.Show()
}

func describeSecret(s app.SessionSecret) string {
	about := "Key"
	if s.Login {
		about = s.Username
	}
	if s.Site != "" {
		about += "  ·  " + s.Site
	}
	switch s.EnvTo {
	case app.SecretEnvStage:
		about += "  ·  $" + s.Env + " on the stage"
	case app.SecretEnvTerminal:
		about += "  ·  $" + s.Env + " in terminals"
	}
	return about
}

var (
	secretKinds = []string{"Login", "Key or token"}
	secretEnvs  = []string{"No", "To the app on the stage", "To the app and the terminals"}
	secretEnvTo = []app.SecretEnv{app.SecretEnvNone, app.SecretEnvStage, app.SecretEnvTerminal}
)

// secretForm edits a secret, or a new one if it has no name yet. It stays open
// until save calls done.
func (u *UI) secretForm(s app.SessionSecret, save func(s app.SessionSecret, done func())) {
	name, username, site, env := widget.NewEntry(), widget.NewEntry(), widget.NewEntry(), widget.NewEntry()
	name.SetText(s.Name)
	name.SetPlaceHolder("staging-login")
	username.SetText(s.Username)
	site.SetText(s.Site)
	site.SetPlaceHolder("staging.example.com; empty: only localhost")
	env.SetText(s.Env)
	env.SetPlaceHolder("API_KEY")
	value := widget.NewPasswordEntry()
	if s.Value != "" {
		value.SetPlaceHolder("unchanged")
	}

	note := widget.NewLabel("")
	note.Wrapping = fyne.TextWrapWord
	note.Importance = widget.WarningImportance
	userItem := widget.NewFormItem("Username", username)
	envItem := widget.NewFormItem("Variable", env)
	kind := widget.NewSelect(secretKinds, nil)
	envTo := widget.NewSelect(secretEnvs, nil)
	form := container.NewStack()
	layoutForm := func() {
		items := []*widget.FormItem{widget.NewFormItem("Kind", kind), widget.NewFormItem("Name", name)}
		if kind.SelectedIndex() == 0 {
			items = append(items, userItem, widget.NewFormItem("Password", value))
		} else {
			items = append(items, widget.NewFormItem("Value", value))
		}
		items = append(items, widget.NewFormItem("Website", site), widget.NewFormItem("Pass as variable", envTo))
		note.SetText("")
		if i := envTo.SelectedIndex(); i > 0 {
			items = append(items, envItem)
			note.SetText("Programs on the stage can read it, and could print it. Tiramisu hides it from what Claude reads there where it can.")
			if i == 2 {
				note.SetText("Claude can read this one: it runs in the terminal. Applies to terminals you open from now on.")
			}
		}
		// A Form can't have rows replaced, only added.
		form.Objects = []fyne.CanvasObject{widget.NewForm(items...)}
		form.Refresh()
	}
	kind.OnChanged = func(string) { layoutForm() }
	envTo.OnChanged = func(string) { layoutForm() }
	if s.Login {
		kind.SetSelectedIndex(0)
	} else {
		kind.SetSelectedIndex(1)
	}
	envTo.SetSelectedIndex(max(0, slices.Index(secretEnvTo, s.EnvTo)))

	title := "Add a secret"
	if s.Name != "" {
		title = fmt.Sprintf("Edit %s", s.Name)
	}
	var d *dialog.CustomDialog
	ok := widget.NewButton("Save", func() {
		out := s
		out.Login = kind.SelectedIndex() == 0
		out.Name, out.Username, out.Site, out.Env = name.Text, username.Text, site.Text, env.Text
		out.EnvTo = secretEnvTo[max(0, envTo.SelectedIndex())]
		if value.Text != "" {
			out.Value = value.Text
		}
		save(out, func() { d.Hide() })
	})
	ok.Importance = widget.HighImportance
	d = dialog.NewCustomWithoutButtons(title, container.NewVBox(form, note), u.win)
	d.SetButtons([]fyne.CanvasObject{widget.NewButton("Cancel", func() { d.Hide() }), ok})
	d.Resize(fyne.NewSize(540, 380))
	d.Show()
}
