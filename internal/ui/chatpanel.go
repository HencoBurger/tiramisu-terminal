package ui

import (
	"strings"
	"time"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/widget"

	"tiramisu/internal/app"
)

// chatPanel is the chat tab body: a header (provider/model/mode + meters), a
// scrolling message list, inline permission/ask forms, and an input bar. It
// subscribes to the tab's agent:event / session:event streams and applies the
// parsers under a refresh throttle.
type chatPanel struct {
	ui  *UI
	tab *TabState

	root      *fyne.Container
	list      *fyne.Container // VBox of msgView roots
	scroll    *container.Scroll
	views     []*msgView
	meterLbl  *widget.Label
	statusLbl *widget.Label
	formArea  *fyne.Container
	input     *chatInput

	unsub []func()

	// refresh throttle
	dirty    bool
	throttle *time.Timer

	queue         []queuedMsg
	pendingImages []string
}

type queuedMsg struct {
	text   string
	images []string
	msgID  string
}

func newChatPanel(u *UI, st *TabState) *chatPanel {
	c := &chatPanel{ui: u, tab: st}
	c.list = container.NewVBox()
	c.scroll = container.NewVScroll(c.list)
	c.formArea = container.NewVBox()

	c.meterLbl = widget.NewLabel("")
	c.meterLbl.Alignment = fyne.TextAlignTrailing
	c.statusLbl = widget.NewLabel("")

	header := container.NewBorder(nil, nil,
		c.buildHeaderLeft(), c.meterLbl, widget.NewLabel(""))

	c.input = newChatInput(u, chatInputCallbacks{
		submit:     c.onSubmit,
		command:    c.onCommand,
		attach:     func() { c.attachClipboardImage(true) },
		pasteImage: func() { c.attachClipboardImage(false) },
	})

	bottom := container.NewVBox(c.statusLbl, c.formArea, c.input.object())
	c.root = container.NewBorder(header, bottom, nil, nil, c.scroll)

	c.subscribe()
	c.restoreHistory()
	return c
}

func (c *chatPanel) Object() fyne.CanvasObject { return c.root }
func (c *chatPanel) onShow()                   { c.input.focusEntry() }
func (c *chatPanel) onHide()                   {}
func (c *chatPanel) persistState()             {}
func (c *chatPanel) focus()                    { c.input.focusEntry() }

func (c *chatPanel) onClose() {
	for _, u := range c.unsub {
		u()
	}
	if (c.tab.Provider == "" || c.tab.Provider == "claude") && c.tab.SessionID != "" {
		_ = c.ui.app.SessionStop(c.tab.ID)
	} else {
		_ = c.ui.app.AgentStop(c.tab.ID)
	}
}

// --- header ---

func (c *chatPanel) buildHeaderLeft() fyne.CanvasObject {
	modeSel := widget.NewSelect([]string{"build", "plan", "brainstorm"}, func(m string) {
		c.tab.Mode = m
		c.systemNote("Switched to " + m + " mode.")
	})
	modeSel.SetSelected(orDefault(c.tab.Mode, "build"))

	picker := newProviderModelButton(c.ui, c.tab)
	wd := widget.NewLabel(shortPath(c.tab.WorkDir))
	return container.NewHBox(picker, modeSel, wd)
}

// --- event subscription + throttled refresh ---

func (c *chatPanel) subscribe() {
	id := c.tab.ID
	c.unsub = append(c.unsub, c.ui.app.Bus.Subscribe("agent:event", func(args []any) {
		if len(args) != 2 {
			return
		}
		if tid, _ := args[0].(string); tid != id {
			return
		}
		ev, ok := args[1].(app.AgentEvent)
		if !ok {
			return
		}
		if applyAgentEvent(c.tab, ev, c) {
			c.markDirty()
		}
	}))
	c.unsub = append(c.unsub, c.ui.app.Bus.Subscribe("session:event", func(args []any) {
		if len(args) != 2 {
			return
		}
		if tid, _ := args[0].(string); tid != id {
			return
		}
		line, _ := args[1].(string)
		if applyClaudeEvent(c.tab, line, c) {
			c.markDirty()
		}
	}))
	c.unsub = append(c.unsub, c.ui.app.Bus.Subscribe("session:done", func(args []any) {
		if len(args) >= 1 {
			if tid, _ := args[0].(string); tid == id {
				c.tab.markRunElapsed()
				c.markDirty()
			}
		}
	}))
}

// markDirty coalesces refreshes to ~30fps on the UI goroutine.
func (c *chatPanel) markDirty() {
	c.tab.mu.Lock()
	if c.dirty {
		c.tab.mu.Unlock()
		return
	}
	c.dirty = true
	c.tab.mu.Unlock()
	c.throttle = time.AfterFunc(33*time.Millisecond, func() {
		c.tab.mu.Lock()
		c.dirty = false
		c.tab.mu.Unlock()
		c.ui.do(c.refresh)
	})
}

// refresh syncs the message widgets and meters. UI-goroutine only.
func (c *chatPanel) refresh() {
	c.tab.mu.Lock()
	msgs := append([]*ChatMessage{}, c.tab.Messages...)
	c.tab.mu.Unlock()

	label := c.assistantLabel()
	// Append views for new messages.
	for i := len(c.views); i < len(msgs); i++ {
		v := newMsgView(msgs[i], label)
		c.views = append(c.views, v)
		c.list.Add(v.object())
	}
	// Update the last couple of views (streaming content + tool outputs land there).
	for i := maxInt(0, len(c.views)-2); i < len(c.views); i++ {
		c.views[i].update()
	}
	c.list.Refresh()
	c.scroll.ScrollToBottom()
	c.updateMeters()
}

