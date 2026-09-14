package ui

import (
	"encoding/base64"
	"image/color"
	"os/exec"
	"strings"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/canvas"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/theme"
	"fyne.io/fyne/v2/widget"
)

// openExternally hands a file to the desktop's default application.
func openExternally(path string) {
	_ = exec.Command("xdg-open", path).Start()
}

// msgView renders one ChatMessage as a tinted card with a colored speaker
// accent bar and a bold header, so who-said-what is obvious at a glance. The
// body updates in place while streaming (cheap plain-text label) and swaps to
// formatted markdown once the message finishes — the strategy Spike B validated.
type msgView struct {
	msg   *ChatMessage
	label string

	root  *fyne.Container
	body  *fyne.Container
	plain bool // render prose as selectable plain text instead of RichText
}

func newMsgView(m *ChatMessage, assistantLabel string, plainDefault bool) *msgView {
	v := &msgView{msg: m, label: assistantLabel, plain: plainDefault}
	v.body = container.NewVBox()

	header := widget.NewLabelWithStyle(roleName(m, assistantLabel), fyne.TextAlignLeading, fyne.TextStyle{Bold: true})
	header.Importance = roleImportance(m.Role)
	// Formatted markdown (RichText) is not selectable, so every card carries a
	// copy-message button plus a select-text toggle that re-renders the prose
	// as selectable plain text (drag to select a word, Ctrl+C).
	copyBtn := widget.NewButtonWithIcon("", theme.ContentCopyIcon(), func() {
		fyne.CurrentApp().Clipboard().SetContent(v.msg.Content)
	})
	copyBtn.Importance = widget.LowImportance
	var selBtn *widget.Button
	styleBtn := func() {
		if v.plain {
			selBtn.Importance = widget.HighImportance
		} else {
			selBtn.Importance = widget.LowImportance
		}
		selBtn.Refresh()
	}
	selBtn = widget.NewButtonWithIcon("", theme.DocumentIcon(), func() {
		v.plain = !v.plain
		// Persist onto the message so the choice survives window rebuilds.
		v.msg.Plain = v.plain
		v.msg.PlainSet = true
		styleBtn()
		v.update()
	})
	styleBtn()
	headerRow := container.NewBorder(nil, nil, header, container.NewHBox(selBtn, copyBtn))
	inner := container.NewPadded(container.NewVBox(headerRow, v.body))

	accent := canvas.NewRectangle(roleAccent(m.Role))
	bg := canvas.NewRectangle(roleTint(m.Role))
	bg.CornerRadius = 6

	card := container.NewStack(bg, container.NewBorder(nil, nil, fixedWidth(3, accent), nil, inner))
	v.root = container.NewPadded(card)
	v.update()
	return v
}

func (v *msgView) object() fyne.CanvasObject { return v.root }

// update re-renders the body from the current message state. Assistant prose
// renders as formatted markdown once the message finishes (plain label while
// streaming — no per-tick block split); fenced code stays in boxed, selectable
// monospace, and user text stays a selectable label so pasted content is never
// re-formatted. RichText isn't selectable — the header copy button covers that.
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
		v.body.Add(selectableLabel(m.Content, false))
	case m.Content != "":
		for _, blk := range splitMarkdownBlocks(m.Content) {
			switch {
			case blk.code:
				v.body.Add(codeBlock(blk.text))
			case strings.TrimSpace(blk.text) == "":
			case m.Role == "assistant" && !v.plain && blk.table:
				v.body.Add(mdTable(blk.text))
			case m.Role == "assistant" && !v.plain:
				v.body.Add(mdRichText(blk.text))
			default:
				v.body.Add(selectableLabel(blk.text, false))
			}
		}
	}

	for _, ref := range m.Images {
		if img := imageFromRef(ref); img != nil {
			v.body.Add(img)
		}
	}
	for _, path := range m.Videos {
		v.body.Add(videoRow(path))
	}

	for i := range m.Tools {
		v.body.Add(newToolBlock(&m.Tools[i]))
	}
	v.body.Refresh()
}

// videoRow renders a generated video as a play button (Fyne has no inline
// video playback; this opens the system player) plus the file name.
func videoRow(path string) fyne.CanvasObject {
	btn := widget.NewButtonWithIcon("Play "+baseName(path), theme.MediaPlayIcon(), func() {
		openExternally(path)
	})
	return container.NewHBox(btn)
}

// imageFromRef renders an image reference — a data URL (user attachments) or
// a file path (generated images) — as an inline thumbnail.
func imageFromRef(ref string) fyne.CanvasObject {
	var img *canvas.Image
	if rest, ok := strings.CutPrefix(ref, "data:"); ok {
		_, b64, ok := strings.Cut(rest, ",")
		if !ok {
			return nil
		}
		raw, err := base64.StdEncoding.DecodeString(b64)
		if err != nil {
			return nil
		}
		img = canvas.NewImageFromResource(fyne.NewStaticResource("attachment", raw))
	} else {
		img = canvas.NewImageFromFile(ref)
	}
	img.FillMode = canvas.ImageFillContain
	img.SetMinSize(fyne.NewSize(280, 260))
	return img
}

