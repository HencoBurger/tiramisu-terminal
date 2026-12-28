package ui

import (
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/dialog"
	"fyne.io/fyne/v2/theme"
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

	plainChat := widget.NewCheck("Selectable chat text by default (plain rendering; per-message toggle flips to styled)", nil)
	plainChat.SetChecked(cfg.PlainChatText)

	pasteWarn := widget.NewCheck("Warn before multiline terminal pastes", nil)
	pasteWarn.SetChecked(!cfg.DisablePasteWarning)
	termNotify := widget.NewCheck("Notify when long terminal commands finish", nil)
	termNotify.SetChecked(!cfg.DisableTermNotify)

	record := widget.NewCheck("Record what I enter in terminals and chats (+ menu → History)", nil)
	record.SetChecked(!cfg.DisableInputHistory)

	general := labeledForm(
		formRow{"Notification sound", soundSel},
		formRow{"Permission mode", permSel},
		formRow{"Ollama base URL", ollama},
		formRow{"Custom instructions", customInstr},
	)
	general.Add(disableThinking)
	general.Add(plainChat)
	general.Add(pasteWarn)
	general.Add(termNotify)
	general.Add(record)

	limits := labeledForm(
		formRow{"Context budget (tokens, 0=auto)", ctxBudget},
		formRow{"Max tool output chars (0=default)", maxToolOut},
		formRow{"Max agent rounds (0=default)", maxRounds},
	)
	secrets := container.NewVBox(keyEntry, keyClear)

	// Shell profiles: a dynamic name+command list editor.
	type profRow struct{ name, cmd *widget.Entry }
	var profRows []*profRow
	profBox := container.NewVBox()
	var rebuildProf func()
	rebuildProf = func() {
		profBox.RemoveAll()
		for _, r := range profRows {
			row := r
			del := widget.NewButtonWithIcon("", theme.DeleteIcon(), func() {
				for i, x := range profRows {
					if x == row {
						profRows = append(profRows[:i], profRows[i+1:]...)
						break
					}
				}
				rebuildProf()
			})
			profBox.Add(container.NewBorder(nil, nil, nil, del,
				container.NewGridWithColumns(2, row.name, row.cmd)))
		}
		profBox.Refresh()
	}
	addProfRow := func(name, cmd string) {
		n := widget.NewEntry()
		n.SetPlaceHolder("Name")
		n.SetText(name)
		c := widget.NewEntry()
		c.SetPlaceHolder(`Command (e.g. bash -lc 'tmux attach')`)
		c.SetText(cmd)
		profRows = append(profRows, &profRow{n, c})
		rebuildProf()
	}
	for _, p := range cfg.ShellProfiles {
		addProfRow(p.Name, p.Command)
	}
	profHint := widget.NewLabel("Shell profiles appear under New Terminal in the + menu. Commands are exec'd directly (quotes ok, no pipes/expansion).")
	profHint.Wrapping = fyne.TextWrapWord
	terminalTab := container.NewBorder(
		profHint,
		widget.NewButtonWithIcon("Add profile", theme.ContentAddIcon(), func() { addProfRow("", "") }),
		nil, nil,
		container.NewVScroll(profBox))

	// Claude accounts: a name + home-folder list editor (GlobalConfig.Profiles).
	// With nothing configured yet the detected accounts are offered as a
	// starting point; they are only stored on Save.
	type accRow struct {
		id         string
		name, home *widget.Entry
	}
	var accRows []*accRow
	accBox := container.NewVBox()
	var rebuildAcc func()
	rebuildAcc = func() {
		accBox.RemoveAll()
		for _, r := range accRows {
			row := r
			del := widget.NewButtonWithIcon("", theme.DeleteIcon(), func() {
				for i, x := range accRows {
					if x == row {
						accRows = append(accRows[:i], accRows[i+1:]...)
						break
					}
				}
				rebuildAcc()
			})
			browse := widget.NewButtonWithIcon("", theme.FolderOpenIcon(), func() {
				u.pickFolder(row.home.Text, func(path string) {
					if path != "" {
						row.home.SetText(path)
					}
				})
			})
			accBox.Add(container.NewBorder(nil, nil, nil, container.NewHBox(browse, del),
				container.NewBorder(nil, nil, container.NewGridWrap(fyne.NewSize(140, row.name.MinSize().Height), row.name), nil, row.home)))
		}
		accBox.Refresh()
	}
	addAccRow := func(id, name, home string) {
		n := widget.NewEntry()
		n.SetPlaceHolder("Name")
		n.SetText(name)
		h := widget.NewEntry()
		h.SetPlaceHolder("Home folder (e.g. ~/.claude-work)")
		h.SetText(home)
		accRows = append(accRows, &accRow{id, n, h})
		rebuildAcc()
	}
	for _, p := range cfg.Profiles {
		addAccRow(p.ID, p.Name, p.HomeDir)
	}
	if len(cfg.Profiles) == 0 {
		for _, acc := range u.app.ClaudeAccounts() {
			if acc.Home != "" {
				addAccRow("", acc.Name, acc.Home)
			}
		}
	}
	accHint := widget.NewLabel("Each account is a Claude CLI login kept in its own home folder: the CLI is started with HOME set to it (the same as running HOME=<folder> claude). Accounts appear under New Claude Session in the + menu and label sessions in Open Claude Session. Your normal home is always available as \"default\".")
	accHint.Wrapping = fyne.TextWrapWord
	accountsTab := container.NewBorder(
		accHint,
		widget.NewButtonWithIcon("Add account", theme.ContentAddIcon(), func() { addAccRow("", "", "") }),
		nil, nil,
		container.NewVScroll(accBox))

	// Hotkeys: one entry per action, prefilled with the effective binding.
	bindings := effectiveKeybindings(cfg.Keybindings)
	keyEntries := map[string]*widget.Entry{}
	hkRows := make([]formRow, 0, len(keybindActions))
	for _, action := range keybindActions {
		e := widget.NewEntry()
		e.SetText(bindings[action])
		keyEntries[action] = e
		hkRows = append(hkRows, formRow{action, e})
	}
	hotkeys := labeledForm(hkRows...)
	hkHint := widget.NewLabel("Prefer ctrl+shift+<key> — focused terminals eat plain ctrl chords.")
	hkHint.Wrapping = fyne.TextWrapWord
	hotkeys.Add(hkHint)

	tabs := container.NewAppTabs(
		container.NewTabItem("General", general),
		container.NewTabItem("Limits", limits),
		container.NewTabItem("Terminal", terminalTab),
		container.NewTabItem("Claude accounts", accountsTab),
		container.NewTabItem("Hotkeys", hotkeys),
		container.NewTabItem("Providers", secrets),
		container.NewTabItem("Remote access", u.remotes.settings()),
	)
	if session := u.sessionOverridesTab(); session != nil {
		tabs.Append(session)
	}

	d := dialog.NewCustomConfirm("Settings", "Save", "Cancel", tabs, func(ok bool) {
		if !ok {
			return
		}
		// Validate shell profiles: both fields required, unique names,
		// parseable commands. Fully blank rows are dropped silently.
		var profs []app.ShellProfile
		profNames := map[string]bool{}
		for _, r := range profRows {
			name := strings.TrimSpace(r.name.Text)
			cmd := strings.TrimSpace(r.cmd.Text)
			if name == "" && cmd == "" {
				continue
			}
			if name == "" || cmd == "" {
				dialog.ShowError(fmt.Errorf("shell profile needs both a name and a command"), u.win)
				return
			}
			if profNames[name] {
				dialog.ShowError(fmt.Errorf("duplicate shell profile %q", name), u.win)
				return
			}
			if _, err := app.SplitCommand(cmd); err != nil {
				dialog.ShowError(fmt.Errorf("shell profile %q: %v", name, err), u.win)
				return
			}
			profNames[name] = true
			profs = append(profs, app.ShellProfile{Name: name, Command: cmd})
		}
		cfg.ShellProfiles = profs

		// Validate Claude accounts: name + existing folder, unique names.
		// Fully blank rows are dropped silently.
		accs := []app.Profile{}
		accNames := map[string]bool{}
		for _, r := range accRows {
			name := strings.TrimSpace(r.name.Text)
			home := expandHome(r.home.Text)
			if name == "" && home == "" {
				continue
			}
			if name == "" || home == "" {
				dialog.ShowError(fmt.Errorf("Claude account needs both a name and a home folder"), u.win)
				return
			}
			if accNames[name] {
				dialog.ShowError(fmt.Errorf("duplicate Claude account %q", name), u.win)
				return
			}
			if st, err := os.Stat(home); err != nil || !st.IsDir() {
				dialog.ShowError(fmt.Errorf("Claude account %q: %s is not a folder", name, home), u.win)
				return
			}
			accNames[name] = true
			id := r.id
			if id == "" {
				id = "acc-" + itoa(int(time.Now().UnixNano())) + "-" + itoa(len(accs))
			}
			accs = append(accs, app.Profile{ID: id, Name: name, HomeDir: home})
		}
		cfg.Profiles = accs

		// Validate every hotkey (default applies when blank), reject clashes.
		newBinds := map[string]string{}
		seen := map[string]string{}
		for _, action := range keybindActions {
			spec := strings.TrimSpace(keyEntries[action].Text)
			if spec == "" {
				spec = defaultKeybindings[action]
			}
			chord, err := parseChord(spec)
			if err != nil {
				dialog.ShowError(fmt.Errorf("hotkey %s: %v", action, err), u.win)
				return
			}
			canon := chordString(chord)
			if other, dup := seen[canon]; dup {
				dialog.ShowError(fmt.Errorf("hotkey clash: %s and %s are both %s", other, action, canon), u.win)
				return
			}
			seen[canon] = action
			if canon != defaultKeybindings[action] {
				newBinds[action] = canon
			}
		}
		if len(newBinds) > 0 {
			cfg.Keybindings = newBinds
		} else {
			cfg.Keybindings = nil
		}
		cfg.DefaultSound = soundSel.Selected
		cfg.PermissionMode = permSel.Selected
		cfg.OllamaBaseURL = ollama.Text
		cfg.DisableThinking = disableThinking.Checked
		cfg.PlainChatText = plainChat.Checked
		cfg.DisablePasteWarning = !pasteWarn.Checked
		cfg.DisableTermNotify = !termNotify.Checked
		u.app.CopyClaudeHistory() // up to now, by the old setting
		cfg.DisableInputHistory = !record.Checked
		cfg.CustomInstructions = customInstr.Text
		cfg.ContextBudgetTokens = atoiOr(ctxBudget.Text, 0)
		cfg.MaxToolOutputChars = atoiOr(maxToolOut.Text, 0)
		cfg.MaxAgentRounds = atoiOr(maxRounds.Text, 0)
		if err := u.app.SaveGlobalConfig(cfg); err != nil {
			dialog.ShowError(err, u.win)
			return
		}
		u.reinstallShortcuts()
		if k := keyEntry.Text; k != "" {
			_ = u.app.SetProviderKey("openrouter", k)
		}
	}, u.win)
	d.Resize(fyne.NewSize(560, 480))
	d.Show()
}

