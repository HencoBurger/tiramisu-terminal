package app

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
)

// TermClaudeInfo describes the Claude CLI running inside a terminal PTY.
type TermClaudeInfo struct {
	PID       int
	SessionID string
	// Name is the session's display name; NameSource says where it came from
	// ("user" after /rename or --name, "derived" for the auto-generated one).
	Name       string
	NameSource string
	// Status is what the CLI says it is doing: ClaudeBusy while a turn runs,
	// ClaudeWaiting while it is blocked on the user (a permission prompt, a
	// question), ClaudeIdle otherwise. Empty if the record carries none
	// (older CLIs).
	Status string
	// Env holds the KEY=VALUE overrides (HOME, CLAUDE_CONFIG_DIR) the CLI ran
	// with that differ from this app's own environment — needed to find the
	// same session store again when resuming.
	Env []string
}

// The CLI's own status words, as written to its session record.
const (
	ClaudeBusy    = "busy"
	ClaudeIdle    = "idle"
	ClaudeWaiting = "waiting"
)

var claudeSessionIDRe = regexp.MustCompile(`^[0-9a-fA-F-]{8,64}$`)

// ResumeCommand is the shell command that reopens this session, or "" when
// the session id isn't safe to type into a shell.
func (i TermClaudeInfo) ResumeCommand() string {
	if !claudeSessionIDRe.MatchString(i.SessionID) {
		return ""
	}
	cmd := "claude --resume " + i.SessionID
	if len(i.Env) == 0 {
		return cmd
	}
	parts := []string{"env"}
	for _, kv := range i.Env {
		parts = append(parts, shellQuote(kv))
	}
	return strings.Join(parts, " ") + " " + cmd
}

func shellQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// TerminalClaudeSession reports the Claude CLI running under the given
// terminal's shell, if any. The CLI registers every live process in
// <config dir>/sessions/<pid>.json (session id, name); this walks the PTY's
// process tree and returns the first descendant that has such a record.
// Linux only (reads /proc) — elsewhere it simply reports nothing.
func (a *App) TerminalClaudeSession(termID string) (TermClaudeInfo, bool) {
	a.termMu.RLock()
	session, ok := a.terminals[termID]
	a.termMu.RUnlock()
	if !ok || session.cmd == nil || session.cmd.Process == nil {
		return TermClaudeInfo{}, false
	}
	children := sharedProcChildren()
	if children == nil {
		return TermClaudeInfo{}, false
	}
	// Breadth-first, so the CLI the user started wins over anything it spawned.
	queue := []int{session.cmd.Process.Pid}
	seen := map[int]bool{}
	for len(queue) > 0 {
		pid := queue[0]
		queue = queue[1:]
		if seen[pid] {
			continue
		}
		seen[pid] = true
		if info, ok := claudeSessionForPID(pid); ok {
			return info, true
		}
		queue = append(queue, children[pid]...)
	}
	return TermClaudeInfo{}, false
}

// TerminalBusy reports whether the given terminal's shell has anything running
// under it — a foreground program, a background job. known is false when that
// can't be told (no such terminal, no /proc).
func (a *App) TerminalBusy(termID string) (busy, known bool) {
	a.termMu.RLock()
	session, ok := a.terminals[termID]
	a.termMu.RUnlock()
	if !ok || session.cmd == nil || session.cmd.Process == nil {
		return false, false
	}
	children := sharedProcChildren()
	if children == nil {
		return false, false
	}
	return len(children[session.cmd.Process.Pid]) > 0, true
}

// TerminalDir is the folder a terminal is in: that of the Claude CLI running
// there, else of its shell. "" if that can't be told.
func (a *App) TerminalDir(termID string) string {
	pid := 0
	if c, ok := a.TerminalClaudeSession(termID); ok {
		pid = c.PID
	} else {
		a.termMu.RLock()
		if s := a.terminals[termID]; s != nil && s.cmd != nil && s.cmd.Process != nil {
			pid = s.cmd.Process.Pid
		}
		a.termMu.RUnlock()
	}
	if pid == 0 {
		return ""
	}
	dir, _ := os.Readlink("/proc/" + strconv.Itoa(pid) + "/cwd")
	return dir
}

// TabsMemory reports the memory, in bytes, held by the process trees of the
// given tabs. ok is false when it can't be measured (see tabsMemory).
func (a *App) TabsMemory(tabIDs []string) (int64, bool) { return tabsMemory(tabIDs) }

