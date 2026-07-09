package ui

import (
	"strconv"
	"strings"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/dialog"

	"tiramisu/internal/app"
)

// isBusy reports whether the tab has a run in flight.
func (c *chatPanel) isBusy() bool {
	c.tab.mu.Lock()
	defer c.tab.mu.Unlock()
	return c.tab.Status == StatusThink || c.tab.Status == StatusToolUse
}

// onSubmit is called by the input bar for a normal (non-command) message.
func (c *chatPanel) onSubmit(text string) {
	if c.tab.WorkDir == "" {
		c.pickWorkDirThen(func() { c.onSubmit(text) })
		return
	}
	busy := c.isBusy()
	images := c.pendingImages
	c.pendingImages = nil
	c.refreshAttachments()
	msg := c.tab.addMessage(&ChatMessage{Role: "user", Content: text, Images: images, Queued: busy})

	// Auto-name on the first user message.
	if c.countUserMessages() == 1 {
		c.tab.autoName(text)
		c.ui.refreshTabBar()
	}

	if busy {
		c.queue = append(c.queue, queuedMsg{text: text, images: images, msgID: msg.ID})
		c.markDirty()
		return
	}
	c.dispatch(text, images)
	c.markDirty()
}

// dispatch sends one message to the correct backend and flips the tab busy.
func (c *chatPanel) dispatch(text string, images []string) {
	c.beginRunStats()
	c.tab.setStatus(StatusThink)

	provider := c.tab.Provider
	if provider == "" {
		provider = "claude"
	}

	if provider != "claude" {
		hasAssistant := c.hasAssistantMessage()
		models := app.AgentModels{
			Model:  c.tab.Model,
			Worker: c.tab.WorkerModel,
			Vision: c.tab.VisionModel,
			Image:  c.tab.ImageModel,
			Video:  c.tab.VideoModel,
			Effort: c.tab.Effort,
		}
		var err error
		if hasAssistant {
			err = c.ui.app.AgentSend(c.tab.ID, provider, models, c.tab.WorkDir, text, images, c.tab.Mode)
		} else {
			err = c.ui.app.AgentStart(c.tab.ID, provider, models, c.tab.WorkDir, text, images, c.tab.Mode)
		}
		if err != nil {
			c.dispatchFailed(err)
		}
		return
	}

	// Claude CLI path.
	var err error
	if c.tab.SessionID != "" {
		if err = c.ui.app.SessionSend(c.tab.ID, text, c.tab.ProfileID, c.tab.Model, c.tab.Mode); err != nil {
			err = c.ui.app.SessionResume(c.tab.ID, c.tab.WorkDir, c.tab.SessionID, text, c.tab.ProfileID, c.tab.Model, c.tab.Mode)
		}
	} else {
		err = c.ui.app.SessionStart(c.tab.ID, c.tab.WorkDir, text, c.tab.ProfileID, c.tab.Model, c.tab.Mode)
	}
	if err != nil {
		c.dispatchFailed(err)
	}
}

func (c *chatPanel) dispatchFailed(err error) {
	c.tab.setStatus(StatusError)
	c.tab.addMessage(&ChatMessage{Role: "system", Content: "Error: " + err.Error()})
	c.markDirty()
}

// drainQueue sends the next queued follow-up when the tab goes idle. Holds on
// error so queued text stays visible for a later successful turn.
func (c *chatPanel) drainQueue() {
	c.tab.mu.Lock()
	status := c.tab.Status
	c.tab.mu.Unlock()
	if status == StatusError || len(c.queue) == 0 {
		return
	}
	next := c.queue[0]
	c.queue = c.queue[1:]
	// Unmark the queued flag on the message.
	c.tab.mu.Lock()
	for _, m := range c.tab.Messages {
		if m.ID == next.msgID {
			m.Queued = false
		}
	}
	c.tab.mu.Unlock()
	c.dispatch(next.text, next.images)
	c.markDirty()
}