// mdDocument renders a whole markdown document as a column of blocks: prose
// through Fyne's markdown widget, fenced code on monospace cards, pipe tables
// as grids. Fyne's widget alone merges table rows into one paragraph and
// draws code with no box, so the split matters. Shared by the editor's
// markdown preview; chat messages do the same split per role in msgView.
func mdDocument(md string) *fyne.Container {
	box := container.NewVBox()
	for _, blk := range splitMarkdownBlocks(md) {
		switch {
		case blk.code:
			box.Add(codeBlock(blk.text))
		case strings.TrimSpace(blk.text) == "":
		case blk.table:
			box.Add(mdTable(blk.text))
		default:
			box.Add(mdRichText(blk.text))
		}
	}
	return box
}

// mdRichText renders finished assistant prose as formatted markdown.
func mdRichText(md string) fyne.CanvasObject {
	rt := widget.NewRichTextFromMarkdown(md)
	rt.Wrapping = fyne.TextWrapWord
	return rt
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
	text  string
	code  bool
	table bool
}

// splitMarkdownBlocks alternates prose, ``` fenced-code, and pipe-table
// sections. Tables must be split out because Fyne's markdown widget doesn't
// support them — it merges the rows into one paragraph.
func splitMarkdownBlocks(s string) []mdBlock {
	var blocks []mdBlock
	var buf []string
	inCode := false
	flush := func(code bool) {
		if len(buf) == 0 {
			return
		}
		text := strings.Join(buf, "\n")
		if code {
			blocks = append(blocks, mdBlock{text: text, code: true})
		} else {
			blocks = append(blocks, splitTables(text)...)
		}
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

// splitTables splits a prose chunk into alternating prose and table blocks. A
// table is a run of 2+ consecutive lines starting with "|"; a lone pipe line
// stays prose.
func splitTables(s string) []mdBlock {
	var out []mdBlock
	var run []string
	inTable := false
	flush := func(table bool) {
		if len(run) == 0 {
			return
		}
		out = append(out, mdBlock{text: strings.Join(run, "\n"), table: table && len(run) >= 2})
		run = nil
	}
	for _, ln := range strings.Split(s, "\n") {
		isRow := strings.HasPrefix(strings.TrimSpace(ln), "|")
		if isRow != inTable {
			flush(inTable)
			inTable = isRow
		}
		run = append(run, ln)
	}
	flush(inTable)
	return out
}

// mdTable renders a markdown pipe table as a grid card: bold header row, then
// body cells with inline markdown styling and word wrap.
func mdTable(text string) fyne.CanvasObject {
	var rows [][]string
	cols := 0
	for _, ln := range strings.Split(text, "\n") {
		ln = strings.TrimSpace(ln)
		if ln == "" || isTableSeparator(ln) {
			continue
		}
		cells := splitTableRow(ln)
		if len(cells) > cols {
			cols = len(cells)
		}
		rows = append(rows, cells)
	}
	if len(rows) == 0 || cols == 0 {
		return selectableLabel(text, false)
	}

	grid := container.NewGridWithColumns(cols)
	for ri, r := range rows {
		for ci := 0; ci < cols; ci++ {
			cell := ""
			if ci < len(r) {
				cell = r[ci]
			}
			if ri == 0 {
				h := widget.NewLabelWithStyle(stripInlineMarkers(cell), fyne.TextAlignLeading, fyne.TextStyle{Bold: true})
				h.Wrapping = fyne.TextWrapWord
				grid.Add(h)
			} else {
				rt := widget.NewRichTextFromMarkdown(cell)
				rt.Wrapping = fyne.TextWrapWord
				grid.Add(rt)
			}
		}
	}

	bg := canvas.NewRectangle(color.NRGBA{R: 0, G: 0, B: 0, A: 0x22})
	bg.CornerRadius = 4
	return container.NewStack(bg, container.NewPadded(grid))
}

// isTableSeparator matches the |---|:---:| alignment row.
func isTableSeparator(ln string) bool {
	return strings.Contains(ln, "-") && strings.Trim(ln, "|-: \t") == ""
}

// splitTableRow splits "| a | b |" into trimmed cells.
func splitTableRow(ln string) []string {
	ln = strings.Trim(ln, "|")
	parts := strings.Split(ln, "|")
	for i := range parts {
		parts[i] = strings.TrimSpace(parts[i])
	}
	return parts
}

// stripInlineMarkers drops bold/code markers for plain-label rendering.
func stripInlineMarkers(s string) string {
	s = strings.ReplaceAll(s, "**", "")
	return strings.ReplaceAll(s, "`", "")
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
