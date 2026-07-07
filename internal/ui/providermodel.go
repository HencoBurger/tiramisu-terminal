package ui

import (
	"sort"
	"strings"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/dialog"
	"fyne.io/fyne/v2/widget"
)

// newProviderModelButton is the header control for choosing a tab's provider
// and model. Claude uses the CLI; ollama/openrouter use the native runtime with
// a live model list.
func newProviderModelButton(u *UI, tab *TabState) fyne.CanvasObject {
	btn := widget.NewButton(providerModelLabel(tab), nil)
	btn.OnTapped = func() {
		u.showProviderModelDialog(tab, func() { btn.SetText(providerModelLabel(tab)) })
	}
	return btn
}

func providerModelLabel(tab *TabState) string {
	p := tab.Provider
	if p == "" {
		p = "claude"
	}
	if tab.Model != "" {
		return p + " · " + tab.Model
	}
	return p
}

func (u *UI) showProviderModelDialog(tab *TabState, onDone func()) {
	providers := []string{"claude", "ollama", "openrouter"}
	provSel := widget.NewSelect(providers, nil)
	provSel.SetSelected(orDefault(tab.Provider, "claude"))

	// Main, worker, and image models are all picked from the same provider
	// model list (the worker/image models run on the same provider).
	modelEntry := widget.NewSelectEntry(nil)
	modelEntry.SetText(tab.Model)
	workerEntry := widget.NewSelectEntry(nil)
	workerEntry.SetText(tab.WorkerModel)
	imageEntry := widget.NewSelectEntry(nil)
	imageEntry.SetText(tab.ImageModel)
	videoEntry := widget.NewSelectEntry(nil)
	videoEntry.SetText(tab.VideoModel)

	// The worker/image/video lists include a blank first entry so they can be
	// cleared back to "same as main / none". Video models (e.g. google/veo-3.1)
	// may not appear in the chat-model list — the entry accepts free text.
	setOptions := func(opts []string) {
		modelEntry.SetOptions(opts)
		workerEntry.SetOptions(append([]string{""}, opts...))
		imageEntry.SetOptions(append([]string{""}, opts...))
		videoEntry.SetOptions(append([]string{""}, opts...))
	}

	loadModels := func(provider string) {
		if provider == "claude" {
			setOptions([]string{"", "haiku", "opus", "sonnet"})
			return
		}
		go func() {
			models, err := u.providerModels(provider)
			if err != nil {
				return
			}
			opts := make([]string, 0, len(models))
			for _, m := range models {
				opts = append(opts, m.ID)
			}
			sort.Slice(opts, func(i, j int) bool {
				return strings.ToLower(opts[i]) < strings.ToLower(opts[j])
			})
			u.do(func() { setOptions(opts) })
		}()
	}
	loadModels(provSel.Selected)
	provSel.OnChanged = loadModels

	effortSel := widget.NewSelect([]string{"", "minimal", "low", "medium", "high", "xhigh"}, nil)
	effortSel.SetSelected(tab.Effort)

	form := labeledForm(
		formRow{"Provider", provSel},
		formRow{"Model", modelEntry},
		formRow{"Worker model", workerEntry},
		formRow{"Image model", imageEntry},
		formRow{"Video model", videoEntry},
		formRow{"Reasoning effort", effortSel},
	)
	d := dialog.NewCustomConfirm("Provider & model", "Apply", "Cancel", form, func(ok bool) {
		if !ok {
			return
		}
		tab.Provider = provSel.Selected
		tab.Model = modelEntry.Text
		tab.WorkerModel = workerEntry.Text
		tab.ImageModel = imageEntry.Text
		tab.VideoModel = videoEntry.Text
		tab.Effort = effortSel.Selected
		u.scheduleSave()
		onDone()
	}, u.win)
	d.Resize(fyne.NewSize(480, 360))
	d.Show()
}
