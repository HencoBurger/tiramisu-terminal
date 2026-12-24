package ui

import (
	"time"

	"tiramisu/internal/app"
)

// claudePollInterval is how often a terminal tab checks which Claude CLI
// session is running in it.
const claudePollInterval = 2 * time.Second

// claudeResumeGrace is how long a restored tab's resume command survives
// without the CLI showing up (it is still starting) before it is dropped.
const claudeResumeGrace = 30 * time.Second

// startClaudeWatch begins tracking the Claude CLI in the primary pane. Called
// once the pane's shell is running.
func (t *terminalPanel) startClaudeWatch() {
	t.claudeMu.Lock()
	if t.claudeStop != nil || t.claudeClosed {
		t.claudeMu.Unlock()
		return
	}
	stop := make(chan struct{})
	t.claudeStop = stop
	t.claudeBootAt = time.Now()
	t.claudeMu.Unlock()

	go func() {
		tick := time.NewTicker(claudePollInterval)
		defer tick.Stop()
		for {
			select {
			case <-stop:
				return
			case <-tick.C:
				t.syncClaude(false)
			}
		}
	}()
}

// stopClaudeWatch ends tracking. It runs before the PTY is torn down so the
// CLI dying with the tab isn't mistaken for the user quitting it — the saved
// resume command must survive an app close.
func (t *terminalPanel) stopClaudeWatch() {
	t.claudeMu.Lock()
	defer t.claudeMu.Unlock()
	t.claudeClosed = true
	if t.claudeStop != nil {
		close(t.claudeStop)
		t.claudeStop = nil
	}
}

// syncClaude mirrors the Claude CLI running in the primary pane onto the tab:
//
//   - the tab remembers how to resume that session, so restoring the tab
//     reopens the conversation (see termPane.boot);
//   - a name the user gave the session (/rename, --name) becomes the tab name.
//     It is applied when it changes or a different CLI process appears, so a
//     tab renamed by hand afterwards keeps its name until then.
//
// Once the CLI is gone the resume command is dropped: a tab whose session the
// user quit restores as a plain shell. fromSave marks the call made while the
// tab is being persisted, which must not schedule another save.
func (t *terminalPanel) syncClaude(fromSave bool) {
	t.claudeMu.Lock()
	if t.claudeClosed || t.claudeStop == nil {
		t.claudeMu.Unlock()
		return
	}
	info, ok := t.ui.app.TerminalClaudeSession(t.tab.ID)
	changed, renamed := false, false
	prevStatus := t.claudeStatus
	t.claudeStatus = info.Status // "" when no CLI runs
	// Idle: every pane's shell sits at its prompt. A shell profile runs its
	// program as the pane's own process, so it has no children to go by.
	idle := false
	if t.tab.ShellProfile == "" {
		t.mu.Lock()
		ids := make([]string, 0, len(t.panes))
		for _, p := range t.panes {
			ids = append(ids, p.id)
		}
		t.mu.Unlock()
		idle = len(ids) > 0
		for _, id := range ids {
			if busy, known := t.ui.app.TerminalBusy(id); busy || !known {
				idle = false
				break
			}
		}
	}
	t.tab.mu.Lock()
	if t.tab.ShellIdle != idle {
		t.tab.ShellIdle = idle
		renamed = true // repaints the tab: idle tabs are dimmed
	}
	if t.tab.ClaudeLive != ok {
		t.tab.ClaudeLive = ok
		renamed = true // repaints the tab: it gains / loses the Claude icon
	}
	if ok {
		t.claudeSeen = true
		if cmd := info.ResumeCommand(); cmd != t.tab.ResumeCommand {
			t.tab.ResumeCommand = cmd
			changed = true
		}
		named := info.Name != "" && info.NameSource != "" && info.NameSource != "derived"
		fresh := info.PID != t.claudePID || info.Name != t.claudeName
		if named && fresh && info.Name != t.tab.Name {
			t.tab.Name = info.Name
			changed, renamed = true, true
		}
		t.claudePID, t.claudeName = info.PID, info.Name
	} else {
		t.claudePID, t.claudeName = 0, ""
		if t.tab.ResumeCommand != "" && (t.claudeSeen || time.Since(t.claudeBootAt) > claudeResumeGrace) {
			t.tab.ResumeCommand = ""
			changed = true
		}
	}
	t.tab.mu.Unlock()
	t.claudeMu.Unlock()

	if renamed {
		t.ui.do(t.ui.refreshTabBar)
	}
	if prevStatus != info.Status {
		t.claudeStatusChanged(prevStatus, info.Status)
	}
	if changed && !fromSave {
		t.ui.scheduleSave()
	}
}

// claudeTabStatus works out what a change in the CLI's status (prev → cur, ""
// meaning no CLI) does to its tab: the tab's new status and whether the change
// is worth a sound and a notification. onScreen says the user is looking at
// the tab, in which case a finished turn needs no dot and nothing is announced.
func claudeTabStatus(prev, cur string, tab SessionStatus, onScreen bool) (next SessionStatus, announce bool) {
	switch cur {
	case app.ClaudeBusy:
		return StatusThink, false
	case app.ClaudeWaiting:
		// Shown even on screen: it is the CLI's live state, not an event.
		return StatusWaiting, !onScreen
	case app.ClaudeIdle:
		if prev == app.ClaudeBusy && !onScreen {
			return StatusDone, true
		}
	}
	// Idle (or the CLI is gone): drop a status that was mirroring the CLI, but
	// leave a finished / failed dot for the user to see.
	if tab == StatusThink || tab == StatusWaiting {
		return StatusIdle, false
	}
	return tab, false
}

// claudeStatusChanged mirrors the CLI's status onto the tab's dot — working,
// waiting for the user, finished — and announces the two that want the user.
func (t *terminalPanel) claudeStatusChanged(prev, cur string) {
	active := t.ui.activeTab()
	onScreen := active != nil && active.State == t.tab
	t.tab.mu.Lock()
	old := t.tab.Status
	t.tab.mu.Unlock()
	next, announce := claudeTabStatus(prev, cur, old, onScreen)
	if next != old {
		t.tab.setStatus(next)
		t.ui.do(t.ui.refreshTabBar)
	}
	if !announce || t.ui.app.GetGlobalConfig().DisableTermNotify {
		return
	}
	msg := t.tab.Name + ": Claude finished"
	if next == StatusWaiting {
		msg = t.tab.Name + ": Claude is waiting for your input"
	}
	sound := t.tab.Sound
	if sound == "" {
		sound = t.ui.app.GetEffectiveConfig().DefaultSound
	}
	if sound != "" {
		_ = t.ui.app.PlaySound(sound)
	}
	t.ui.notify(t.tab, msg)
}
