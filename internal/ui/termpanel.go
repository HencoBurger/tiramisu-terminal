package ui

import (
	"encoding/base64"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"time"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/dialog"

	"tiramisu/internal/app"
)

// scrollbackEnabled is the kill-switch for best-effort scrollback replay.
// Raw-byte replay can garble full-screen apps (vim/htop), so it can be turned
// off wholesale.
var scrollbackEnabled = true

// maxRingBytes bounds the per-pane scrollback ring captured for replay.
const maxRingBytes = 256 * 1024

// notifyMinDuration is the minimum command runtime before a finished command
// lights the tab dot / notifies — quick commands stay silent.
const notifyMinDuration = 5 * time.Second

// terminalPanel is a shell tab: one or more split panes (each its own PTY),
// a scrollback viewer overlay, a multiline-paste guard, and command-finished
// notifications (via OSC 133 markers injected through PROMPT_COMMAND).
type terminalPanel struct {
	ui      *UI
	tab     *TabState
	root    *fyne.Container // stack: pane tree + scrollback overlay
	body    *fyne.Container // holds the rendered pane tree
	overlay *fyne.Container // scrollback viewer layer (hidden while live)

	mu        sync.Mutex
	panes     []*termPane
	tree      *paneNode
	paneSeq   int
	lastInput *termPane
	unsubExit func()
	unsubOOM  func()

	// restore spinner (atlas panes): shown if the first frame takes a beat.
	loading      fyne.CanvasObject
	loadStop     func()
	loadTimer    *time.Timer
	loadingArmed bool

	// Claude CLI tracking for the primary pane (see termclaude.go).
	claudeMu     sync.Mutex
	claudeStop   chan struct{}
	claudeClosed bool
	claudeBootAt time.Time
	claudeSeen   bool
	claudePID    int
	claudeName   string
	claudeStatus string // the CLI's last seen status; "" while none runs
}

// termPane is one shell inside a terminal tab, with per-pane paste-guard and
// command-notification state. The primary pane keeps the tab's ID (and with
// it scrollback persistence and InitialCommand); splits get "<tabID>/p<n>".
type termPane struct {
	panel *terminalPanel
	id    string
	// oomKilled: systemd-oomd killed this pane; it stays open showing a notice.
	oomKilled bool
	// Display backend: view (atlas renderer over a headless VT emulator) by
	// default, or bridge (PTY + fyne-io/terminal widget) when TIRAMISU_PTY is
	// set. Exactly one is non-nil. The atlas path handles scrollback (wheel),
	// selection/copy, guarded paste, and OSC-133; the separate scrollback-viewer
	// overlay remains PTY-only.
	bridge *ptyBridge
	view   *termView

	mu         sync.Mutex
	cmdStarted time.Time
	scanTail   []byte
}

// displayObject is the pane's on-screen widget for the layout tree.
func (p *termPane) displayObject() fyne.CanvasObject {
	if p.view != nil {
		return p.view
	}
	return newTermScrollProxy(p.bridge.term, p.onWheel)
}

func (p *termPane) startDisplay(boot func(cols, rows int)) {
	if p.view != nil {
		p.view.start(boot)
		return
	}
	p.bridge.start(boot)
}

func (p *termPane) focusDisplay() {
	if p.view != nil {
		p.panel.ui.win.Canvas().Focus(p.view)
		return
	}
	p.panel.ui.win.Canvas().Focus(p.bridge.term)
}

func (p *termPane) isFocused(foc fyne.Focusable) bool {
	if p.view != nil {
		return foc == fyne.Focusable(p.view)
	}
	return foc == fyne.Focusable(p.bridge.term)
}

func (p *termPane) closeDisplay() {
	if p.view != nil {
		p.view.close()
		return
	}
	p.bridge.close()
}

