package ui

import (
	"strings"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/canvas"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/theme"
	"fyne.io/fyne/v2/widget"

	"tiramisu/internal/app"
)

// chatEntry is a multiline entry where Enter submits and Shift+Enter inserts a
// newline (the chat convention). Ctrl+V additionally checks the clipboard for
// an image and stages it, since Fyne's clipboard only carries text. Up/Down at
// the text's edge recall past prompts (onHistory).
type chatEntry struct {
	widget.Entry
	onSend       func()
	onPasteImage func()
	onHistory    func(up bool) (string, bool)
	shift        bool
}

func newChatEntry(onSend, onPasteImage func()) *chatEntry {
	e := &chatEntry{onSend: onSend, onPasteImage: onPasteImage}
	e.MultiLine = true
	e.Wrapping = fyne.TextWrapWord
	e.SetPlaceHolder("Message… (Enter to send, Shift+Enter for newline, Up/Down for history, / for commands, Ctrl+V to paste an image)")
	e.ExtendBaseWidget(e)
	return e
}

// recallHistory handles Up/Down prompt recall. Only triggers at the text's
// vertical edge (first row going up, last row going down) so cursor movement
// inside a multiline draft still works.
func (e *chatEntry) recallHistory(up bool) bool {
	if e.onHistory == nil {
		return false
	}
	if up && e.CursorRow != 0 {
		return false
	}
	if !up && e.CursorRow < strings.Count(e.Text, "\n") {
		return false
	}
	text, ok := e.onHistory(up)
	if !ok {
		return false
	}
	e.SetText(text)
	// Cursor to the end of the recalled text.
	lines := strings.Split(text, "\n")
	e.CursorRow = len(lines) - 1
	e.CursorColumn = len([]rune(lines[len(lines)-1]))
	e.Refresh()
	return true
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
	switch k.Name {
	case fyne.KeyReturn, fyne.KeyEnter:
		if e.shift {
			e.Entry.TypedKey(k)
		} else {
			e.onSend()
		}
		return
	case fyne.KeyUp:
		if e.recallHistory(true) {
			return
		}
	case fyne.KeyDown:
		if e.recallHistory(false) {
			return
		}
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
	entered    func(text string) // for the history; may be nil
	attach     func()            // attach button (announces if no image found)
	pasteImage func()            // Ctrl+V (silent if no image found)
	stop       func()            // cancel the in-flight run (send button while busy)
	skills     func() []app.Skill
}

// chatInput is the entry + send button + slash-command autocomplete popup.
type chatInput struct {
	ui    *UI
	entry *chatEntry
	root  *fyne.Container
	cb    chatInputCallbacks
	popup *widget.PopUpMenu
	chip  *fyne.Container // staged-attachment thumbnail strip
	send  *widget.Button
	busy  bool // send button is in stop mode

	// Prompt history for ↑/↓ recall. histIdx == len(history) means "live":
	// the user is editing draft, not a recalled prompt.
	history    []string
	histIdx    int
	draft      string
	navigating bool // SetText from recall in progress; don't reset histIdx
}

func newChatInput(u *UI, cb chatInputCallbacks) *chatInput {
	ci := &chatInput{ui: u, cb: cb}
	ci.entry = newChatEntry(ci.submit, cb.pasteImage)
	ci.entry.OnChanged = ci.onChanged
	ci.entry.onHistory = ci.navigateHistory
	ci.chip = container.NewHBox()

	ci.send = widget.NewButtonWithIcon("", theme.MailSendIcon(), func() {
		if ci.busy && ci.cb.stop != nil {
			ci.cb.stop()
			return
		}
		ci.submit()
	})
	ci.send.Importance = widget.HighImportance
	send := ci.send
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

// seedHistory preloads past prompts (restored conversation) for ↑ recall.
func (ci *chatInput) seedHistory(prompts []string) {
	ci.history = append(ci.history, prompts...)
	ci.histIdx = len(ci.history)
}

// rememberPrompt appends a submitted prompt (consecutive duplicates skipped).
func (ci *chatInput) rememberPrompt(text string) {
	if n := len(ci.history); n > 0 && ci.history[n-1] == text {
		ci.histIdx = len(ci.history)
		return
	}
	ci.history = append(ci.history, text)
	ci.histIdx = len(ci.history)
}

// navigateHistory implements ↑/↓ recall, keeping the in-progress draft.
func (ci *chatInput) navigateHistory(up bool) (string, bool) {
	if up {
		if ci.histIdx == 0 || len(ci.history) == 0 {
			return "", false
		}
		if ci.histIdx == len(ci.history) {
			ci.draft = ci.entry.Text
		}
		ci.histIdx--
	} else {
		if ci.histIdx >= len(ci.history) {
			return "", false
		}
		ci.histIdx++
		if ci.histIdx == len(ci.history) {
			ci.navigating = true
			defer func() { ci.navigating = false }()
			return ci.draft, true
		}
	}
	ci.navigating = true
	defer func() { ci.navigating = false }()
	return ci.history[ci.histIdx], true
}

// setBusy switches the send button between send and stop modes. UI goroutine.
// Enter still submits while busy (messages queue); only the button converts.
func (ci *chatInput) setBusy(busy bool) {
	if ci.busy == busy {
		return
	}
	ci.busy = busy
	if busy {
		ci.send.SetIcon(theme.MediaStopIcon())
		ci.send.Importance = widget.DangerImportance
	} else {
		ci.send.SetIcon(theme.MailSendIcon())
		ci.send.Importance = widget.HighImportance
	}
	ci.send.Refresh()
}

// setAttachments renders the staged images as thumbnails, each with a remove
// button. Empty list clears the strip.
func (ci *chatInput) setAttachments(images []string, onRemove func(int)) {
	ci.chip.RemoveAll()
	for i, ref := range images {
		idx := i
		item := container.NewHBox()
		if img := imageFromRef(ref); img != nil {
			if im, ok := img.(*canvas.Image); ok {
				im.SetMinSize(fyne.NewSize(56, 40))
			}
			item.Add(img)
		} else {
			item.Add(widget.NewLabel("📎 image " + itoa(idx+1)))
		}
		x := widget.NewButtonWithIcon("", theme.CancelIcon(), func() { onRemove(idx) })
		x.Importance = widget.LowImportance
		item.Add(x)
		ci.chip.Add(item)
	}
	ci.chip.Refresh()
}

func (ci *chatInput) object() fyne.CanvasObject { return ci.root }
func (ci *chatInput) focusEntry()               { ci.ui.win.Canvas().Focus(ci.entry) }

func (ci *chatInput) submit() {
	text := strings.TrimSpace(ci.entry.Text)
	ci.hidePopup()
	if text == "" {
		return
	}
	ci.rememberPrompt(text)
	if ci.cb.entered != nil {
		ci.cb.entered(text)
	}
	ci.draft = ""
	ci.entry.SetText("")
	if strings.HasPrefix(text, "/") {
		word := text
		rest := ""
		if sp := strings.IndexAny(text, " \n"); sp > 0 {
			word = text[:sp]
			rest = strings.TrimSpace(text[sp:])
		}
		for _, cmd := range slashCommands {
			if cmd.Name == word {
				ci.cb.command(cmd.Action)
				return
			}
		}
		// Skill invocation: /<skill-name> [request] injects the skill's
		// instructions plus the trailing request as the message.
		if ci.cb.skills != nil {
			name := strings.TrimPrefix(word, "/")
			for _, s := range ci.cb.skills() {
				if s.Name == name {
					msg := "[Skill: " + s.Name + "]\n" + s.Content
					if rest != "" {
						msg += "\n\nRequest: " + rest
					}
					ci.cb.submit(msg)
					return
				}
			}
		}
		// Unknown slash: fall through and send as a normal message.
	}
	ci.cb.submit(text)
}

// onChanged shows a command autocomplete popup while the text is a bare "/word".
// User edits (not history recall) drop back to the live draft position.
func (ci *chatInput) onChanged(text string) {
	if !ci.navigating {
		ci.histIdx = len(ci.history)
	}
	if !strings.HasPrefix(text, "/") || strings.ContainsAny(text, " \n") {
		ci.hidePopup()
		return
	}
	matches := matchingCommands(text)
	items := make([]*fyne.MenuItem, 0, len(matches))
	for _, m := range matches {
		cmd := m
		items = append(items, fyne.NewMenuItem(cmd.Name+" — "+cmd.Description, func() {
			ci.entry.SetText("")
			ci.hidePopup()
			ci.cb.command(cmd.Action)
		}))
	}
	// Skills complete like commands; picking one pre-fills "/name " so a
	// request can be typed after it before sending.
	if ci.cb.skills != nil {
		prefix := strings.ToLower(text)
		for _, s := range ci.cb.skills() {
			sk := s
			if strings.HasPrefix("/"+strings.ToLower(sk.Name), prefix) {
				items = append(items, fyne.NewMenuItem("/"+sk.Name+" — "+sk.Description+" (skill)", func() {
					ci.hidePopup()
					ci.entry.SetText("/" + sk.Name + " ")
					ci.entry.CursorColumn = len(ci.entry.Text)
					ci.entry.Refresh()
				}))
			}
		}
	}
	if len(items) == 0 {
		ci.hidePopup()
		return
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
