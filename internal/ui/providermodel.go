package ui

import (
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

	modelEntry := widget.NewSelectEntry(nil)
	modelEntry.SetText(tab.Model)

	loadModels := func(provider string) {
		if provider == "claude" {
			modelEntry.SetOptions([]string{"", "sonnet", "opus", "haiku"})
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
			u.do(func() { modelEntry.SetOptions(opts) })
		}()
	}
	loadModels(provSel.Selected)
	provSel.OnChanged = loadModels

	workerEntry := widget.NewEntry()
	workerEntry.SetText(tab.WorkerModel)
	imageEntry := widget.NewEntry()
	imageEntry.SetText(tab.ImageModel)
	effortSel := widget.NewSelect([]string{"", "minimal", "low", "medium", "high", "xhigh"}, nil)
	effortSel.SetSelected(tab.Effort)

	form := labeledForm(
		formRow{"Provider", provSel},
		formRow{"Model", modelEntry},
		formRow{"Worker model", workerEntry},
		formRow{"Image model", imageEntry},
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
		tab.Effort = effortSel.Selected
		u.scheduleSave()
		onDone()
	}, u.win)
	d.Resize(fyne.NewSize(480, 360))
	d.Show()
}