// sessionOverridesTab builds the per-window override controls (theme/sound/
// permission mode). Empty override = fall back to the global default. Saves
// immediately on change via SaveWindowSession.
func (u *UI) sessionOverridesTab() *container.TabItem {
	if u.session == nil || u.remote != nil {
		return nil
	}
	ws := u.session

	theme := widget.NewSelect([]string{"", "dark", "light"}, func(v string) {
		ws.ThemeOverride = v
		u.saveSession()
	})
	theme.SetSelected(ws.ThemeOverride)
	sound := widget.NewSelect([]string{"", "ding", "chime", "pop"}, func(v string) {
		ws.SoundOverride = v
		u.saveSession()
	})
	sound.SetSelected(ws.SoundOverride)
	perm := widget.NewSelect([]string{"", "acceptEdits", "bypassPermissions"}, func(v string) {
		ws.PermModeOverride = v
		u.saveSession()
	})
	perm.SetSelected(ws.PermModeOverride)
	workdir, workdirEntry := u.newFolderField(ws.DefaultWorkDir, "Folder new tabs open in")
	workdirEntry.OnChanged = func(v string) { ws.DefaultWorkDir = expandHome(v); u.saveSession() }

	form := labeledForm(
		formRow{"Theme override", theme},
		formRow{"Sound override", sound},
		formRow{"Permission override", perm},
		formRow{"Default work dir", workdir},
	)
	return container.NewTabItem("This session", form)
}

// saveSession persists override changes. It routes through the debounced save
// so the current tab list is included (SaveWindowSession would otherwise write
// the session's stale Tabs field and clobber live tab state).
func (u *UI) saveSession() { u.scheduleSave() }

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
