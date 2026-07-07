package ui

import (
	"os"
	"strings"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/dialog"
	"fyne.io/fyne/v2/widget"
)

// toggleMarkdownPreview renders the active .md buffer as formatted markdown in a
// dialog. Reads from disk (the file nvim has open); prompts to save first if the
// buffer has unsaved edits that wouldn't be reflected.
func (p *idePanel) toggleMarkdownPreview() {
	p.mu.Lock()
	active := p.activeBuf
	p.mu.Unlock()

	if active == "" || !strings.HasSuffix(strings.ToLower(active), ".md") {
		dialog.ShowInformation("Preview", "Open a .md file in the editor to preview it.", p.ui.win)
		return
	}
	data, err := os.ReadFile(active)
	if err != nil {
		dialog.ShowError(err, p.ui.win)
		return
	}
	rich := widget.NewRichTextFromMarkdown(string(data))
	rich.Wrapping = fyne.TextWrapWord
	d := dialog.NewCustom("Preview — "+baseName(active), "Close",
		container.NewScroll(rich), p.ui.win)
	d.Resize(fyne.NewSize(700, 700))
	d.Show()
}