// onCommand handles a slash command action (mirrors ChatPanel.vue handleCommand).
func (c *chatPanel) onCommand(action string) {
	switch action {
	case "clear":
		c.clearQueue()
		if c.tab.Provider == "" || c.tab.Provider == "claude" {
			// Dropping the session ID is what actually clears context here:
			// with it set, the next message would resume the old CLI session
			// and the model would still hold the whole conversation.
			_ = c.ui.app.SessionStop(c.tab.ID)
			c.tab.mu.Lock()
			c.tab.SessionID = ""
			c.tab.mu.Unlock()
		} else {
			_ = c.ui.app.AgentStop(c.tab.ID)
			_ = c.ui.app.DeleteAgentHistory(c.tab.ID)
		}
		c.tab.mu.Lock()
		c.tab.Messages = nil
		c.tab.ContextUsed = 0
		c.tab.ContextBudget = 0
		c.tab.StatsSent, c.tab.StatsRecv, c.tab.StatsRecvChar = 0, 0, 0
		c.tab.StatsEst = false
		c.tab.RunStartedAt, c.tab.RunElapsedMs = 0, 0
		c.tab.TotalCost = 0
		c.tab.WorkerActive = ""
		c.tab.Workers = nil
		c.tab.mu.Unlock()
		c.tab.setStatus(StatusIdle)
		c.ui.scheduleSave() // persist the dropped session id
		c.ui.do(c.refreshFull)
	case "stop":
		c.clearQueue()
		if c.tab.Provider == "" || c.tab.Provider == "claude" {
			_ = c.ui.app.SessionStop(c.tab.ID)
		} else {
			_ = c.ui.app.AgentStop(c.tab.ID)
		}
		c.tab.markRunElapsed()
		c.tab.setStatus(StatusIdle)
		c.markDirty()
	case "new":
		c.ui.addTab("chat", "", "")
	case "rename":
		c.ui.promptRenameActive()
	case "workdir":
		c.pickWorkDirThen(nil)
	case "sessions":
		if c.tab.Provider != "" && c.tab.Provider != "claude" {
			c.systemNote("/sessions browses Claude sessions — this tab runs " + c.tab.Provider + ".")
			return
		}
		c.ui.showClaudeSessionBrowser(c.tab)
	case "settings":
		c.ui.showSettings()
	case "debug":
		c.ui.showDebugLog()
	case "plan":
		c.toggleMode("plan")
	case "brainstorm":
		c.toggleMode("brainstorm")
	case "diff":
		c.showDiff()
	case "model":
		c.ui.showProviderModelDialog(c.tab, func() {})
	case "status":
		c.showStatus()
	case "help":
		c.showHelp()
	case "tools":
		infos := c.ui.app.ListProjectTools(c.tab.WorkDir)
		if len(infos) == 0 {
			c.systemNote("No project tools. The AI can create them with save_tool; they live in .tiramisu/tools/.")
			return
		}
		var b strings.Builder
		b.WriteString("Project tools (.tiramisu/tools):\n")
		for _, ti := range infos {
			switch {
			case ti.Err != "":
				b.WriteString("- ⚠ " + ti.Err + "\n")
			case ti.Trusted:
				b.WriteString("- `" + ti.Name + "` — " + ti.Description + "\n")
			default:
				b.WriteString("- `" + ti.Name + "` — " + ti.Description + " (untrusted)\n")
			}
		}
		c.systemNote(strings.TrimRight(b.String(), "\n"))
	case "skills":
		skills := c.ui.app.ListSkills(c.tab.WorkDir)
		if len(skills) == 0 {
			c.systemNote("No skills found. Drop markdown files into ~/.tiramisu/skills/ (global) or <project>/.tiramisu/skills/ (per project, trust-gated); invoke with /<name>.")
			return
		}
		var b strings.Builder
		b.WriteString("Available skills (invoke with /<name>, or the model loads them via the skill tool):\n")
		for _, s := range skills {
			b.WriteString("- `/" + s.Name + "` — " + s.Description + " (" + s.Source + ")\n")
		}
		c.systemNote(strings.TrimRight(b.String(), "\n"))
	case "compact":
		if c.tab.Provider == "" || c.tab.Provider == "claude" {
			c.systemNote("Claude tabs compact automatically; the CLI doesn't expose /compact in stream mode. Use /clear to reset.")
			return
		}
		if c.isBusy() {
			c.systemNote("Can't compact while a run is in progress.")
			return
		}
		// Progress and success notes arrive as agent "notice" events.
		go func() {
			if err := c.ui.app.CompactAgentHistory(c.tab.ID, c.tab.Provider, c.tab.Model, c.tab.WorkerModel); err != nil {
				c.systemNote("Compact failed: " + err.Error())
			}
		}()
	}
}

func (c *chatPanel) toggleMode(mode ConvMode) {
	if c.tab.Mode == mode {
		c.tab.Mode = "build"
	} else {
		c.tab.Mode = mode
	}
	c.systemNote("Switched to " + c.tab.Mode + " mode.")
}

