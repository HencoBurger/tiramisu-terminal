package ui

import (
	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/driver/desktop"
)

// actionHandlers maps keybinding action names (see defaultKeybindings) to
// their implementations. Split-pane actions no-op on non-terminal tabs.
func (u *UI) actionHandlers() map[string]func() {
	return map[string]func(){
		"new-tab": func() { u.addTab("terminal", "", "") },
		"close-tab": func() {
			if t := u.activeTab(); t != nil {
				u.closeActive()
			}
		},
		"next-tab":        func() { u.cycleTab(1) },
		"prev-tab":        func() { u.cycleTab(-1) },
		"switch-session":  func() { u.showSessionSwitcher() },
		"toggle-sessions": func() { u.sidebar.toggle() },
		"claude-session":  func() { u.showClaudeSessionPicker() },
		"history":         func() { u.showHistory() },
		"split-right":     func() { u.splitActivePane(true) },
		"split-down":      func() { u.splitActivePane(false) },
		"close-pane":      func() { u.closeActivePane() },
	}
}

// installShortcuts registers the app-level keyboard shortcuts on the window
// canvas, from defaultKeybindings merged with the config's Keybindings. When a
// terminal/nvim pane holds focus, plain Ctrl+W / Ctrl+Tab are consumed by that
// widget (it needs them), so pane-adjacent bindings default to Ctrl+Shift.
func (u *UI) installShortcuts() {
	c := u.win.Canvas()
	handlers := u.actionHandlers()
	bindings := effectiveKeybindings(u.app.GetGlobalConfig().Keybindings)

	u.shortcutFuncs = map[string]func(){}
	for action, spec := range bindings {
		fn, ok := handlers[action]
		if !ok {
			continue
		}
		chord, err := parseChord(spec)
		if err != nil {
			debugf("keybind %s = %q: %v", action, spec, err)
			continue
		}
		sc := &desktop.CustomShortcut{KeyName: chord.Key, Modifier: chord.Mod}
		f := fn
		c.AddShortcut(sc, func(fyne.Shortcut) { f() })
		u.shortcutFuncs[sc.ShortcutName()] = f
		u.installedShortcuts = append(u.installedShortcuts, sc)
	}

	// Ctrl+1..9 jump to tab N (fixed bindings).
	keys := []fyne.KeyName{fyne.Key1, fyne.Key2, fyne.Key3, fyne.Key4, fyne.Key5, fyne.Key6, fyne.Key7, fyne.Key8, fyne.Key9}
	for i, k := range keys {
		idx := i
		sc := &desktop.CustomShortcut{KeyName: k, Modifier: fyne.KeyModifierControl}
		c.AddShortcut(sc, func(fyne.Shortcut) { u.setActive(idx) })
		u.installedShortcuts = append(u.installedShortcuts, sc)
	}
}

// runShortcut runs the action a shortcut is bound to, for a widget that gets the
// shortcuts itself. It reports whether there is one.
func (u *UI) runShortcut(sc fyne.Shortcut) bool {
	f := u.shortcutFuncs[sc.ShortcutName()]
	if f != nil {
		f()
	}
	return f != nil
}

// reinstallShortcuts swaps to the current config's bindings: it removes exactly
// the shortcut objects recorded at install time (never re-derived chords), then
// installs fresh. UI-goroutine only (settings save).
func (u *UI) reinstallShortcuts() {
	c := u.win.Canvas()
	for _, sc := range u.installedShortcuts {
		c.RemoveShortcut(sc)
	}
	u.installedShortcuts = nil
	u.installShortcuts()
}

// splitActivePane / closeActivePane act on the active tab's terminal panes;
// no-ops on chat/IDE tabs.
func (u *UI) splitActivePane(horizontal bool) {
	if t := u.activeTab(); t != nil {
		if tp, ok := t.content.(*terminalPanel); ok {
			tp.split(horizontal)
		}
	}
}

func (u *UI) closeActivePane() {
	if t := u.activeTab(); t != nil {
		if tp, ok := t.content.(*terminalPanel); ok {
			tp.closePane(tp.activePane())
		}
	}
}

// closeActive closes the currently active tab.
func (u *UI) closeActive() {
	u.mu.Lock()
	idx := u.active
	u.mu.Unlock()
	u.closeTab(idx)
}
