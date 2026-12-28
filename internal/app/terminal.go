package app

import (
	"encoding/base64"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/aymanbagabas/go-pty"
)

// maxScrollbackBytes caps how much per-tab terminal scrollback we persist.
const maxScrollbackBytes = 256 * 1024

// PTYSession holds a single terminal session.
type PTYSession struct {
	id   string
	pty  pty.Pty
	cmd  *pty.Cmd
	done chan struct{}

	stream *termStream // its output, size and viewers (see termstream.go)

	scope    string      // systemd scope holding the process tree ("" if none)
	closing  atomic.Bool // we are tearing it down ourselves (not a crash/kill)
	waitOnce sync.Once   // cmd.Wait may be reached from the reader and closePTY
}

// wait reaps the process once, however many callers race to it.
func (s *PTYSession) wait() {
	s.waitOnce.Do(func() { _ = s.cmd.Wait() })
}

// pid is that of the program the terminal was started with; 0 if there is none.
func (s *PTYSession) pid() int {
	if s == nil || s.cmd == nil || s.cmd.Process == nil {
		return 0
	}
	return s.cmd.Process.Pid
}

// TerminalStart creates a new PTY session running the user's shell.
func (a *App) TerminalStart(sessionID string, cols, rows int, workDir string) error {
	shell := os.Getenv("SHELL")
	if shell == "" {
		shell = "/bin/bash"
	}
	return a.TerminalStartCmd(sessionID, cols, rows, workDir, []string{shell}, nil)
}

// TerminalStartCmd is TerminalStart generalized over the command: it runs argv
// (argv[0] + args) in the PTY instead of the login shell, with extraEnv appended
// to the environment. The editor tabs use this to host `nvim --listen <sock>`.
func (a *App) TerminalStartCmd(sessionID string, cols, rows int, workDir string, argv, extraEnv []string) error {
	if len(argv) == 0 {
		return fmt.Errorf("TerminalStartCmd: empty argv")
	}
	a.termMu.Lock()
	defer a.termMu.Unlock()

	if _, exists := a.terminals[sessionID]; exists {
		return fmt.Errorf("terminal session %s already exists", sessionID)
	}

	p, err := pty.New()
	if err != nil {
		return fmt.Errorf("failed to create pty: %w", err)
	}

	if err := p.Resize(cols, rows); err != nil {
		p.Close()
		return fmt.Errorf("failed to resize pty: %w", err)
	}

	cmd := p.Command(argv[0], argv[1:]...)
	cmd.Env = append(os.Environ(), "TERM=xterm-256color")
	cmd.Env = append(cmd.Env, extraEnv...)
	if workDir != "" {
		cmd.Dir = workDir
	}

	if err := cmd.Start(); err != nil {
		p.Close()
		return fmt.Errorf("failed to start %s: %w", argv[0], err)
	}
	// Own cgroup per tab, so memory pressure costs one tab, not the window.
	scope := ""
	if cmd.Process != nil {
		scope = isolateChild("terminal", sessionID, cmd.Process.Pid)
	}

	session := &PTYSession{
		id:     sessionID,
		pty:    p,
		cmd:    cmd,
		done:   make(chan struct{}),
		scope:  scope,
		stream: newTermStream(cols, rows),
	}
	a.terminals[sessionID] = session

	go a.readTerminalOutput(session)

	return nil
}

// TerminalInput writes what the user typed in this window to the PTY.
func (a *App) TerminalInput(sessionID string, base64Data string) error {
	data, err := base64.StdEncoding.DecodeString(base64Data)
	if err != nil {
		return fmt.Errorf("failed to decode input: %w", err)
	}
	return a.terminalInput(sessionID, LocalViewer, data)
}

// TerminalResize sets the size this window has room for. The PTY gets it while
// this window is in control (see termStream).
func (a *App) TerminalResize(sessionID string, cols, rows int) error {
	return a.terminalResize(sessionID, LocalViewer, cols, rows)
}

// TerminalStop closes and removes a PTY session.
func (a *App) TerminalStop(sessionID string) error {
	a.stagesClose(sessionID) // a stage belongs to the terminal that opened it
	a.checks.forget(sessionID)

	a.termMu.Lock()
	session, ok := a.terminals[sessionID]
	if ok {
		delete(a.terminals, sessionID)
	}
	a.termMu.Unlock()

	if !ok {
		return nil
	}

	return a.closePTY(session)
}

func (a *App) closePTY(session *PTYSession) error {
	// Kill the shell process explicitly — pty.Close() only sends SIGHUP
	// which the shell may ignore.
	session.closing.Store(true)
	if session.cmd != nil && session.cmd.Process != nil {
		_ = session.cmd.Process.Kill()
	}

	err := session.pty.Close()

	// Wait for the reader goroutine with a timeout
	select {
	case <-session.done:
	case <-time.After(3 * time.Second):
		log.Printf("terminal %s: timed out waiting for reader goroutine", session.id)
	}

	// Reap the process to avoid zombies
	if session.cmd != nil {
		session.wait()
	}

	return err
}

