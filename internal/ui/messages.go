package ui

import (
	"strings"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/widget"
)

// msgView renders one ChatMessage. It updates in place while streaming (cheap
// plain-text label) and swaps to formatted markdown once the message finishes —
// the rendering strategy Spike B validated.
type msgView struct {
	msg   *ChatMessage
	label string

	root *fyne.Container
	body *fyne.Container
}

func newMsgView(m *ChatMessage, assistantLabel string) *msgView {
	v := &msgView{msg: m, label: assistantLabel}
	v.body = container.NewVBox()
	name := m.Role
	if m.Role == "assistant" {
		name = assistantLabel
	}
	header := widget.NewLabelWithStyle(titleCase(name), fyne.TextAlignLeading, fyne.TextStyle{Bold: true})
	header.Importance = roleImportance(m.Role)
	v.root = container.NewVBox(header, v.body)
	v.update()
	return v
}

func (v *msgView) object() fyne.CanvasObject { return v.root }

// update re-renders the body from the current message state.
func (v *msgView) update() {
	m := v.msg
	v.body.RemoveAll()

	if m.Reasoning != "" {
		v.body.Add(newCollapsible("Reasoning", monospace(m.Reasoning), false))
	}

	switch {
	case m.Role == "system":
		lbl := widget.NewLabel(m.Content)
		lbl.Wrapping = fyne.TextWrapWord
		lbl.TextStyle = fyne.TextStyle{Italic: true}
		v.body.Add(lbl)
	case m.IsStreaming:
		// Cheap plain-text while streaming (no markdown reparse per tick).
		lbl := widget.NewLabel(m.Content)
		lbl.Wrapping = fyne.TextWrapWord
		v.body.Add(lbl)
	case m.Content != "":
		rich := widget.NewRichTextFromMarkdown(m.Content)
		rich.Wrapping = fyne.TextWrapWord
		v.body.Add(rich)
	}

	for i := range m.Tools {
		v.body.Add(newToolBlock(&m.Tools[i]))
	}
	v.body.Refresh()
}

// newToolBlock renders a collapsible tool-use with its input and output.
func newToolBlock(t *ToolUse) fyne.CanvasObject {
	inner := container.NewVBox()
	if t.Input != "" {
		inner.Add(monospace(t.Input))
	}
	if t.HasOut {
		out := t.Output
		if len(out) > 4000 {
			out = out[:4000] + "\n…(truncated)"
		}
		inner.Add(widget.NewSeparator())
		inner.Add(monospace(out))
	} else {
		inner.Add(widget.NewLabelWithStyle("running…", fyne.TextAlignLeading, fyne.TextStyle{Italic: true}))
	}
	return newCollapsible("🔧 "+t.Name, inner, false)
}

// newCollapsible wraps content behind an expandable header.
func newCollapsible(title string, content fyne.CanvasObject, open bool) fyne.CanvasObject {
	item := widget.NewAccordionItem(title, content)
	item.Open = open
	return widget.NewAccordion(item)
}

func monospace(text string) fyne.CanvasObject {
	tg := widget.NewTextGridFromString(text)
	tg.ShowLineNumbers = false
	return container.NewHScroll(tg)
}

func titleCase(s string) string {
	if s == "" {
		return s
	}
	return strings.ToUpper(s[:1]) + s[1:]
}

func roleImportance(role string) widget.Importance {
	switch role {
	case "assistant":
		return widget.HighImportance
	case "system":
		return widget.WarningImportance
	default:
		return widget.MediumImportance
	}
}