// writeDisplay injects bytes into the display (banners, scrollback replay):
// straight into the emulator on the atlas path, or the widget pipe on the PTY
// path.
func (p *termPane) writeDisplay(b []byte) {
	if p.view != nil {
		p.view.emWrite(b)
		p.view.scheduleRender()
		return
	}
	p.bridge.writePipe(b)
}

// snapshotRing returns the captured scrollback bytes for persistence.
func (p *termPane) snapshotRing() []byte {
	if p.view != nil {
		return p.view.snapshotRing()
	}
	return p.bridge.snapshotRing()
}

// paneNode is the split layout tree: a leaf (pane != nil) or a split node.
type paneNode struct {
	pane       *termPane
	horizontal bool // true: side-by-side (HSplit); false: stacked (VSplit)
	a, b       *paneNode
}

func newTerminalPanel(u *UI, st *TabState) *terminalPanel {
	t := &terminalPanel{ui: u, tab: st}
	st.mu.Lock()
	st.Dormant = true // until the first show boots the shell
	st.mu.Unlock()
	primary := t.newPane(st.ID)
	t.panes = []*termPane{primary}
	t.tree = &paneNode{pane: primary}
	t.overlay = container.NewStack()
	t.overlay.Hide()
	t.body = container.NewStack(t.renderNode(t.tree))
	t.root = container.NewStack(t.body, t.overlay)

	// A pane's process exiting (shell `exit`, crash) collapses that split.
	t.unsubExit = u.app.Bus.Subscribe("terminal:exit", func(args []any) {
		if len(args) != 1 {
			return
		}
		sid, _ := args[0].(string)
		u.do(func() { t.paneExited(sid) })
	})
	// Emitted just before terminal:exit when systemd-oomd killed the pane.
	t.unsubOOM = u.app.Bus.Subscribe("terminal:oom", func(args []any) {
		if len(args) != 1 {
			return
		}
		sid, _ := args[0].(string)
		u.do(func() { t.paneOOMKilled(sid) })
	})
	return t
}

func (t *terminalPanel) newPane(id string) *termPane {
	p := &termPane{panel: t, id: id}
	// The atlas renderer (VT emulator + glyph atlas) is the default; set
	// TIRAMISU_PTY=1 to fall back to the fyne-io/terminal widget (same flag the
	// editor uses).
	if os.Getenv("TIRAMISU_PTY") == "" {
		if v, err := newTermView(t.ui, id); err == nil {
			v.outputHook = p.scanOutput       // OSC-133 command markers
			v.onCmdStart = p.noteCommandStart // Enter / paste starts a command
			v.onInput = func() { t.setLastInput(p) }
			v.onEntered = p.recordEntered
			v.hidesInput = func() bool { return t.ui.app.TerminalHidesInput(id) }
			p.view = v
			return p
		} else {
			debugf("term %s: atlas view init failed, using PTY widget: %v", id, err)
		}
	}
	p.bridge = newPTYBridge(t.ui, id, scrollbackEnabled)
	p.bridge.input.onIntercept = p.intercept
	p.bridge.input.onEnter = p.noteCommandStart
	p.bridge.outputHook = p.scanOutput
	return p
}

// renderNode builds the widget tree for a layout node. Leaves are wrapped in
// a scroll proxy (the widget drops wheel events) so wheel-up opens scrollback.
func (t *terminalPanel) renderNode(n *paneNode) fyne.CanvasObject {
	if n.pane != nil {
		return n.pane.displayObject()
	}
	var sp *container.Split
	if n.horizontal {
		sp = container.NewHSplit(t.renderNode(n.a), t.renderNode(n.b))
	} else {
		sp = container.NewVSplit(t.renderNode(n.a), t.renderNode(n.b))
	}
	sp.SetOffset(0.5)
	return sp
}

// rerender swaps the body to the current layout tree. UI goroutine only.
func (t *terminalPanel) rerender() {
	t.body.Objects = []fyne.CanvasObject{t.renderNode(t.tree)}
	t.body.Refresh()
}