// reportTerminalDeath runs once the PTY has closed on its own. It reaps the
// process and, when systemd-oomd killed the tab to relieve memory pressure,
// emits "terminal:oom" so the UI can say so instead of the pane just vanishing.
func (a *App) reportTerminalDeath(session *PTYSession) {
	if session.closing.Load() || session.cmd == nil {
		return // our own teardown; closePTY reaps
	}
	// EOF means every process let go of the terminal, so the shell is dead or
	// about to be — but never let a straggler hold up the exit event.
	reaped := make(chan struct{})
	go func() {
		session.wait()
		close(reaped)
	}()
	select {
	case <-reaped:
	case <-time.After(2 * time.Second):
		return
	}
	if !session.closing.Load() && scopeOOMKilled(session.scope, session.cmd.ProcessState) {
		log.Printf("terminal %s: killed by systemd-oomd (memory pressure)", session.id)
		a.safeEmit("terminal:oom", session.id)
	}
	releaseScope(session.scope)
}

// scrollbackDir returns ~/.tiramisu/scrollback, creating it if needed.
func (a *App) scrollbackDir() (string, error) {
	cfgDir, err := a.configDir()
	if err != nil {
		return "", err
	}
	dir := filepath.Join(cfgDir, "scrollback")
	if err := os.MkdirAll(dir, 0755); err != nil {
		return "", err
	}
	return dir, nil
}

// scrollbackPath returns the on-disk path for a tab's scrollback snapshot, or an
// error if the tab ID is unsafe to use as a filename.
func (a *App) scrollbackPath(tabID string) (string, error) {
	if tabID == "" || strings.ContainsAny(tabID, "/\\") || strings.Contains(tabID, "..") {
		return "", fmt.Errorf("invalid tab id %q", tabID)
	}
	dir, err := a.scrollbackDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, tabID+".ansi"), nil
}

// TerminalSaveScrollback persists a serialized snapshot of a tab's terminal
// buffer. The newest data is kept; anything beyond maxScrollbackBytes is dropped
// from the front.
func (a *App) TerminalSaveScrollback(tabID string, base64Data string) error {
	path, err := a.scrollbackPath(tabID)
	if err != nil {
		return err
	}
	data, err := base64.StdEncoding.DecodeString(base64Data)
	if err != nil {
		return fmt.Errorf("failed to decode scrollback: %w", err)
	}
	if len(data) > maxScrollbackBytes {
		data = data[len(data)-maxScrollbackBytes:]
	}
	return os.WriteFile(path, data, 0644)
}

// TerminalLoadScrollback returns a tab's persisted scrollback snapshot,
// base64-encoded, or "" if none exists.
func (a *App) TerminalLoadScrollback(tabID string) (string, error) {
	path, err := a.scrollbackPath(tabID)
	if err != nil {
		return "", err
	}
	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return "", nil
		}
		return "", err
	}
	return base64.StdEncoding.EncodeToString(data), nil
}

// TerminalDeleteScrollback removes a tab's persisted scrollback snapshot.
func (a *App) TerminalDeleteScrollback(tabID string) error {
	path, err := a.scrollbackPath(tabID)
	if err != nil {
		return err
	}
	if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
		return err
	}
	return nil
}

// readTerminalOutput reads PTY output and emits events to the frontend. When
// the PTY closes (the shell or nvim exited), it emits "terminal:exit" so the UI
// can react (e.g. an editor tab showing a crash/restart banner). If the process
// was killed by systemd-oomd, "terminal:oom" is emitted first.
func (a *App) readTerminalOutput(session *PTYSession) {
	defer close(session.done)
	defer session.stream.close()
	defer a.safeEmit("terminal:exit", session.id)
	defer a.reportTerminalDeath(session)

	// Read in 32KB blocks to match the terminal widget's own read buffer.
	// The widget refreshes once per read that ends on a clean parse boundary,
	// and each refresh is a blocking main-thread render — so slicing nvim's
	// full-screen redraws (neo-tree/telescope especially) into 4KB chunks
	// forced ~8x more refreshes than necessary, the main cause of sluggish
	// redraws. One PTY read now maps to ~one widget refresh.
	buf := make([]byte, 32768)
	for {
		n, err := session.pty.Read(buf)
		if n > 0 {
			session.stream.append(buf[:n])
			encoded := base64.StdEncoding.EncodeToString(buf[:n])
			a.safeEmit("terminal:output", session.id, encoded)
		}
		if err != nil {
			if err != io.EOF {
				log.Printf("terminal read error (session %s): %v", session.id, err)
			}
			return
		}
	}
}
