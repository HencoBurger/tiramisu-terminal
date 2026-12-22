package ui

import "time"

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
	t.tab.mu.Lock()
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
	if changed && !fromSave {
		t.ui.scheduleSave()
	}
}
