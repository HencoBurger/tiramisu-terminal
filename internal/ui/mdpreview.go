package ui

import (
	"os"
	"strings"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/widget"
)

// Editor view modes: the raw nvim buffer, source and rendered markdown side by
// side, or the rendered markdown alone.
const (
	viewCode = iota
	viewSplit
	viewFull
)

func isMarkdownFile(path string) bool {
	return strings.HasSuffix(strings.ToLower(path), ".md")
}

// syncModeUI shows the view switcher only while the active buffer is markdown,
// and drops back to code view when it isn't (the preview modes are meaningless
// there and the buttons to leave them are hidden). Safe from any goroutine.
func (p *idePanel) syncModeUI() {
	p.mu.Lock()
	active := p.activeBuf
	mode := p.viewMode
	p.mu.Unlock()
	isMD := isMarkdownFile(active)
	p.ui.do(func() {
		if p.modeBox == nil {
			return
		}
		if isMD {
			p.modeBox.Show()
			return
		}
		p.modeBox.Hide()
		if mode != viewCode {
			p.setViewMode(viewCode)
		}
	})
}

// setViewMode switches the editor pane's view. Runs on the UI goroutine
// (invoked from toolbar button taps).
func (p *idePanel) setViewMode(mode int) {
	p.mu.Lock()
	p.viewMode = mode
	p.mu.Unlock()

	p.applyViewMode()
	p.styleModeButtons()
	p.refreshPreview()
	if mode != viewFull {
		p.focus()
	}
}

// applyViewMode swaps the editor area's content to match the current mode.
// Must run on the UI goroutine. The terminal widget is reused, never rebuilt,
// so nvim keeps running across mode switches.
func (p *idePanel) applyViewMode() {
	var content fyne.CanvasObject
	switch p.viewMode {
	case viewSplit:
		sp := container.NewHSplit(p.editorDisplay(), p.previewPane())
		sp.SetOffset(0.5)
		content = sp
	case viewFull:
		content = p.previewPane()
	default:
		content = p.editorDisplay()
	}
	p.editorArea.Objects = []fyne.CanvasObject{content}
	p.editorArea.Refresh()
}

// editorDisplay is the code-view widget: the grid editor (nvim --embed) or the
// PTY terminal wrapped in a wheel-scroll proxy.
func (p *idePanel) editorDisplay() fyne.CanvasObject {
	if p.useEmbed {
		return p.embed
	}
	return p.wrappedTerm()
}

// previewPane lazily builds the rendered-markdown pane shared by split and
// full view.
func (p *idePanel) previewPane() fyne.CanvasObject {
	if p.previewScroll == nil {
		p.previewRich = widget.NewRichTextFromMarkdown("")
		p.previewRich.Wrapping = fyne.TextWrapWord
		p.previewScroll = container.NewScroll(p.previewRich)
	}
	return p.previewScroll
}

// refreshPreview re-renders the preview from the active buffer's file on disk.
// Called on mode switch, buffer switch, and file save; a no-op in code view.
// Safe to call from any goroutine.
func (p *idePanel) refreshPreview() {
	p.mu.Lock()
	active := p.activeBuf
	mode := p.viewMode
	p.mu.Unlock()
	if mode == viewCode || p.previewRich == nil {
		return
	}

	md := "*Open a `.md` file in the editor to preview it.*"
	if isMarkdownFile(active) {
		if data, err := os.ReadFile(active); err == nil {
			md = string(data)
		} else {
			md = "*Could not read " + baseName(active) + ": " + err.Error() + "*"
		}
	}
	p.ui.do(func() {
		p.previewRich.ParseMarkdown(md)
		p.previewRich.Wrapping = fyne.TextWrapWord
		p.previewRich.Refresh()
	})
}

// styleModeButtons highlights the active view's toolbar button.
func (p *idePanel) styleModeButtons() {
	for i, b := range []*widget.Button{p.codeBtn, p.splitBtn, p.fullBtn} {
		if b == nil {
			return
		}
		if i == p.viewMode {
			b.Importance = widget.HighImportance
		} else {
			b.Importance = widget.LowImportance
		}
		b.Refresh()
	}
}
