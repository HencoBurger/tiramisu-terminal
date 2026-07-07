package ui

import (
	"strings"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/theme"
	"fyne.io/fyne/v2/widget"
)

// chatEntry is a multiline entry where Enter submits and Shift+Enter inserts a
// newline (the chat convention).
type chatEntry struct {
	widget.Entry
	onSend func()
	shift  bool
}

func newChatEntry(onSend func()) *chatEntry {
	e := &chatEntry{onSend: onSend}
	e.MultiLine = true
	e.Wrapping = fyne.TextWrapWord
	e.SetPlaceHolder("Message… (Enter to send, Shift+Enter for newline, / for commands)")
	e.ExtendBaseWidget(e)
	return e
}

func (e *chatEntry) TypedKey(k *fyne.KeyEvent) {
	if k.Name == fyne.KeyReturn || k.Name == fyne.KeyEnter {
		if e.shift {
			e.Entry.TypedKey(k)
		} else {
			e.onSend()
		}
		return
	}
	e.Entry.TypedKey(k)
}

func (e *chatEntry) KeyDown(k *fyne.KeyEvent) {
	if k.Name == "LeftShift" || k.Name == "RightShift" {
		e.shift = true
	}
	e.Entry.KeyDown(k)
}

func (e *chatEntry) KeyUp(k *fyne.KeyEvent) {
	if k.Name == "LeftShift" || k.Name == "RightShift" {
		e.shift = false
	}
	e.Entry.KeyUp(k)
}

// chatInput is the entry + send button + slash-command autocomplete popup.
type chatInput struct {
	ui       *UI
	entry    *chatEntry
	root     *fyne.Container
	onSubmit func(text string)
	onCmd    func(action string)
	onAttach func()
	popup    *widget.PopUpMenu
	chip     *widget.Label
}

func newChatInput(u *UI, onSubmit func(text string), onCmd func(action string), onAttach func()) *chatInput {
	ci := &chatInput{ui: u, onSubmit: onSubmit, onCmd: onCmd, onAttach: onAttach}
	ci.entry = newChatEntry(ci.submit)
	ci.entry.OnChanged = ci.onChanged
	ci.chip = widget.NewLabel("")

	send := widget.NewButtonWithIcon("", theme.MailSendIcon(), ci.submit)
	send.Importance = widget.HighImportance
	attach := widget.NewButtonWithIcon("", theme.ContentAddIcon(), func() {
		if ci.onAttach != nil {
			ci.onAttach()
		}
	})
	attach.Importance = widget.LowImportance
	row := container.NewBorder(nil, nil, attach, send, ci.entry)
	ci.root = container.NewVBox(ci.chip, row)
	return ci
}

// setAttachmentCount updates the attached-image chip.
func (ci *chatInput) setAttachmentCount(n int) {
	if n == 0 {
		ci.chip.SetText("")
	} else {
		ci.chip.SetText("📎 " + itoa(n) + " image(s) attached")
	}
}

func (ci *chatInput) object() fyne.CanvasObject { return ci.root }
func (ci *chatInput) focusEntry()               { ci.ui.win.Canvas().Focus(ci.entry) }

func (ci *chatInput) submit() {
	text := strings.TrimSpace(ci.entry.Text)
	ci.hidePopup()
	if text == "" {
		return
	}
	ci.entry.SetText("")
	if strings.HasPrefix(text, "/") {
		word := text
		if sp := strings.IndexAny(text, " \n"); sp > 0 {
			word = text[:sp]
		}
		for _, cmd := range slashCommands {
			if cmd.Name == word {
				ci.onCmd(cmd.Action)
				return
			}
		}
		// Unknown slash: fall through and send as a normal message.
	}
	ci.onSubmit(text)
}

// onChanged shows a command autocomplete popup while the text is a bare "/word".
func (ci *chatInput) onChanged(text string) {
	if !strings.HasPrefix(text, "/") || strings.ContainsAny(text, " \n") {
		ci.hidePopup()
		return
	}
	matches := matchingCommands(text)
	if len(matches) == 0 {
		ci.hidePopup()
		return
	}
	items := make([]*fyne.MenuItem, 0, len(matches))
	for _, m := range matches {
		cmd := m
		items = append(items, fyne.NewMenuItem(cmd.Name+" — "+cmd.Description, func() {
			ci.entry.SetText("")
			ci.hidePopup()
			ci.onCmd(cmd.Action)
		}))
	}
	ci.hidePopup()
	pos := fyne.CurrentApp().Driver().AbsolutePositionForObject(ci.entry)
	ci.popup = widget.NewPopUpMenu(fyne.NewMenu("", items...), ci.ui.win.Canvas())
	ci.popup.ShowAtPosition(fyne.NewPos(pos.X, pos.Y-float32(len(items))*30-8))
}

func (ci *chatInput) hidePopup() {
	if ci.popup != nil {
		ci.popup.Hide()
		ci.popup = nil
	}
}
