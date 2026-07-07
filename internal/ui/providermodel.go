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
	modelEntry := newModelEntry(tab.Model)
	workerEntry := newModelEntry(tab.WorkerModel)
	visionEntry := newModelEntry(tab.VisionModel)
	imageEntry := newModelEntry(tab.ImageModel)
	videoEntry := newModelEntry(tab.VideoModel)

	// Each list is capability-scoped: main/worker get chat models, vision gets
	// models with image *input* (describing attachments), image/video get
	// models that *generate* those (OpenRouter output_modalities; Ollama
	// reports no capability data, so its lists stay unfiltered). The helper
	// lists include a blank first entry so they can be cleared back to "same
	// as main / none". All entries accept free text and filter their dropdown
	// as you type.
	loadModels := func(provider string) {
		if provider == "claude" {
			modelEntry.setAll([]string{"", "haiku", "opus", "sonnet"})
			workerEntry.setAll(nil)
			visionEntry.setAll(nil)
			imageEntry.setAll(nil)
			videoEntry.setAll(nil)
			return
		}
		go func() {
			models, err := u.providerModels(provider)
			if err != nil {
				return
			}
			sort.Slice(models, func(i, j int) bool {
				return strings.ToLower(models[i].ID) < strings.ToLower(models[j].ID)
			})
			var chat, vision, image, video []string
			anyCaps := false
			for _, m := range models {
				chat = append(chat, m.ID)
				if m.SupportsImages {
					vision = append(vision, m.ID)
				}
				if m.OutputsImages {
					image = append(image, m.ID)
				}
				if m.OutputsVideo {
					video = append(video, m.ID)
				}
				anyCaps = anyCaps || m.SupportsImages || m.OutputsImages || m.OutputsVideo
			}
			if !anyCaps {
				vision, image, video = chat, chat, chat // no capability data (Ollama): don't over-filter
			}
			u.do(func() {
				modelEntry.setAll(chat)
				workerEntry.setAll(append([]string{""}, chat...))
				visionEntry.setAll(append([]string{""}, vision...))
				imageEntry.setAll(append([]string{""}, image...))
				videoEntry.setAll(append([]string{""}, video...))
			})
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
		formRow{"Vision model (describe)", visionEntry},
		formRow{"Image model (generate)", imageEntry},
		formRow{"Video model (generate)", videoEntry},
		formRow{"Reasoning effort", effortSel},
	)
	d := dialog.NewCustomConfirm("Provider & model", "Apply", "Cancel", form, func(ok bool) {
		if !ok {
			return
		}
		tab.Provider = provSel.Selected
		tab.Model = modelEntry.Text
		tab.WorkerModel = workerEntry.Text
		tab.VisionModel = visionEntry.Text
		tab.ImageModel = imageEntry.Text
		tab.VideoModel = videoEntry.Text
		tab.Effort = effortSel.Selected
		u.scheduleSave()
		onDone()
	}, u.win)
	d.Resize(fyne.NewSize(480, 380))
	d.Show()
}

// modelEntry is a SelectEntry whose dropdown filters to what's typed
// (case-insensitive substring) — search for models by any ID fragment.
type modelEntry struct {
	widget.SelectEntry
	all []string
}

func newModelEntry(initial string) *modelEntry {
	e := &modelEntry{}
	e.ExtendBaseWidget(e)
	e.SetText(initial)
	e.OnChanged = func(q string) { e.filter(q) }
	return e
}

func (e *modelEntry) setAll(opts []string) {
	e.all = opts
	e.filter(e.Text)
}

func (e *modelEntry) filter(q string) {
	q = strings.ToLower(strings.TrimSpace(q))
	if q == "" {
		e.SetOptions(e.all)
		return
	}
	var match []string
	for _, o := range e.all {
		if strings.Contains(strings.ToLower(o), q) {
			match = append(match, o)
		}
	}
	e.SetOptions(match)
}