func (t *terminalPanel) Object() fyne.CanvasObject { return t.root }
func (t *terminalPanel) onHide()                   {}
func (t *terminalPanel) persistState()             { t.syncClaude(true) }

func (t *terminalPanel) onShow() {
	// Seeing the tab acknowledges a finished dot (a command's or Claude's).
	if s := t.tab.Status; s == StatusDone || s == StatusError {
		t.tab.setStatus(StatusIdle)
		t.ui.refreshTabBar()
	}
	t.tab.mu.Lock()
	woke := t.tab.Dormant
	t.tab.Dormant = false
	t.tab.mu.Unlock()
	if woke {
		t.ui.refreshTabBar()
	}
	t.mu.Lock()
	panes := append([]*termPane{}, t.panes...)
	arm := !t.loadingArmed
	t.loadingArmed = true
	t.mu.Unlock()

	// On the first show, arm a restore spinner over the primary atlas pane —
	// shown only if the first frame (shell prompt / restored scrollback) takes
	// more than a beat, hidden when it paints. Set onReady before startDisplay
	// so the first frame can't be missed.
	if arm {
		for _, p := range panes {
			if p.id == t.tab.ID && p.view != nil {
				p.view.onReady = t.finishLoading
				t.loadTimer = time.AfterFunc(150*time.Millisecond, func() { t.ui.do(t.showLoading) })
				break
			}
		}
	}
	for _, p := range panes {
		p.startDisplay(p.boot)
	}
}

// showLoading overlays a restore spinner on the terminal (UI goroutine).
func (t *terminalPanel) showLoading() {
	if t.loading != nil {
		return
	}
	t.loading, t.loadStop = newLoadingOverlay("Restoring terminal…")
	t.root.Add(t.loading)
	t.root.Refresh()
}

// finishLoading stops the delay timer and removes the spinner. Safe from any
// goroutine (onReady fires on the UI goroutine).
func (t *terminalPanel) finishLoading() {
	t.mu.Lock()
	if t.loadTimer != nil {
		t.loadTimer.Stop()
		t.loadTimer = nil
	}
	t.mu.Unlock()
	t.ui.do(func() {
		if t.loading != nil {
			if t.loadStop != nil {
				t.loadStop()
				t.loadStop = nil
			}
			t.root.Remove(t.loading)
			t.loading = nil
			t.root.Refresh()
		}
	})
}

func (t *terminalPanel) focus() {
	if p := t.activePane(); p != nil {
		p.focusDisplay()
	}
}

// activePane resolves which pane user actions target: the focused terminal,
// else the last pane that received input, else the first.
func (t *terminalPanel) activePane() *termPane {
	foc := t.ui.win.Canvas().Focused()
	t.mu.Lock()
	defer t.mu.Unlock()
	if foc != nil {
		for _, p := range t.panes {
			if p.isFocused(foc) {
				return p
			}
		}
	}
	if t.lastInput != nil {
		return t.lastInput
	}
	if len(t.panes) > 0 {
		return t.panes[0]
	}
	return nil
}

func (t *terminalPanel) setLastInput(p *termPane) {
	t.mu.Lock()
	t.lastInput = p
	t.mu.Unlock()
}

// split divides the active pane in two, booting a fresh shell in the new half.
func (t *terminalPanel) split(horizontal bool) {
	active := t.activePane()
	if active == nil {
		return
	}
	leaf := findLeaf(t.tree, active)
	if leaf == nil {
		return
	}
	t.mu.Lock()
	t.paneSeq++
	id := fmt.Sprintf("%s/p%d", t.tab.ID, t.paneSeq)
	t.mu.Unlock()
	np := t.newPane(id)
	t.mu.Lock()
	t.panes = append(t.panes, np)
	t.mu.Unlock()

	leaf.a = &paneNode{pane: leaf.pane}
	leaf.b = &paneNode{pane: np}
	leaf.pane = nil
	leaf.horizontal = horizontal
	t.rerender()
	np.startDisplay(np.boot)
	np.focusDisplay()
}

