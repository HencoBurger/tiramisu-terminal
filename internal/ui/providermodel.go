package ui

import (
	"sort"
	"strings"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/dialog"
	"fyne.io/fyne/v2/theme"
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
	modelEntry := newModelField(u, "Model", tab.Model)
	workerEntry := newModelField(u, "Worker model", tab.WorkerModel)
	visionEntry := newModelField(u, "Vision model", tab.VisionModel)
	imageEntry := newModelField(u, "Image model", tab.ImageModel)
	videoEntry := newModelField(u, "Video model", tab.VideoModel)

	// Each list is capability-scoped: main/worker get chat models, vision gets
	// models with image *input* (describing attachments), image/video get
	// models that *generate* those (OpenRouter output_modalities; Ollama
	// reports no capability data, so its lists stay unfiltered). The helper
	// lists include a blank first entry so they can be cleared back to "same
	// as main / none". All entries accept free text; the search button beside
	// each opens a filterable picker over the list.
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
			var chat, vision []string
			visionKnown := false
			for _, m := range models {
				chat = append(chat, m.ID)
				if m.SupportsImages {
					vision = append(vision, m.ID)
					visionKnown = true
				}
			}
			if !visionKnown {
				vision = chat // no capability data (Ollama): don't over-filter
			}
			// Generators live in separate capability catalogs (the plain
			// catalog only covers chat-API models — flux/veo/sora would be
			// missing). Errors degrade to the chat list rather than empty.
			image := genModelIDs(u, provider, "image", chat)
			video := genModelIDs(u, provider, "video", chat)
			sortFold(chat)
			sortFold(vision)
			sortFold(image)
			sortFold(video)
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
		formRow{"Model", modelEntry.row},
		formRow{"Worker model", workerEntry.row},
		formRow{"Vision model (describe)", visionEntry.row},
		formRow{"Image model (generate)", imageEntry.row},
		formRow{"Video model (generate)", videoEntry.row},
		formRow{"Reasoning effort", effortSel},
	)
	d := dialog.NewCustomConfirm("Provider & model", "Apply", "Cancel", form, func(ok bool) {
		if !ok {
			return
		}
		tab.Provider = provSel.Selected
		tab.Model = modelEntry.text()
		tab.WorkerModel = workerEntry.text()
		tab.VisionModel = visionEntry.text()
		tab.ImageModel = imageEntry.text()
		tab.VideoModel = videoEntry.text()
		tab.Effort = effortSel.Selected
		u.scheduleSave()
		onDone()
	}, u.win)
	d.Resize(fyne.NewSize(560, 380))
	d.Show()
}

// genModelIDs fetches the IDs of models that can generate modality, falling
// back to the chat list on error (an empty list would read as "none exist").
func genModelIDs(u *UI, provider, modality string, fallback []string) []string {
	models, err := u.app.ListProviderGenModels(provider, modality)
	if err != nil || len(models) == 0 {
		return fallback
	}
	ids := make([]string, 0, len(models))
	for _, m := range models {
		ids = append(ids, m.ID)
	}
	return ids
}

func sortFold(s []string) {
	sort.Slice(s, func(i, j int) bool { return strings.ToLower(s[i]) < strings.ToLower(s[j]) })
}

// modelField is a free-text model ID entry with a search button beside it
// that opens a filterable picker over the provider's catalog. OpenRouter's
// catalog is hundreds of IDs — far too many for a dropdown, which is what a
// SelectEntry gave us: one popup taller than the window.
type modelField struct {
	entry *widget.Entry
	row   fyne.CanvasObject
	all   []string
}

func newModelField(u *UI, title, initial string) *modelField {
	f := &modelField{entry: widget.NewEntry()}
	f.entry.SetText(initial)
	f.entry.SetPlaceHolder("model id")
	search := widget.NewButtonWithIcon("", theme.SearchIcon(), func() {
		showModelSearch(u, title, f.all, func(id string) { f.entry.SetText(id) })
	})
	f.row = container.NewBorder(nil, nil, nil, search, f.entry)
	return f
}

func (f *modelField) setAll(opts []string) { f.all = opts }
func (f *modelField) text() string         { return f.entry.Text }

// noneOption is how the blank "same as main / none" entry reads in the picker.
const noneOption = "(none)"

// showModelSearch is the picker: a search box over a scrolling list of model
// IDs. Every whitespace-separated term must appear in the ID (any order,
// case-insensitive), so "opus 4.8" finds anthropic/claude-opus-4.8. Enter
// takes the first match; clicking a row takes that one.
func showModelSearch(u *UI, title string, all []string, onPick func(string)) {
	matches := append([]string{}, all...)
	count := widget.NewLabel("")
	var list *widget.List
	list = widget.NewList(
		func() int { return len(matches) },
		func() fyne.CanvasObject { return widget.NewLabel("model") },
		func(i widget.ListItemID, o fyne.CanvasObject) {
			o.(*widget.Label).SetText(orDefault(matches[i], noneOption))
		},
	)
	search := widget.NewEntry()
	search.SetPlaceHolder("Search models… (space-separated terms)")
	refresh := func() {
		matches = filterModels(all, search.Text)
		list.UnselectAll()
		list.Refresh()
		list.ScrollToTop()
		count.SetText(itoa(len(matches)) + " of " + itoa(len(all)))
	}
	search.OnChanged = func(string) { refresh() }
	refresh()

	var d dialog.Dialog
	pick := func(id string) {
		d.Hide()
		onPick(id)
	}
	list.OnSelected = func(i widget.ListItemID) {
		if i >= 0 && i < len(matches) {
			pick(matches[i])
		}
	}
	search.OnSubmitted = func(string) {
		if len(matches) > 0 {
			pick(matches[0])
		}
	}
	content := container.NewBorder(
		container.NewBorder(nil, nil, nil, count, search), nil, nil, nil,
		list,
	)
	d = dialog.NewCustom(title, "Cancel", container.NewGridWrap(fyne.NewSize(520, 400), content), u.win)
	d.Show()
	u.win.Canvas().Focus(search)
}

// filterModels keeps the IDs containing every term of q (case-insensitive,
// any order). An empty query keeps everything.
func filterModels(all []string, q string) []string {
	terms := strings.Fields(strings.ToLower(q))
	if len(terms) == 0 {
		return append([]string{}, all...)
	}
	var out []string
	for _, id := range all {
		l := strings.ToLower(id)
		ok := true
		for _, t := range terms {
			if !strings.Contains(l, t) {
				ok = false
				break
			}
		}
		if ok {
			out = append(out, id)
		}
	}
	return out
}