func (c *chatPanel) showDiff() {
	if c.tab.WorkDir == "" {
		c.systemNote("No working directory set.")
		return
	}
	diff, err := c.ui.app.RunGitDiff(c.tab.WorkDir)
	if err != nil {
		c.systemNote("git diff failed: " + err.Error())
		return
	}
	if diff == "" {
		c.systemNote("No changes (working tree clean).")
		return
	}
	c.systemNote("```diff\n" + diff + "\n```")
}

func (c *chatPanel) showStatus() {
	c.tab.mu.Lock()
	lines := "Status: " + c.tab.Status +
		"\nWorkDir: " + c.tab.WorkDir +
		"\nProvider: " + orDefault(c.tab.Provider, "claude") +
		"\nModel: " + orDefault(c.tab.Model, "(default)") +
		"\nMode: " + c.tab.Mode +
		"\nMessages: " + strconv.Itoa(len(c.tab.Messages))
	c.tab.mu.Unlock()
	c.systemNote(lines)
}

func (c *chatPanel) showHelp() {
	var b string
	for _, cmd := range slashCommands {
		b += "- `" + cmd.Name + "` — " + cmd.Description + "\n"
	}
	c.systemNote("**Commands**\n" + b)
}

// --- run stats + helpers ---

func (c *chatPanel) beginRunStats() {
	c.tab.mu.Lock()
	c.tab.RunStartedAt = nowMs()
	c.tab.RunElapsedMs = 0
	c.tab.StatsSent = 0
	c.tab.StatsRecv = 0
	c.tab.StatsRecvChar = 0
	c.tab.StatsEst = false
	c.tab.Workers = nil // agents drawer shows the current run only
	c.tab.mu.Unlock()
}

func (c *chatPanel) countUserMessages() int {
	c.tab.mu.Lock()
	defer c.tab.mu.Unlock()
	n := 0
	for _, m := range c.tab.Messages {
		if m.Role == "user" {
			n++
		}
	}
	return n
}

func (c *chatPanel) hasAssistantMessage() bool {
	c.tab.mu.Lock()
	defer c.tab.mu.Unlock()
	for _, m := range c.tab.Messages {
		if m.Role == "assistant" {
			return true
		}
	}
	return false
}

func (c *chatPanel) clearQueue() {
	c.tab.mu.Lock()
	for _, m := range c.tab.Messages {
		m.Queued = false
	}
	c.tab.mu.Unlock()
	c.queue = nil
}

// pickWorkDirThen prompts for a working directory, then runs then().
func (c *chatPanel) pickWorkDirThen(then func()) {
	c.ui.pickFolder(func(path string) {
		if path == "" {
			return
		}
		c.tab.WorkDir = path
		c.ui.scheduleSave()
		if then != nil {
			then()
		}
	})
}

// restoreHistory loads persisted conversation for the tab on open.
func (c *chatPanel) restoreHistory() {
	var msgs []app.HistoryMessage
	var err error
	if c.tab.Provider != "" && c.tab.Provider != "claude" {
		msgs, err = c.ui.app.LoadAgentSessionHistory(c.tab.ID)
	} else if c.tab.SessionID != "" {
		msgs, err = c.ui.app.LoadSessionHistory(c.tab.SessionID, c.tab.WorkDir)
	}
	if err != nil || len(msgs) == 0 {
		return
	}
	var prompts []string
	for _, m := range msgs {
		cm := &ChatMessage{Role: m.Role, Content: m.Content, Images: m.Images, Videos: m.Videos}
		for _, tl := range m.Tools {
			cm.Tools = append(cm.Tools, ToolUse{ID: tl.ID, Name: tl.Name, Input: tl.Input, Output: tl.Output, HasOut: tl.Output != ""})
		}
		if m.Role == "user" {
			prompts = append(prompts, m.Content)
		}
		c.tab.addMessage(cm)
	}
	c.input.seedHistory(prompts)
	c.ui.do(c.refreshFull)
}

// promptRenameActive renames the active tab (used by the /rename command).
func (u *UI) promptRenameActive() {
	u.mu.Lock()
	idx := u.active
	u.mu.Unlock()
	u.promptRename(idx)
}

// pickFolder shows the native directory chooser and returns the selected path.
func (u *UI) pickFolder(onPick func(path string)) {
	d := dialog.NewFolderOpen(func(list fyne.ListableURI, err error) {
		if err != nil || list == nil {
			onPick("")
			return
		}
		onPick(list.Path())
	}, u.win)
	d.Resize(fyne.NewSize(700, 500))
	d.Show()
}
