package ui

import (
	"encoding/base64"
	"fmt"
	"os"
	"strings"
	"time"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/dialog"
	"fyne.io/fyne/v2/widget"

	"tiramisu/internal/app"
)

// claudePickerLimit caps how many recent sessions the picker lists.
const claudePickerLimit = 300

// showClaudeSessionPicker lists the Claude CLI sessions that are running or
// were used recently and opens the picked one in a terminal tab (started in
// the session's own folder, named after it). A session already open in a tab
// of this window just gets that tab focused.
func (u *UI) showClaudeSessionPicker() {
	var all, matches []app.ClaudeSessionEntry
	loading := true
	count := widget.NewLabel("Loading…")

	var list *widget.List
	list = widget.NewList(
		func() int { return len(matches) },
		func() fyne.CanvasObject {
			title := widget.NewLabelWithStyle("title", fyne.TextAlignLeading, fyne.TextStyle{Bold: true})
			title.Truncation = fyne.TextTruncateEllipsis
			sub := widget.NewLabel("sub")
			sub.Truncation = fyne.TextTruncateEllipsis
			sub.Importance = widget.LowImportance
			return container.NewVBox(title, sub)
		},
		func(i widget.ListItemID, o fyne.CanvasObject) {
			if i < 0 || i >= len(matches) {
				return
			}
			e := matches[i]
			box := o.(*fyne.Container)
			box.Objects[0].(*widget.Label).SetText(claudeEntryTitle(e))
			box.Objects[1].(*widget.Label).SetText(claudeEntrySubtitle(e, time.Now()))
		},
	)
	search := widget.NewEntry()
	search.SetPlaceHolder("Search by name, account or folder… (space-separated terms)")
	refresh := func() {
		matches = filterClaudeSessions(all, search.Text)
		list.UnselectAll()
		list.Refresh()
		list.ScrollToTop()
		switch {
		case loading:
			count.SetText("Loading…")
		case len(all) == 0:
			count.SetText("No sessions found")
		default:
			count.SetText(itoa(len(matches)) + " of " + itoa(len(all)))
		}
	}
	search.OnChanged = func(string) { refresh() }

	// Account filter: narrows the list to one Claude login.
	const allAccounts = "All accounts"
	account := widget.NewSelect([]string{allAccounts}, nil)
	account.SetSelected(allAccounts)
	baseFilter := refresh
	refresh = func() {
		baseFilter()
		if sel := account.Selected; sel != "" && sel != allAccounts {
			kept := matches[:0:0]
			for _, e := range matches {
				if e.Account == sel {
					kept = append(kept, e)
				}
			}
			matches = kept
			list.Refresh()
			if !loading && len(all) > 0 {
				count.SetText(itoa(len(matches)) + " of " + itoa(len(all)))
			}
		}
	}
	account.OnChanged = func(string) { refresh() }

	var d dialog.Dialog
	pick := func(e app.ClaudeSessionEntry) {
		d.Hide()
		u.openClaudeSession(e)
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
		container.NewBorder(nil, nil, account, count, search), nil, nil, nil,
		list,
	)
	d = dialog.NewCustom("Open a Claude session", "Cancel",
		container.NewGridWrap(fyne.NewSize(640, 460), content), u.win)
	d.Show()
	u.win.Canvas().Focus(search)

	go func() {
		sessions := u.app.ListResumableClaudeSessions(claudePickerLimit)
		u.do(func() {
			all, loading = sessions, false
			names := []string{allAccounts}
			have := map[string]bool{}
			for _, e := range sessions {
				if e.Account != "" && !have[e.Account] {
					have[e.Account] = true
					names = append(names, e.Account)
				}
			}
			account.Options = names
			account.Refresh()
			refresh()
		})
	}()
}

// openClaudeSession opens e in a terminal tab, or focuses the tab of this
// window that already has it. A session running somewhere else is only
// opened a second time after the user confirms.
func (u *UI) openClaudeSession(e app.ClaudeSessionEntry) {
	u.mu.Lock()
	open := -1
	for i, t := range u.tabs {
		t.State.mu.Lock()
		has := t.State.Type == "terminal" && strings.Contains(t.State.ResumeCommand, e.SessionID)
		t.State.mu.Unlock()
		if has {
			open = i
			break
		}
	}
	u.mu.Unlock()
	if open >= 0 {
		u.setActive(open)
		return
	}
	launch := func() {
		workDir := e.Cwd
		if st, err := os.Stat(workDir); err != nil || !st.IsDir() {
			workDir = ""
		}
		u.addTerminalTabWithCommand(workDir, claudeEntryTitle(e), e.ResumeCommand)
	}
	if !e.Active {
		launch()
		return
	}
	dialog.NewConfirm("Session is already running",
		fmt.Sprintf("%q is open in another terminal. Open it here as well?", claudeEntryTitle(e)),
		func(ok bool) {
			if ok {
				launch()
			}
		}, u.win).Show()
}

func claudeEntryTitle(e app.ClaudeSessionEntry) string {
	return clip(orDefault(e.Title, "(untitled)"), 80)
}

