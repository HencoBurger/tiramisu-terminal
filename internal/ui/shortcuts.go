package ui

import (
	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/driver/desktop"
)

// installShortcuts registers the app-level keyboard shortcuts on the window
// canvas. When a terminal/nvim pane holds focus, plain Ctrl+W / Ctrl+Tab are
// consumed by that widget (it needs them), so the app-level bindings use the
// Ctrl+Shift variants; Ctrl+T and Ctrl+1..9 stay plain since no pane needs them.
func (u *UI) installShortcuts() {
	c := u.win.Canvas()

	add := func(key fyne.KeyName, mod fyne.KeyModifier, fn func()) {
		c.AddShortcut(&desktop.CustomShortcut{KeyName: key, Modifier: mod},
			func(fyne.Shortcut) { fn() })
	}

	ctrl := fyne.KeyModifierControl
	ctrlShift := fyne.KeyModifierControl | fyne.KeyModifierShift

	add(fyne.KeyT, ctrl, func() { u.addTab("chat", "", "") })
	// Close: plain for chat tabs, Shift for panes that eat Ctrl+W.
	add(fyne.KeyW, ctrlShift, func() {
		if t := u.activeTab(); t != nil {
			u.closeActive()
		}
	})
	add(fyne.KeyTab, ctrl, func() { u.cycleTab(1) })
	add(fyne.KeyTab, ctrlShift, func() { u.cycleTab(-1) })
	add(fyne.KeyS, ctrlShift, func() { u.showSessionSwitcher() })

	// Ctrl+1..9 jump to tab N.
	keys := []fyne.KeyName{fyne.Key1, fyne.Key2, fyne.Key3, fyne.Key4, fyne.Key5, fyne.Key6, fyne.Key7, fyne.Key8, fyne.Key9}
	for i, k := range keys {
		idx := i
		add(k, ctrl, func() { u.setActive(idx) })
	}
}

// closeActive closes the currently active tab.
func (u *UI) closeActive() {
	u.mu.Lock()
	idx := u.active
	u.mu.Unlock()
	u.closeTab(idx)
}
