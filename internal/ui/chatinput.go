package ui

import (
	"strings"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/theme"
	"fyne.io/fyne/v2/widget"
)

// chatEntry is a multiline entry where Enter submits and Shift+Enter inserts a
// newline (the chat convention). Ctrl+V additionally checks the clipboard for
// an image and stages it, since Fyne's clipboard only carries text.
type chatEntry struct {
	widget.Entry
	onSend       func()
	onPasteImage func()
	shift        bool
}

func newChatEntry(onSend, onPasteImage func()) *chatEntry {
	e := &chatEntry{onSend: onSend, onPasteImage: onPasteImage}
	e.MultiLine = true
	e.Wrapping = fyne.TextWrapWord
	e.SetPlaceHolder("Message… (Enter to send, Shift+Enter for newline, / for commands, Ctrl+V to paste an image)")
	e.ExtendBaseWidget(e)
	return e
}

// TypedShortcut intercepts paste to also stage a clipboard image (if any),
// then falls through to the normal text paste.
func (e *chatEntry) TypedShortcut(s fyne.Shortcut) {
	if _, ok := s.(*fyne.ShortcutPaste); ok && e.onPasteImage != nil {
		e.onPasteImage()
	}
	e.Entry.TypedShortcut(s)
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

// chatInputCallbacks wires the input widget to the panel's actions.
type chatInputCallbacks struct {
	submit     func(text string)
	command    func(action string)
	attach     func() // attach button (announces if no image found)
	pasteImage func() // Ctrl+V (silent if no image found)
}

// chatInput is the entry + send button + slash-command autocomplete popup.
type chatInput struct {
	ui    *UI
	entry *chatEntry
	root  *fyne.Container
	cb    chatInputCallbacks
	popup *widget.PopUpMenu
	chip  *widget.Label
}

func newChatInput(u *UI, cb chatInputCallbacks) *chatInput {
	ci := &chatInput{ui: u, cb: cb}
	ci.entry = newChatEntry(ci.submit, cb.pasteImage)
	ci.entry.OnChanged = ci.onChanged
	ci.chip = widget.NewLabel("")

	send := widget.NewButtonWithIcon("", theme.MailSendIcon(), ci.submit)
	send.Importance = widget.HighImportance
	attach := widget.NewButtonWithIcon("", theme.ContentAddIcon(), func() {
		if ci.cb.attach != nil {
			ci.cb.attach()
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
				ci.cb.command(cmd.Action)
				return
			}
		}
		// Unknown slash: fall through and send as a normal message.
	}
	ci.cb.submit(text)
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
			ci.cb.command(cmd.Action)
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