// closePane closes one pane and collapses its split; the last pane falls
// through to closing the whole tab (with its usual confirm).
func (t *terminalPanel) closePane(target *termPane) {
	if target == nil {
		return
	}
	t.mu.Lock()
	n := len(t.panes)
	t.mu.Unlock()
	if n <= 1 {
		t.ui.closeActive()
		return
	}
	t.removePane(target)
	target.closeDisplay()
	t.rerender()
	t.focus()
}

// paneExited handles a pane's process dying. UI goroutine (via u.do).
func (t *terminalPanel) paneExited(sid string) {
	t.mu.Lock()
	var target *termPane
	for _, p := range t.panes {
		if p.id == sid {
			target = p
			break
		}
	}
	n := len(t.panes)
	t.mu.Unlock()
	// Unknown id (another tab, or already closed) — or the only pane, where
	// the dead shell stays visible as before. A pane killed for memory also
	// stays, so its notice can be read.
	if target == nil || n <= 1 || target.oomKilled {
		return
	}
	t.removePane(target)
	target.closeDisplay()
	t.rerender()
	t.focus()
}

// oomNotice is printed in a pane that systemd-oomd killed. It first leaves any
// alt screen / mouse mode the dead program (Claude CLI) had on.
const oomNotice = restoreModeReset + "\r\n\x1b[1;31m■ Killed to free memory\x1b[0m\r\n" +
	"\x1b[31mThe system was running out of memory and stopped everything in this pane.\x1b[0m\r\n" +
	"\x1b[2mClose and reopen the tab to start again; a Claude session resumes where it left off.\x1b[0m\r\n"

// paneOOMKilled marks a pane the system killed under memory pressure: a notice
// in the pane, an error dot on the tab and a desktop notification (UI goroutine).
func (t *terminalPanel) paneOOMKilled(sid string) {
	t.mu.Lock()
	var target *termPane
	for _, p := range t.panes {
		if p.id == sid {
			target = p
			break
		}
	}
	t.mu.Unlock()
	if target == nil {
		return
	}
	target.oomKilled = true
	target.writeDisplay([]byte(oomNotice))
	t.tab.setStatus(StatusError)
	t.ui.refreshTabBar()
	t.ui.notify(t.tab, t.tab.Name+": killed to free memory")
}

func (t *terminalPanel) removePane(target *termPane) {
	t.mu.Lock()
	for i, p := range t.panes {
		if p == target {
			t.panes = append(t.panes[:i], t.panes[i+1:]...)
			break
		}
	}
	if t.lastInput == target {
		t.lastInput = nil
	}
	t.mu.Unlock()
	collapseLeaf(t.tree, target)
}

// findLeaf returns the layout node holding pane target.
func findLeaf(n *paneNode, target *termPane) *paneNode {
	if n == nil {
		return nil
	}
	if n.pane == target {
		return n
	}
	if r := findLeaf(n.a, target); r != nil {
		return r
	}
	return findLeaf(n.b, target)
}

// collapseLeaf removes target's leaf by replacing its parent split with the
// sibling subtree. Returns true once collapsed.
func collapseLeaf(n *paneNode, target *termPane) bool {
	if n == nil || n.pane != nil {
		return false
	}
	for _, pair := range []struct{ child, sib *paneNode }{{n.a, n.b}, {n.b, n.a}} {
		if pair.child != nil && pair.child.pane == target {
			*n = *pair.sib
			return true
		}
	}
	return collapseLeaf(n.a, target) || collapseLeaf(n.b, target)
}

func (t *terminalPanel) closeScrollback() {
	t.overlay.Hide()
	t.overlay.Objects = nil
	t.focus()
}

