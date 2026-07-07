package ui

import (
	"image/color"
	"strings"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/canvas"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/widget"
)

// msgView renders one ChatMessage as a tinted card with a colored speaker
// accent bar and a bold header, so who-said-what is obvious at a glance. The
// body updates in place while streaming (cheap plain-text label) and swaps to
// formatted markdown once the message finishes — the strategy Spike B validated.
type msgView struct {
	msg   *ChatMessage
	label string

	root *fyne.Container
	body *fyne.Container
}

func newMsgView(m *ChatMessage, assistantLabel string) *msgView {
	v := &msgView{msg: m, label: assistantLabel}
	v.body = container.NewVBox()

	header := widget.NewLabelWithStyle(roleName(m, assistantLabel), fyne.TextAlignLeading, fyne.TextStyle{Bold: true})
	header.Importance = roleImportance(m.Role)
	inner := container.NewPadded(container.NewVBox(header, v.body))

	accent := canvas.NewRectangle(roleAccent(m.Role))
	bg := canvas.NewRectangle(roleTint(m.Role))
	bg.CornerRadius = 6

	card := container.NewStack(bg, container.NewBorder(nil, nil, fixedWidth(3, accent), nil, inner))
	v.root = container.NewPadded(card)
	v.update()
	return v
}

func (v *msgView) object() fyne.CanvasObject { return v.root }

// update re-renders the body from the current message state. All text widgets
// are selectable (drag to select, Ctrl+C to copy). Fyne's markdown widget
// (RichText) isn't selectable, so prose renders as selectable labels and fenced
// code blocks render as boxed, selectable monospace.
func (v *msgView) update() {
	m := v.msg
	v.body.RemoveAll()

	if m.Reasoning != "" {
		v.body.Add(newCollapsible("Reasoning", codeBlock(m.Reasoning), false))
	}

	switch {
	case m.Role == "system":
		lbl := selectableLabel(m.Content, false)
		lbl.TextStyle = fyne.TextStyle{Italic: true}
		v.body.Add(lbl)
	case m.IsStreaming:
		// Cheap single selectable label while streaming (no per-tick block split).
		v.body.Add(selectableLabel(m.Content, false))
	case m.Content != "":
		for _, blk := range splitMarkdownBlocks(m.Content) {
			if blk.code {
				v.body.Add(codeBlock(blk.text))
			} else if strings.TrimSpace(blk.text) != "" {
				v.body.Add(selectableLabel(blk.text, false))
			}
		}
	}

	for i := range m.Tools {
		v.body.Add(newToolBlock(&m.Tools[i]))
	}
	v.body.Refresh()
}

// selectableLabel is a copy-enabled text label; monospace variants disable word
// wrap and go in a horizontal scroller via codeBlock.
func selectableLabel(text string, mono bool) *widget.Label {
	l := widget.NewLabel(text)
	l.Selectable = true
	l.Wrapping = fyne.TextWrapWord
	if mono {
		l.TextStyle = fyne.TextStyle{Monospace: true}
		l.Wrapping = fyne.TextWrapOff
	}
	return l
}

// mdBlock is one chunk of a message split on fenced code boundaries.
type mdBlock struct {
	text string
	code bool
}

// splitMarkdownBlocks alternates prose and ``` fenced-code sections so code can
// be rendered distinctly while everything stays selectable.
func splitMarkdownBlocks(s string) []mdBlock {
	var blocks []mdBlock
	var buf []string
	inCode := false
	flush := func(code bool) {
		if len(buf) == 0 {
			return
		}
		blocks = append(blocks, mdBlock{text: strings.Join(buf, "\n"), code: code})
		buf = nil
	}
	for _, line := range strings.Split(s, "\n") {
		if strings.HasPrefix(strings.TrimSpace(line), "```") {
			flush(inCode)
			inCode = !inCode
			continue // drop the fence line (and its language tag) itself
		}
		buf = append(buf, line)
	}
	flush(inCode)
	return blocks
}

// newToolBlock renders a collapsible tool-use with its input and output.
func newToolBlock(t *ToolUse) fyne.CanvasObject {
	inner := container.NewVBox()
	if t.Input != "" {
		inner.Add(codeBlock(t.Input))
	}
	if t.HasOut {
		out := t.Output
		if len(out) > 4000 {
			out = out[:4000] + "\n…(truncated)"
		}
		inner.Add(widget.NewSeparator())
		inner.Add(codeBlock(out))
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

// monospace is a selectable, non-wrapping monospace text block in a scroller.
func monospace(text string) fyne.CanvasObject {
	return container.NewHScroll(selectableLabel(text, true))
}

// codeBlock is monospace on a tinted rounded card — for code and tool I/O.
func codeBlock(text string) fyne.CanvasObject {
	bg := canvas.NewRectangle(color.NRGBA{R: 0, G: 0, B: 0, A: 0x33})
	bg.CornerRadius = 4
	return container.NewStack(bg, container.NewPadded(monospace(strings.TrimRight(text, "\n"))))
}

// roleName is the speaker label: "You" for the user, the model name for the
// assistant, "System" for notices.
func roleName(m *ChatMessage, assistantLabel string) string {
	switch m.Role {
	case "user":
		return "You"
	case "assistant":
		return assistantLabel
	default:
		return "System"
	}
}

func roleImportance(role string) widget.Importance {
	switch role {
	case "assistant":
		return widget.HighImportance
	case "user":
		return widget.SuccessImportance
	default:
		return widget.WarningImportance
	}
}

// roleAccent is the solid color of the left speaker bar.
func roleAccent(role string) color.Color {
	switch role {
	case "user":
		return color.NRGBA{R: 0x4d, G: 0x9d, B: 0xe0, A: 0xff} // blue
	case "assistant":
		return color.NRGBA{R: 0x8b, G: 0x5c, B: 0xf6, A: 0xff} // violet
	default:
		return color.NRGBA{R: 0xf5, G: 0xa6, B: 0x23, A: 0xff} // amber
	}
}

// roleTint is the faint card background behind a message.
func roleTint(role string) color.Color {
	switch role {
	case "user":
		return color.NRGBA{R: 0x4d, G: 0x9d, B: 0xe0, A: 0x1a}
	case "assistant":
		return color.NRGBA{R: 0x8b, G: 0x5c, B: 0xf6, A: 0x14}
	default:
		return color.NRGBA{R: 0x80, G: 0x80, B: 0x80, A: 0x14}
	}
}

func titleCase(s string) string {
	if s == "" {
		return s
	}
	return strings.ToUpper(s[:1]) + s[1:]
}

// fixedWidthLayout stretches its child to full height at a fixed width — used
// for the thin speaker accent bar (canvas.Rectangle has no minimum size).
type fixedWidthLayout struct{ w float32 }

func (f fixedWidthLayout) MinSize([]fyne.CanvasObject) fyne.Size { return fyne.NewSize(f.w, 0) }
func (f fixedWidthLayout) Layout(objs []fyne.CanvasObject, size fyne.Size) {
	for _, o := range objs {
		o.Resize(fyne.NewSize(f.w, size.Height))
		o.Move(fyne.NewPos(0, 0))
	}
}

func fixedWidth(w float32, o fyne.CanvasObject) *fyne.Container {
	return container.New(fixedWidthLayout{w: w}, o)
}
