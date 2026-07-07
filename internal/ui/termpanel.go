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

// maxRingBytes bounds the per-tab scrollback ring captured for replay.
const maxRingBytes = 256 * 1024

// notifyMinDuration is the minimum command runtime before a finished command
// lights the tab dot / notifies — quick commands stay silent.
const notifyMinDuration = 5 * time.Second

// terminalPanel is a shell tab: a PTY bridge plus best-effort scrollback,
// a multiline-paste guard, and command-finished notifications (via OSC 133
// markers injected through PROMPT_COMMAND).
type terminalPanel struct {
	ui      *UI
	tab     *TabState
	bridge  *ptyBridge
	root    fyne.CanvasObject
	overlay *fyne.Container // scrollback viewer layer (hidden while live)

	mu         sync.Mutex
	cmdStarted time.Time
	scanTail   []byte
}

func newTerminalPanel(u *UI, st *TabState) *terminalPanel {
	t := &terminalPanel{ui: u, tab: st}
	t.bridge = newPTYBridge(u, st.ID, scrollbackEnabled)
	t.bridge.input.onIntercept = t.interceptInput
	t.bridge.input.onEnter = t.noteCommandStart
	t.bridge.outputHook = t.scanOutput
	t.overlay = container.NewStack()
	t.overlay.Hide()
	// The widget drops wheel events; the proxy catches them so wheel-up can
	// open the scrollback viewer.
	t.root = container.NewStack(newTermScrollProxy(t.bridge.term, t.onWheel), t.overlay)
	return t
}

// onWheel opens the scrollback viewer on wheel-up over the live terminal.
func (t *terminalPanel) onWheel(up bool) {
	if !up || t.overlay.Visible() {
		return
	}
	t.overlay.Objects = []fyne.CanvasObject{
		newScrollbackView(t.ui, t.bridge.snapshotRing(), t.closeScrollback),
	}
	t.overlay.Show()
	t.overlay.Refresh()
}

func (t *terminalPanel) closeScrollback() {
	t.overlay.Hide()
	t.overlay.Objects = nil
	t.focus()
}

func (t *terminalPanel) Object() fyne.CanvasObject { return t.root }
func (t *terminalPanel) onHide()                   {}
func (t *terminalPanel) focus()                    { t.ui.win.Canvas().Focus(t.bridge.term) }
func (t *terminalPanel) persistState()             {}

func (t *terminalPanel) onShow() {
	// Seeing the tab acknowledges a finished-command dot.
	if s := t.tab.Status; s == StatusDone || s == StatusError {
		t.tab.setStatus(StatusIdle)
		t.ui.refreshTabBar()
	}
	t.bridge.start(t.boot)
}

// boot replays scrollback, starts the shell, and injects any one-shot command.
func (t *terminalPanel) boot(cols, rows int) {
	id := t.tab.ID
	if scrollbackEnabled {
		if b64, err := t.ui.app.TerminalLoadScrollback(id); err == nil && b64 != "" {
			if data, err := base64.StdEncoding.DecodeString(b64); err == nil && len(data) > 0 {
				t.bridge.writePipe(data)
				t.bridge.writePipe([]byte("\r\n\x1b[2m— restored —\x1b[0m\r\n"))
			}
		}
	}
	argv := t.resolveArgv()
	// bash picks up command-finished markers via PROMPT_COMMAND (a bashrc
	// that overwrites PROMPT_COMMAND silently disables notifications).
	var extraEnv []string
	if filepath.Base(argv[0]) == "bash" {
		extraEnv = append(extraEnv, `PROMPT_COMMAND=printf '\033]133;D;%s\007' "$?"`)
	}
	debugf("term %s boot cols=%d rows=%d argv=%v", id, cols, rows, argv)
	if err := t.ui.app.TerminalStartCmd(id, cols, rows, t.tab.WorkDir, argv, extraEnv); err != nil {
		t.bridge.writePipe([]byte("\r\n\x1b[31mfailed to start shell: " + err.Error() + "\x1b[0m\r\n"))
		return
	}
	if cmd := t.tab.InitialCommand; cmd != "" {
		t.tab.InitialCommand = ""
		_ = t.ui.app.TerminalInput(id, base64.StdEncoding.EncodeToString([]byte(cmd+"\n")))
	}
}

// resolveArgv maps the tab's shell profile to a command, falling back to the
// default shell when unset, deleted, or unparseable (with a dim banner so the
// fallback isn't silent).
func (t *terminalPanel) resolveArgv() []string {
	fallback := []string{orDefault(os.Getenv("SHELL"), "/bin/bash")}
	name := t.tab.ShellProfile
	if name == "" {
		return fallback
	}
	var found *app.ShellProfile
	for _, p := range t.ui.app.GetGlobalConfig().ShellProfiles {
		if p.Name == name {
			found = &p
			break
		}
	}
	if found == nil {
		t.bridge.writePipe([]byte("\x1b[2mshell profile \"" + name + "\" no longer exists — using default shell\x1b[0m\r\n"))
		return fallback
	}
	argv, err := app.SplitCommand(found.Command)
	if err != nil {
		t.bridge.writePipe([]byte("\x1b[2mshell profile \"" + name + "\": " + err.Error() + " — using default shell\x1b[0m\r\n"))
		return fallback
	}
	return argv
}

func (t *terminalPanel) onClose() {
	ring := t.bridge.snapshotRing()
	t.bridge.close()
	if scrollbackEnabled && len(ring) > 0 {
		_ = t.ui.app.TerminalSaveScrollback(t.tab.ID, base64.StdEncoding.EncodeToString(ring))
	}
}

// interceptInput is the multiline-paste guard (runs on the widget's event
// goroutine — must not block). A multiline write is held and only delivered
// after the user confirms.
func (t *terminalPanel) interceptInput(p []byte) bool {
	lines, multi := pasteInfo(p)
	if !multi || t.ui.app.GetGlobalConfig().DisablePasteWarning {
		return false
	}
	data := append([]byte{}, p...) // original bytes, bracketed wrappers intact
	t.ui.do(func() {
		dialog.NewConfirm("Paste",
			fmt.Sprintf("Paste %d lines into the terminal?", lines),
			func(ok bool) {
				if !ok {
					t.focus()
					return
				}
				_ = t.ui.app.TerminalInput(t.tab.ID, base64.StdEncoding.EncodeToString(data))
				t.noteCommandStart()
				t.focus()
			}, t.ui.win).Show()
	})
	return true
}

// noteCommandStart marks "a command may be running" — Enter pressed or a
// multiline paste delivered. The OSC 133;D marker closes the interval.
func (t *terminalPanel) noteCommandStart() {
	t.mu.Lock()
	t.cmdStarted = time.Now()
	t.mu.Unlock()
}

// scanOutput watches raw PTY output for command-finished markers (bus
// goroutine).
func (t *terminalPanel) scanOutput(data []byte) {
	t.mu.Lock()
	exits, tail := scanOSC133D(t.scanTail, data)
	t.scanTail = tail
	started := t.cmdStarted
	if len(exits) > 0 {
		t.cmdStarted = time.Time{}
	}
	t.mu.Unlock()

	if len(exits) == 0 || started.IsZero() || time.Since(started) < notifyMinDuration {
		return
	}
	t.commandFinished(exits[len(exits)-1])
}

// commandFinished lights the tab dot and notifies — only when the tab isn't
// the one on screen (the user already saw it finish otherwise).
func (t *terminalPanel) commandFinished(exit int) {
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
	_ = t.ui.app.Notify("Tiramisu", msg)
}
