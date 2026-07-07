package ui

import (
	"strconv"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/dialog"
	"fyne.io/fyne/v2/widget"
)

// showClaudeSessionBrowser lists saved Claude CLI sessions and, on selection,
// binds the tab to that session id so the next message resumes it.
func (u *UI) showClaudeSessionBrowser(tab *TabState) {
	sessions, err := u.app.ListClaudeSessions()
	if err != nil {
		dialog.ShowError(err, u.win)
		return
	}
	if len(sessions) == 0 {
		dialog.ShowInformation("Sessions", "No saved Claude sessions found.", u.win)
		return
	}
	list := widget.NewList(
		func() int { return len(sessions) },
		func() fyne.CanvasObject { return widget.NewLabel("s") },
		func(i widget.ListItemID, o fyne.CanvasObject) {
			s := sessions[i]
			o.(*widget.Label).SetText(clip(s.FirstPrompt, 60) + "  (" + strconv.Itoa(s.MessageCount) + " msgs)")
		},
	)
	d := dialog.NewCustom("Resume a Claude session", "Cancel",
		container.NewGridWrap(fyne.NewSize(520, 380), list), u.win)
	list.OnSelected = func(i widget.ListItemID) {
		s := sessions[i]
		tab.mu.Lock()
		tab.SessionID = s.SessionID
		tab.WorkDir = s.ProjectDir
		tab.Provider = "claude"
		tab.mu.Unlock()
		u.scheduleSave()
		d.Hide()
		if cp := u.chatPanelFor(tab); cp != nil {
			cp.restoreHistory()
		}
	}
	d.Show()
}

// chatPanelFor returns the chat panel hosting a tab, if any.
func (u *UI) chatPanelFor(tab *TabState) *chatPanel {
	u.mu.Lock()
	defer u.mu.Unlock()
	for _, t := range u.tabs {
		if t.State == tab {
			if cp, ok := t.content.(*chatPanel); ok {
				return cp
			}
		}
	}
	return nil
}

func clip(s string, max int) string {
	if len(s) <= max {
		return s
	}
	return s[:max] + "…"
}
