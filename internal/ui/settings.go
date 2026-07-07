package ui

import (
	"strconv"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/dialog"
	"fyne.io/fyne/v2/widget"

	"tiramisu/internal/app"
)

// showSettings opens the global-configuration dialog. Covers the settings that
// have working domain methods today; grows with later phases.
func (u *UI) showSettings() {
	cfg := u.app.GetGlobalConfig()

	soundSel := widget.NewSelect([]string{"ding", "chime", "pop"}, nil)
	soundSel.SetSelected(orDefault(cfg.DefaultSound, "ding"))

	permSel := widget.NewSelect([]string{"", "acceptEdits", "bypassPermissions"}, nil)
	permSel.SetSelected(cfg.PermissionMode)

	ollama := widget.NewEntry()
	ollama.SetText(cfg.OllamaBaseURL)

	disableThinking := widget.NewCheck("Suppress reasoning-model thinking", nil)
	disableThinking.SetChecked(cfg.DisableThinking)

	customInstr := widget.NewMultiLineEntry()
	customInstr.SetText(cfg.CustomInstructions)
	customInstr.SetMinRowsVisible(3)

	ctxBudget := widget.NewEntry()
	ctxBudget.SetText(strconv.Itoa(cfg.ContextBudgetTokens))
	maxToolOut := widget.NewEntry()
	maxToolOut.SetText(strconv.Itoa(cfg.MaxToolOutputChars))
	maxRounds := widget.NewEntry()
	maxRounds.SetText(strconv.Itoa(cfg.MaxAgentRounds))

	// OpenRouter API key (stored in secrets, never in config.json).
	keyStatus := "not set"
	if u.app.HasProviderKey("openrouter") {
		keyStatus = "set"
	}
	keyEntry := widget.NewPasswordEntry()
	keyEntry.SetPlaceHolder("OpenRouter API key (" + keyStatus + ")")
	keyClear := widget.NewButton("Clear key", func() {
		_ = u.app.DeleteProviderKey("openrouter")
		keyEntry.SetText("")
		keyEntry.SetPlaceHolder("OpenRouter API key (not set)")
	})

	general := labeledForm(
		formRow{"Notification sound", soundSel},
		formRow{"Permission mode", permSel},
		formRow{"Ollama base URL", ollama},
		formRow{"Custom instructions", customInstr},
	)
	general.Add(disableThinking)

	limits := labeledForm(
		formRow{"Context budget (tokens, 0=auto)", ctxBudget},
		formRow{"Max tool output chars (0=default)", maxToolOut},
		formRow{"Max agent rounds (0=default)", maxRounds},
	)
	secrets := container.NewVBox(keyEntry, keyClear)

	tabs := container.NewAppTabs(
		container.NewTabItem("General", general),
		container.NewTabItem("Limits", limits),
		container.NewTabItem("Providers", secrets),
	)

	d := dialog.NewCustomConfirm("Settings", "Save", "Cancel", tabs, func(ok bool) {
		if !ok {
			return
		}
		cfg.DefaultSound = soundSel.Selected
		cfg.PermissionMode = permSel.Selected
		cfg.OllamaBaseURL = ollama.Text
		cfg.DisableThinking = disableThinking.Checked
		cfg.CustomInstructions = customInstr.Text
		cfg.ContextBudgetTokens = atoiOr(ctxBudget.Text, 0)
		cfg.MaxToolOutputChars = atoiOr(maxToolOut.Text, 0)
		cfg.MaxAgentRounds = atoiOr(maxRounds.Text, 0)
		if err := u.app.SaveGlobalConfig(cfg); err != nil {
			dialog.ShowError(err, u.win)
			return
		}
		if k := keyEntry.Text; k != "" {
			_ = u.app.SetProviderKey("openrouter", k)
		}
	}, u.win)
	d.Resize(fyne.NewSize(560, 480))
	d.Show()
}

// providerModels fetches the model list for a provider (used by the model picker).
func (u *UI) providerModels(provider string) ([]app.ModelInfo, error) {
	return u.app.ListProviderModels(provider)
}

func orDefault(s, def string) string {
	if s == "" {
		return def
	}
	return s
}

func atoiOr(s string, def int) int {
	n, err := strconv.Atoi(s)
	if err != nil {
		return def
	}
	return n
}