func (t *terminalPanel) onClose() {
	if t.unsubOOM != nil {
		t.unsubOOM()
	}
	if t.unsubExit != nil {
		t.unsubExit()
	}
	t.stopClaudeWatch()
	t.mu.Lock()
	panes := append([]*termPane{}, t.panes...)
	t.mu.Unlock()
	var ring []byte
	for _, p := range panes {
		if p.id == t.tab.ID {
			ring = p.snapshotRing() // only the primary pane persists
		}
		p.closeDisplay()
	}
	if scrollbackEnabled && len(ring) > 0 {
		_ = t.ui.app.TerminalSaveScrollback(t.tab.ID, base64.StdEncoding.EncodeToString(ring))
	}
}

// --- per-pane behavior ---

// restoreModeReset follows a scrollback replay. The replayed bytes re-apply
// whatever modes the program running at save time had on — Claude CLI leaves
// mouse tracking + SGR encoding on — but that program is gone and a fresh
// shell starts here, so the wheel typed `65;93;29M` reports at the prompt.
// Turned off: the alt screen (a save taken inside vim/less), mouse tracking
// and its encodings, focus events, bracketed paste, application cursor keys
// and keypad, plus a shown cursor and plain SGR.
const restoreModeReset = "\x1b[?1049l" + mouseModeReset +
	"\x1b[?1004l\x1b[?2004l\x1b[?1l\x1b>\x1b[?25h\x1b[0m"

// boot replays scrollback (primary only), starts the shell, and injects the
// tab's one-shot command (primary only).
func (p *termPane) boot(cols, rows int) {
	t := p.panel
	primary := p.id == t.tab.ID
	// A Claude CLI session was running here at the last save: reopen it
	// instead of replaying its screen (the CLI redraws its own history, so a
	// replay would only show it twice).
	resume := ""
	if primary && t.tab.InitialCommand == "" {
		resume = t.tab.ResumeCommand
	}
	if primary && scrollbackEnabled && resume == "" {
		if b64, err := t.ui.app.TerminalLoadScrollback(p.id); err == nil && b64 != "" {
			if data, err := base64.StdEncoding.DecodeString(b64); err == nil && len(data) > 0 {
				p.writeDisplay(data)
				p.writeDisplay([]byte(restoreModeReset + "\r\n\x1b[2m— restored —\x1b[0m\r\n"))
			}
		}
	}
	argv := p.resolveArgv()
	// bash picks up command-finished markers via PROMPT_COMMAND (a bashrc
	// that overwrites PROMPT_COMMAND silently disables notifications).
	var extraEnv []string
	if filepath.Base(argv[0]) == "bash" {
		extraEnv = append(extraEnv, `PROMPT_COMMAND=printf '\033]133;D;%s\007' "$?"`)
	}
	// Lets `tiramisu mcp`, run by the Claude CLI in here, reach this window.
	extraEnv = append(extraEnv, t.ui.app.StageEnv(p.id)...)
	extraEnv = append(extraEnv, t.ui.app.SecretEnv(t.ui.sessionOf(p.id), true)...)
	debugf("term %s boot cols=%d rows=%d argv=%v", p.id, cols, rows, argv)
	if err := t.ui.app.TerminalStartCmd(p.id, cols, rows, t.tab.WorkDir, argv, extraEnv); err != nil {
		p.writeDisplay([]byte("\r\n\x1b[31mfailed to start shell: " + err.Error() + "\x1b[0m\r\n"))
		return
	}
	if primary {
		cmd := orDefault(t.tab.InitialCommand, resume)
		t.tab.InitialCommand = ""
		if cmd != "" {
			_ = t.ui.app.TerminalInput(p.id, base64.StdEncoding.EncodeToString([]byte(cmd+"\n")))
		}
		t.startClaudeWatch()
	}
}