func (c *chatPanel) updateMeters() {
	c.tab.mu.Lock()
	used, budget := c.tab.ContextUsed, c.tab.ContextBudget
	sent, recv, recvChar := c.tab.StatsSent, c.tab.StatsRecv, c.tab.StatsRecvChar
	est := c.tab.StatsEst
	started, elapsed := c.tab.RunStartedAt, c.tab.RunElapsedMs
	status := c.tab.Status
	worker := c.tab.WorkerActive
	cost := c.tab.TotalCost
	c.tab.mu.Unlock()

	parts := []string{}
	if budget > 0 {
		parts = append(parts, "ctx "+fmtTokens(used)+"/"+fmtTokens(budget))
	}
	if started != 0 || elapsed > 0 {
		approx := ""
		if est {
			approx = "~"
		}
		recvTotal := recv + recvChar/4
		el := elapsed
		if status == StatusThink || status == StatusToolUse {
			el = nowMs() - started
		}
		parts = append(parts, approx+"↑"+fmtTokens(sent)+" "+approx+"↓"+fmtTokens(recvTotal)+" "+fmtElapsed(el))
	}
	if cost > 0 {
		parts = append(parts, "$"+trimCost(cost))
	}
	c.meterLbl.SetText(strings.Join(parts, "  ·  "))

	st := ""
	switch status {
	case StatusThink:
		st = "thinking…"
	case StatusToolUse:
		st = "working…"
	case StatusError:
		st = "error"
	}
	if worker != "" {
		st = worker
	}
	c.statusLbl.SetText(st)
}

// --- chatEffects (parser side effects) ---

func (c *chatPanel) permission(reqID, tool, input string) {
	c.ui.do(func() { c.showPermissionForm(reqID, tool, input) })
}
func (c *chatPanel) ask(reqID, payload string) {
	c.ui.do(func() { c.showAskForm(reqID, payload) })
}
func (c *chatPanel) clearPrompts() {
	c.ui.do(func() { c.formArea.RemoveAll(); c.formArea.Refresh() })
}
func (c *chatPanel) finished(status SessionStatus) {
	c.playDoneSound(status)
	c.ui.do(func() {
		c.drainQueue()
		if status == StatusDone {
			go c.revertIdleAfter(3 * time.Second)
		}
	})
}

func (c *chatPanel) revertIdleAfter(d time.Duration) {
	time.Sleep(d)
	c.tab.mu.Lock()
	if c.tab.Status == StatusDone {
		c.tab.Status = StatusIdle
	}
	c.tab.mu.Unlock()
	c.ui.do(c.updateMeters)
}

func (c *chatPanel) playDoneSound(status SessionStatus) {
	sound := c.tab.Sound
	if sound == "" {
		ec := c.ui.app.GetEffectiveConfig()
		sound = ec.DefaultSound
	}
	if sound != "" {
		_ = c.ui.app.PlaySound(sound)
	}
	if status == StatusError {
		_ = c.ui.app.Notify("Tiramisu", "A run failed in "+c.tab.Name)
	}
}

// --- helpers ---

func (c *chatPanel) assistantLabel() string {
	p := c.tab.Provider
	if p == "" || p == "claude" {
		return "Claude"
	}
	if c.tab.Model != "" {
		return c.tab.Model
	}
	return titleCase(p)
}

// attachClipboardImage pulls an image from the clipboard (via the pure-Go
// xclip/wl-paste helper) and stages it for the next message. It runs the shell
// probe off the UI goroutine so pasting never blocks. When announce is false
// (the Ctrl+V path) it stays silent if there's no image, so ordinary text
// pastes don't produce noise; the attach button passes true.
func (c *chatPanel) attachClipboardImage(announce bool) {
	go func() {
		dataURL, err := c.ui.app.GetClipboardImage()
		if err != nil || dataURL == "" {
			if announce {
				c.ui.do(func() { c.systemNote("No image found on the clipboard.") })
			}
			return
		}
		if c.tab.Provider == "" || c.tab.Provider == "claude" {
			if announce {
				c.ui.do(func() { c.systemNote("Images are only supported by Ollama/OpenRouter vision models, not Claude CLI.") })
			}
			return
		}
		c.ui.do(func() {
			c.pendingImages = append(c.pendingImages, dataURL)
			c.input.setAttachmentCount(len(c.pendingImages))
		})
	}()
}

func (c *chatPanel) systemNote(text string) {
	c.tab.addMessage(&ChatMessage{Role: "system", Content: text})
	c.markDirty()
}

func (c *chatPanel) refreshFull() {
	// Rebuild all views from scratch (used after history restore / clear).
	c.list.RemoveAll()
	c.views = nil
	c.refresh()
}

func maxInt(a, b int) int {
	if a > b {
		return a
	}
	return b
}

func shortPath(p string) string {
	if len(p) > 48 {
		return "…" + p[len(p)-47:]
	}
	return p
}

func trimCost(f float64) string {
	s := fmtFloat(f, 4)
	return s
}
