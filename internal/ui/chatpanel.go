package ui

import (
	"fmt"
	"strings"
	"sync"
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

	root   *fyne.Container
	list   *fyne.Container // VBox of msgView roots (the windowed slice)
	scroll *container.Scroll
	center *fyne.Container // stack: scroll, or scroll+agents drawer split
	views  []*msgView

	// Windowed rendering: only messages[windowStart:] are realized as views;
	// a "Show earlier" button reveals older ones. Bounds realized widgets so
	// restoring a long conversation stays fast. needsRebuild forces a full
	// window re-render (after clear/restore or a windowStart change).
	windowStart  int
	needsRebuild bool
	meterLbl     *widget.Label
	statusLbl    *widget.Label
	wdLabel      *widget.Label // header work dir; updated when /workdir picks a new one
	formArea     *fyne.Container
	input        *chatInput

	// agents drawer (see subagents.go)
	agentsBtn     *widget.Button
	drawerOpen    bool
	drawerBox     fyne.CanvasObject
	workerList    *widget.List
	workerTitle   *widget.Label
	workerBody    *widget.Label
	drawerWorkers []WorkerInfo
	selWorker     int

	unsub []func()

	// refresh throttle
	dirty    bool
	throttle *time.Timer

	// busy-state animation: a ticker that runs while the tab has AI activity,
	// cycling the status dots and easing the displayed token counts toward
	// the real ones so they visibly count up.
	animMu     sync.Mutex
	animOn     bool
	animClosed bool
	animTick   int
	dispSent   float64
	dispRecv   float64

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
	c.statusLbl.Hide() // shown by updateMeters only while there's a status
	c.selWorker = -1
	c.agentsBtn = widget.NewButton("agents", c.toggleAgentsDrawer)
	c.agentsBtn.Importance = widget.LowImportance
	c.agentsBtn.Hide()

	old := widget.NewLabel("Chat tabs are deprecated: new tabs are terminals, where you can run claude.")
	old.Importance = widget.LowImportance
	old.Truncation = fyne.TextTruncateEllipsis
	header := container.NewVBox(headerBar(container.NewBorder(nil, nil,
		c.buildHeaderLeft(), container.NewHBox(c.meterLbl, c.agentsBtn), widget.NewLabel(""))), old)

	c.input = newChatInput(u, chatInputCallbacks{
		submit:  c.onSubmit,
		command: c.onCommand,
		entered: func(text string) {
			go u.app.RecordInput(app.InputChat, c.tab.ID, text, c.tab.WorkDir, time.Now())
		},
		attach:     func() { c.attachClipboardImage(true) },
		pasteImage: func() { c.attachClipboardImage(false) },
		stop: func() {
			c.onCommand("stop")
			c.systemNote("Run cancelled.")
		},
		skills: func() []app.Skill { return c.ui.app.ListSkills(c.tab.WorkDir) },
	})

	bottom := container.NewVBox(c.statusLbl, c.formArea, c.input.object())
	c.center = container.NewStack(c.scroll)
	c.root = container.NewBorder(header, bottom, nil, nil, c.center)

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
	c.animMu.Lock()
	c.animClosed = true
	c.animMu.Unlock()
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
	c.wdLabel = widget.NewLabel(shortPath(c.tab.WorkDir))
	return container.NewHBox(picker, modeSel, c.wdLabel)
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
// chatWindow is how many trailing messages are realized by default; "Show
// earlier" reveals chatWindow more each click.
const chatWindow = 40

func (c *chatPanel) refresh() {
	c.tab.mu.Lock()
	msgs := append([]*ChatMessage{}, c.tab.Messages...)
	c.tab.mu.Unlock()

	// Autoscroll only when the user is already at the bottom — checked before
	// adding content, so scrolling up to read history isn't yanked back down.
	stick := c.nearBottom()

	// Clamp the window; a shrink (clear) or out-of-range start forces rebuild.
	if c.windowStart > len(msgs) {
		c.windowStart = maxInt(0, len(msgs)-chatWindow)
		c.needsRebuild = true
	}
	if len(msgs) < c.windowStart+len(c.views) {
		c.needsRebuild = true
	}

	if c.needsRebuild {
		c.rebuildWindow(msgs)
		c.needsRebuild = false
		if stick {
			c.scroll.ScrollToBottom()
		}
		c.updateMeters()
		return
	}

	// Incremental: append views for new messages at the bottom (windowStart
	// unchanged). container.Add lays out the list.
	def := c.ui.app.GetGlobalConfig().PlainChatText
	label := c.assistantLabel()
	added := false
	for i := c.windowStart + len(c.views); i < len(msgs); i++ {
		v := newMsgView(msgs[i], label, resolvePlain(msgs[i], def))
		c.views = append(c.views, v)
		c.list.Add(v.object())
		added = true
	}
	// Update only the last couple of views (streaming content + tool outputs
	// land there); each refreshes its own body.
	for i := maxInt(0, len(c.views)-2); i < len(c.views); i++ {
		c.views[i].update()
	}
	// Reflow for the grown tail card WITHOUT c.list.Refresh(): Container.Refresh
	// deep-refreshes every child, and RichText.Refresh re-wraps its text every
	// time, so a full refresh re-wraps every message in the conversation on
	// each ~30fps streaming frame. This is the scroller's own layout formula —
	// it repositions items from their (mostly cached) MinSizes and skips the
	// re-render. Adds already laid out via container.Add.
	if !added {
		c.list.Resize(c.list.MinSize().Max(c.scroll.Size()))
	}
	if stick {
		c.scroll.ScrollToBottom()
	}
	c.updateMeters()
}

// rebuildWindow re-renders the visible window from scratch: an optional "Show
// earlier" button, then a view per message in messages[windowStart:].
func (c *chatPanel) rebuildWindow(msgs []*ChatMessage) {
	c.list.RemoveAll()
	c.views = c.views[:0]
	if c.windowStart < 0 {
		c.windowStart = 0
	}
	def := c.ui.app.GetGlobalConfig().PlainChatText
	label := c.assistantLabel()
	if c.windowStart > 0 {
		c.list.Add(c.earlierButton(c.windowStart))
	}
	for i := c.windowStart; i < len(msgs); i++ {
		v := newMsgView(msgs[i], label, resolvePlain(msgs[i], def))
		c.views = append(c.views, v)
		c.list.Add(v.object())
	}
}

// earlierButton reveals the previous chatWindow messages when tapped.
func (c *chatPanel) earlierButton(hidden int) fyne.CanvasObject {
	b := widget.NewButton(fmt.Sprintf("Show earlier messages (%d)", hidden), func() {
		c.windowStart = maxInt(0, c.windowStart-chatWindow)
		c.needsRebuild = true
		c.refresh()
	})
	b.Importance = widget.LowImportance
	return container.NewCenter(b)
}

// resolvePlain returns a message's effective plain-text setting, seeding it
// from the global default on first use so a per-message toggle survives the
// window rebuilds.
func resolvePlain(m *ChatMessage, def bool) bool {
	if !m.PlainSet {
		m.Plain = def
		m.PlainSet = true
	}
	return m.Plain
}

// nearBottom reports whether the scroll is within a screen-edge threshold of
// the bottom (or the content fits without scrolling).
func (c *chatPanel) nearBottom() bool {
	return nearBottomAt(c.scroll.Content.Size().Height, c.scroll.Size().Height, c.scroll.Offset.Y)
}

// autoScrollSlack is how close to the bottom counts as "stuck to the bottom"
// for autoscroll — roughly one short message.
const autoScrollSlack = 120

func nearBottomAt(contentH, viewH, offsetY float32) bool {
	if contentH <= viewH {
		return true
	}
	return contentH-(offsetY+viewH) < autoScrollSlack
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
	activeW, totalW := 0, len(c.tab.Workers)
	for _, w := range c.tab.Workers {
		if w.Status == "running" {
			activeW++
		}
	}
	c.tab.mu.Unlock()

	busy := status == StatusThink || status == StatusToolUse || worker != ""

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
		if busy {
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
		st = "thinking"
	case StatusToolUse:
		st = "working"
	case StatusError:
		st = "error"
	}
	if worker != "" {
		st = worker
	}
	if busy {
		c.animMu.Lock()
		st += strings.Repeat(".", 1+(c.animTick/3)%3)
		ds, dr := int(c.dispSent), int(c.dispRecv)
		c.animMu.Unlock()
		if ds > 0 || dr > 0 {
			st += "   ↑ " + fmtTokens(ds) + "  ↓ " + fmtTokens(dr)
		}
		c.ensureAnim()
	}
	// An empty label still reserves a row — hide it so the input sits snug
	// against the message list when there's no status to show.
	if st == "" {
		c.statusLbl.Hide()
	} else {
		c.statusLbl.SetText(st)
		c.statusLbl.Show()
	}
	c.input.setBusy(busy)
	c.updateAgentsButton(activeW, totalW)
}

// ensureAnim starts the busy animation ticker if it isn't already running.
func (c *chatPanel) ensureAnim() {
	c.animMu.Lock()
	defer c.animMu.Unlock()
	if c.animOn || c.animClosed {
		return
	}
	c.animOn = true
	go c.animLoop()
}

// animLoop drives the status dots, the counting-up token numbers, and the
// live elapsed time while the tab is busy, then stops itself.
func (c *chatPanel) animLoop() {
	tick := time.NewTicker(100 * time.Millisecond)
	defer tick.Stop()
	for range tick.C {
		c.tab.mu.Lock()
		status, worker := c.tab.Status, c.tab.WorkerActive
		sent := float64(c.tab.StatsSent)
		recv := float64(c.tab.StatsRecv + c.tab.StatsRecvChar/4)
		c.tab.mu.Unlock()

		busy := status == StatusThink || status == StatusToolUse || worker != ""
		c.animMu.Lock()
		if !busy || c.animClosed {
			c.animOn = false
			c.dispSent, c.dispRecv = sent, recv
			closed := c.animClosed
			c.animMu.Unlock()
			if !closed {
				c.ui.do(c.updateMeters)
			}
			return
		}
		c.animTick++
		c.dispSent = easeCount(c.dispSent, sent)
		c.dispRecv = easeCount(c.dispRecv, recv)
		c.animMu.Unlock()
		c.ui.do(c.updateMeters)
	}
}

// easeCount moves a displayed count toward its target: 15% of the gap per
// tick with a floor of 1, so numbers roll up quickly then settle. A lower
// target (stats reset for a new run) snaps immediately.
func easeCount(disp, target float64) float64 {
	if target <= disp {
		return target
	}
	step := (target - disp) * 0.15
	if step < 1 {
		step = 1
	}
	if disp+step > target {
		return target
	}
	return disp + step
}

// --- chatEffects (parser side effects) ---

func (c *chatPanel) permission(reqID, tool, input string) {
	c.ui.do(func() { c.showPermissionForm(reqID, tool, input) })
}
func (c *chatPanel) trust(reqID, summary string) {
	c.ui.do(func() { c.showTrustForm(reqID, summary) })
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
		c.ui.notify(c.tab, "A run failed in "+c.tab.Name)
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
			c.refreshAttachments()
		})
	}()
}

// refreshAttachments re-renders the staged-image strip; the ✕ on each
// thumbnail removes that image. UI goroutine only.
func (c *chatPanel) refreshAttachments() {
	c.input.setAttachments(c.pendingImages, func(i int) {
		if i < len(c.pendingImages) {
			c.pendingImages = append(c.pendingImages[:i], c.pendingImages[i+1:]...)
		}
		c.refreshAttachments()
	})
}

func (c *chatPanel) systemNote(text string) {
	c.tab.addMessage(&ChatMessage{Role: "system", Content: text})
	c.markDirty()
}

func (c *chatPanel) refreshFull() {
	// Rebuild from scratch (after history restore / clear), windowed to the
	// last chatWindow messages so a long restored conversation stays fast.
	c.tab.mu.Lock()
	n := len(c.tab.Messages)
	c.tab.mu.Unlock()
	c.windowStart = maxInt(0, n-chatWindow)
	c.needsRebuild = true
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