// resolveArgv maps the tab's shell profile to a command, falling back to the
// default shell when unset, deleted, or unparseable (with a dim banner so the
// fallback isn't silent).
func (p *termPane) resolveArgv() []string {
	fallback := []string{orDefault(os.Getenv("SHELL"), "/bin/bash")}
	name := p.panel.tab.ShellProfile
	if name == "" {
		return fallback
	}
	var found *app.ShellProfile
	for _, sp := range p.panel.ui.app.GetGlobalConfig().ShellProfiles {
		if sp.Name == name {
			found = &sp
			break
		}
	}
	if found == nil {
		p.writeDisplay([]byte("\x1b[2mshell profile \"" + name + "\" no longer exists — using default shell\x1b[0m\r\n"))
		return fallback
	}
	argv, err := app.SplitCommand(found.Command)
	if err != nil {
		p.writeDisplay([]byte("\x1b[2mshell profile \"" + name + "\": " + err.Error() + " — using default shell\x1b[0m\r\n"))
		return fallback
	}
	return argv
}

// onWheel opens the scrollback viewer for this pane's ring on wheel-up.
func (p *termPane) onWheel(up bool) {
	t := p.panel
	if !up || t.overlay.Visible() || p.bridge == nil {
		return
	}
	t.overlay.Objects = []fyne.CanvasObject{
		newScrollbackView(t.ui, p.bridge.snapshotRing(), t.closeScrollback),
	}
	t.overlay.Show()
	t.overlay.Refresh()
}

// intercept is the multiline-paste guard (runs on the widget's event
// goroutine — must not block). A multiline write is held and only delivered
// after the user confirms. It also tracks which pane last received input.
func (p *termPane) intercept(b []byte) bool {
	t := p.panel
	t.setLastInput(p)
	lines, multi := pasteInfo(b)
	if !multi || t.ui.app.GetGlobalConfig().DisablePasteWarning {
		return false
	}
	data := append([]byte{}, b...) // original bytes, bracketed wrappers intact
	t.ui.do(func() {
		dialog.NewConfirm("Paste",
			fmt.Sprintf("Paste %d lines into the terminal?", lines),
			func(ok bool) {
				if ok {
					_ = t.ui.app.TerminalInput(p.id, base64.StdEncoding.EncodeToString(data))
					p.noteCommandStart()
				}
				p.focusDisplay()
			}, t.ui.win).Show()
	})
	return true
}

// noteCommandStart marks "a command may be running" — Enter pressed or a
// multiline paste delivered. The OSC 133;D marker closes the interval.
func (p *termPane) noteCommandStart() {
	p.mu.Lock()
	p.cmdStarted = time.Now()
	p.mu.Unlock()
}

// scanOutput watches raw PTY output for command-finished markers (bus
// goroutine).
func (p *termPane) scanOutput(data []byte) {
	p.mu.Lock()
	exits, tail := scanOSC133D(p.scanTail, data)
	p.scanTail = tail
	started := p.cmdStarted
	if len(exits) > 0 {
		p.cmdStarted = time.Time{}
	}
	p.mu.Unlock()

	if len(exits) == 0 || started.IsZero() || time.Since(started) < notifyMinDuration {
		return
	}
	p.commandFinished(exits[len(exits)-1])
}

// commandFinished lights the tab dot and notifies — only when the tab isn't
// the one on screen (the user already saw it finish otherwise).
func (p *termPane) commandFinished(exit int) {
	t := p.panel
	if t.ui.app.GetGlobalConfig().DisableTermNotify {
		return
	}
	if active := t.ui.activeTab(); active != nil && active.State == t.tab {
		return
	}
	status := StatusDone
	msg := t.tab.Name + ": command finished"
	if exit != 0 {
		status = StatusError
		msg = fmt.Sprintf("%s: command failed (exit %d)", t.tab.Name, exit)
	}
	t.tab.setStatus(status)
	t.ui.do(t.ui.refreshTabBar)
	sound := t.tab.Sound
	if sound == "" {
		sound = t.ui.app.GetEffectiveConfig().DefaultSound
	}
	if sound != "" {
		_ = t.ui.app.PlaySound(sound)
	}
	t.ui.notify(t.tab, msg)
}