// procScanMaxAge is how long one scan of /proc serves every terminal tab.
// Each tab polls for its Claude CLI on its own timer; without this a window
// with a dozen terminals walked the whole process table a dozen times per
// poll. A slightly stale tree only delays noticing a CLI that just started.
const procScanMaxAge = 2 * time.Second

var procScan struct {
	mu       sync.Mutex
	at       time.Time
	children map[int][]int
}

// sharedProcChildren is procChildren, scanned at most once per
// procScanMaxAge. The map is shared: callers must not modify it.
func sharedProcChildren() map[int][]int {
	procScan.mu.Lock()
	defer procScan.mu.Unlock()
	if procScan.children == nil || time.Since(procScan.at) >= procScanMaxAge {
		procScan.children = procChildren()
		procScan.at = time.Now()
	}
	return procScan.children
}

// procChildren maps each pid to its child pids from /proc/*/stat, or nil when
// /proc isn't available.
func procChildren() map[int][]int {
	entries, err := os.ReadDir("/proc")
	if err != nil {
		return nil
	}
	out := map[int][]int{}
	for _, e := range entries {
		pid, err := strconv.Atoi(e.Name())
		if err != nil {
			continue
		}
		stat, err := os.ReadFile("/proc/" + e.Name() + "/stat")
		if err != nil {
			continue
		}
		if ppid, ok := parseStatPPID(stat); ok {
			out[ppid] = append(out[ppid], pid)
		}
	}
	return out
}

// parseStatPPID pulls the parent pid out of a /proc/<pid>/stat line. The
// command name (field 2) may itself contain spaces and parentheses, so the
// fields are counted from the last ')'.
func parseStatPPID(stat []byte) (int, bool) {
	i := bytes.LastIndexByte(stat, ')')
	if i < 0 {
		return 0, false
	}
	fields := strings.Fields(string(stat[i+1:]))
	if len(fields) < 2 {
		return 0, false
	}
	ppid, err := strconv.Atoi(fields[1])
	return ppid, err == nil
}

// claudeSessionForPID reads the CLI's session record for pid, looking in the
// config dir that process itself uses (it may run with its own HOME or
// CLAUDE_CONFIG_DIR).
func claudeSessionForPID(pid int) (TermClaudeInfo, bool) {
	store, ok := procClaudeStore(pid)
	if !ok {
		return TermClaudeInfo{}, false
	}
	info, ok := readClaudeSessionFile(filepath.Join(store.dir(), "sessions", strconv.Itoa(pid)+".json"), pid)
	if !ok {
		return TermClaudeInfo{}, false
	}
	info.Env = store.env()
	rememberClaudeStore(store)
	return info, true
}

// procClaudeStore works out which Claude config dir a process would use, from
// its environment.
func procClaudeStore(pid int) (claudeStore, bool) {
	raw, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/environ")
	if err != nil {
		return claudeStore{}, false
	}
	var s claudeStore
	for _, kv := range bytes.Split(raw, []byte{0}) {
		if v, ok := bytes.CutPrefix(kv, []byte("HOME=")); ok {
			s.Home = string(v)
		} else if v, ok := bytes.CutPrefix(kv, []byte("CLAUDE_CONFIG_DIR=")); ok {
			s.ConfigDir = string(v)
		}
	}
	return s, s.dir() != ""
}

// readClaudeSessionFile parses one sessions/<pid>.json record. A record whose
// pid doesn't match (stale file from a recycled pid) is rejected.
func readClaudeSessionFile(path string, pid int) (TermClaudeInfo, bool) {
	data, err := os.ReadFile(path)
	if err != nil {
		return TermClaudeInfo{}, false
	}
	var rec struct {
		PID        int    `json:"pid"`
		SessionID  string `json:"sessionId"`
		Name       string `json:"name"`
		NameSource string `json:"nameSource"`
		Status     string `json:"status"`
	}
	if json.Unmarshal(data, &rec) != nil || rec.SessionID == "" || rec.PID != pid {
		return TermClaudeInfo{}, false
	}
	return TermClaudeInfo{PID: pid, SessionID: rec.SessionID, Name: rec.Name, NameSource: rec.NameSource, Status: rec.Status}, true
}