// claudeEntrySubtitle is the row's second line: running state, folder, age.
func claudeEntrySubtitle(e app.ClaudeSessionEntry, now time.Time) string {
	var parts []string
	if e.Active {
		state := "● running"
		if e.Status != "" {
			state += " (" + e.Status + ")"
		}
		parts = append(parts, state)
	}
	if e.Account != "" {
		parts = append(parts, e.Account)
	}
	if e.Cwd != "" {
		parts = append(parts, shortHome(e.Cwd))
	}
	parts = append(parts, relativeAge(now.Sub(e.LastModified)))
	return strings.Join(parts, "  ·  ")
}

// shortHome abbreviates the user's home directory to "~".
func shortHome(path string) string {
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return path
	}
	if path == home {
		return "~"
	}
	if strings.HasPrefix(path, home+"/") {
		return "~" + path[len(home):]
	}
	return path
}

// relativeAge renders a duration as "just now", "5 min ago", "3 h ago",
// "2 days ago".
func relativeAge(d time.Duration) string {
	switch {
	case d < time.Minute:
		return "just now"
	case d < time.Hour:
		return itoa(int(d/time.Minute)) + " min ago"
	case d < 24*time.Hour:
		return itoa(int(d/time.Hour)) + " h ago"
	case d < 48*time.Hour:
		return "yesterday"
	default:
		return itoa(int(d/(24*time.Hour))) + " days ago"
	}
}

// filterClaudeSessions keeps the sessions whose title, folder or id contain
// every term of q (case-insensitive, any order). An empty query keeps all.
func filterClaudeSessions(all []app.ClaudeSessionEntry, q string) []app.ClaudeSessionEntry {
	terms := strings.Fields(strings.ToLower(q))
	out := make([]app.ClaudeSessionEntry, 0, len(all))
	for _, e := range all {
		hay := strings.ToLower(e.Title + " " + e.Account + " " + e.Cwd + " " + e.SessionID)
		ok := true
		for _, t := range terms {
			if !strings.Contains(hay, t) {
				ok = false
				break
			}
		}
		if ok {
			out = append(out, e)
		}
	}
	return out
}

// claudeSessionForTab finds the Claude session a terminal tab is named after:
// the tab name must equal the session's name (case-insensitive). With several
// sessions of that name, one the user named beats a generated title, then the
// most recently used wins. Tabs that already run a Claude session don't match.
func (u *UI) claudeSessionForTab(st *TabState) (app.ClaudeSessionEntry, bool) {
	st.mu.Lock()
	name, typ, running := strings.TrimSpace(st.Name), st.Type, st.ResumeCommand != ""
	st.mu.Unlock()
	if typ != "terminal" || running || name == "" || isDefaultTabName(name) {
		return app.ClaudeSessionEntry{}, false
	}
	return matchClaudeSession(u.app.ListResumableClaudeSessions(claudePickerLimit), name)
}

// matchClaudeSession picks the entry titled name from a newest-first list.
func matchClaudeSession(all []app.ClaudeSessionEntry, name string) (app.ClaudeSessionEntry, bool) {
	var best app.ClaudeSessionEntry
	found := false
	for _, e := range all {
		if !strings.EqualFold(strings.TrimSpace(e.Title), name) {
			continue
		}
		if !found || (e.Named && !best.Named) {
			best, found = e, true
		}
	}
	return best, found
}

// resumeClaudeInTab reopens e inside an existing terminal tab: it switches to
// the tab and types the resume command (after a cd to the session's folder)
// into its shell. A session running elsewhere needs a confirm first.
func (u *UI) resumeClaudeInTab(tab *Tab, e app.ClaudeSessionEntry) {
	run := func() {
		cmd := e.ResumeCommand
		if st, err := os.Stat(e.Cwd); err == nil && st.IsDir() {
			cmd = "cd " + shellQuote(e.Cwd) + " && " + cmd
		}
		// A restored tab that was never shown has no shell yet: hand the
		// command to its boot instead.
		if err := u.app.TerminalInput(tab.State.ID, base64.StdEncoding.EncodeToString([]byte(cmd+"\n"))); err != nil {
			tab.State.InitialCommand = cmd
		}
		u.mu.Lock()
		idx := u.indexOfLocked(tab)
		u.mu.Unlock()
		if idx >= 0 {
			u.setActive(idx)
		}
	}
	if !e.Active {
		run()
		return
	}
	dialog.NewConfirm("Session is already running",
		fmt.Sprintf("%q is open in another terminal. Open it here as well?", claudeEntryTitle(e)),
		func(ok bool) {
			if ok {
				run()
			}
		}, u.win).Show()
}

func shellQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// newClaudeMenuItem is the "+" menu's New Claude Session entry: it opens a
// terminal tab running the CLI, with one submenu entry per account when
// there are several (Settings → Claude accounts, plus detected ones).
func (u *UI) newClaudeMenuItem() *fyne.MenuItem {
	accounts := u.app.ClaudeAccounts()
	start := func(acc app.ClaudeAccount) func() {
		return func() { u.addTerminalTabWithCommand("", "", acc.StartCommand) }
	}
	if len(accounts) <= 1 {
		acc := app.ClaudeAccount{StartCommand: "claude"}
		if len(accounts) == 1 {
			acc = accounts[0]
		}
		return fyne.NewMenuItem("New Claude Session", start(acc))
	}
	item := fyne.NewMenuItem("New Claude Session", nil)
	var sub []*fyne.MenuItem
	for _, acc := range accounts {
		sub = append(sub, fyne.NewMenuItem(acc.Name, start(acc)))
	}
	item.ChildMenu = fyne.NewMenu("", sub...)
	return item
}
