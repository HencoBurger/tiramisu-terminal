package app

import (
	"bytes"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

// claudeStore identifies one Claude CLI config dir by the environment that
// selects it. Most users have one (~/.claude); a CLI started with its own
// HOME or CLAUDE_CONFIG_DIR keeps a separate set of sessions.
type claudeStore struct {
	Home      string `json:"home,omitempty"`
	ConfigDir string `json:"configDir,omitempty"`
}

func (s claudeStore) dir() string {
	if s.ConfigDir != "" {
		return s.ConfigDir
	}
	if s.Home == "" {
		return ""
	}
	return filepath.Join(s.Home, ".claude")
}

// env lists the overrides needed to make a CLI started from this app use the
// store (nothing for the default one).
func (s claudeStore) env() []string {
	var out []string
	if s.Home != "" && s.Home != os.Getenv("HOME") {
		out = append(out, "HOME="+s.Home)
	}
	if s.ConfigDir != "" && s.ConfigDir != os.Getenv("CLAUDE_CONFIG_DIR") {
		out = append(out, "CLAUDE_CONFIG_DIR="+s.ConfigDir)
	}
	return out
}

// autoLabel names a store nobody configured: "default" for the default one,
// otherwise the folder that sets it apart with any dot / "claude-" prefix
// dropped (HOME=~/.claude-nolag → "nolag").
func (s claudeStore) autoLabel() string {
	if s.dir() == defaultClaudeStore().dir() {
		return "default"
	}
	base := filepath.Base(s.Home)
	if s.ConfigDir != "" {
		base = filepath.Base(s.ConfigDir)
	}
	base = strings.TrimPrefix(strings.TrimPrefix(base, "."), "claude-")
	return strings.TrimPrefix(base, "claude_")
}

func defaultClaudeStore() claudeStore {
	return claudeStore{Home: os.Getenv("HOME"), ConfigDir: os.Getenv("CLAUDE_CONFIG_DIR")}
}

// Non-default stores seen in use are remembered in
// ~/.tiramisu/claude-stores.json, so their sessions stay listed when no CLI
// from that store is running.
var (
	claudeStoresMu     sync.Mutex
	claudeStoresLoaded bool
	claudeStoresKnown  []claudeStore
)

func claudeStoresPath() string {
	home, err := os.UserHomeDir()
	if err != nil {
		return ""
	}
	return filepath.Join(home, ".tiramisu", "claude-stores.json")
}

func loadClaudeStoresLocked() {
	if claudeStoresLoaded {
		return
	}
	claudeStoresLoaded = true
	if data, err := os.ReadFile(claudeStoresPath()); err == nil {
		_ = json.Unmarshal(data, &claudeStoresKnown)
	}
}

func rememberClaudeStore(s claudeStore) {
	if s.dir() == "" || s.dir() == defaultClaudeStore().dir() {
		return
	}
	claudeStoresMu.Lock()
	defer claudeStoresMu.Unlock()
	loadClaudeStoresLocked()
	for _, k := range claudeStoresKnown {
		if k.dir() == s.dir() {
			return
		}
	}
	claudeStoresKnown = append(claudeStoresKnown, s)
	if path := claudeStoresPath(); path != "" {
		if data, err := json.MarshalIndent(claudeStoresKnown, "", "  "); err == nil {
			_ = os.MkdirAll(filepath.Dir(path), 0755)
			_ = os.WriteFile(path, data, 0644)
		}
	}
}

// namedClaudeStore is a store plus the account name shown for it.
type namedClaudeStore struct {
	claudeStore
	Name       string
	Configured bool // listed under Settings → Claude accounts
}

// claudeStores returns every Claude config dir worth looking in, each once:
// the accounts configured in Settings (GlobalConfig.Profiles, which keep
// their given names), the default store, stores seen in use, and alternate
// homes found on disk.
func (a *App) claudeStores() []namedClaudeStore {
	if entries, err := os.ReadDir("/proc"); err == nil {
		for _, e := range entries {
			pid, err := strconv.Atoi(e.Name())
			if err != nil {
				continue
			}
			comm, err := os.ReadFile("/proc/" + e.Name() + "/comm")
			if err != nil || strings.TrimSpace(string(comm)) != "claude" {
				continue
			}
			if s, ok := procClaudeStore(pid); ok {
				rememberClaudeStore(s)
			}
		}
	}
	var stores []namedClaudeStore
	for _, p := range a.GetGlobalConfig().Profiles {
		if p.HomeDir != "" {
			stores = append(stores, namedClaudeStore{claudeStore{Home: p.HomeDir}, p.Name, true})
		}
	}
	auto := []claudeStore{defaultClaudeStore()}
	claudeStoresMu.Lock()
	loadClaudeStoresLocked()
	auto = append(auto, claudeStoresKnown...)
	claudeStoresMu.Unlock()
	// Alternate homes kept as dot-folders of the real one (the usual way to
	// run several accounts: HOME=~/.claude-work claude) are found even when
	// none of their CLIs is running.
	if home := os.Getenv("HOME"); home != "" {
		alts, _ := filepath.Glob(filepath.Join(home, ".*", ".claude", "projects"))
		for _, p := range alts {
			auto = append(auto, claudeStore{Home: filepath.Dir(filepath.Dir(p))})
		}
	}
	for _, s := range auto {
		stores = append(stores, namedClaudeStore{s, s.autoLabel(), false})
	}

	var out []namedClaudeStore
	seen := map[string]bool{}
	for _, s := range stores {
		if d := s.dir(); d != "" && !seen[d] {
			seen[d] = true
			out = append(out, s)
		}
	}
	return out
}

// ClaudeAccount is one Claude CLI login: a name and the HOME its CLI runs
// with ("" for the user's real home).
type ClaudeAccount struct {
	Name       string
	Home       string
	Configured bool // set up in Settings, as opposed to detected
	// StartCommand opens a new CLI session under this account.
	StartCommand string
}

// ClaudeAccounts lists the configured accounts followed by detected ones.
func (a *App) ClaudeAccounts() []ClaudeAccount {
	var out []ClaudeAccount
	for _, s := range a.claudeStores() {
		acc := ClaudeAccount{Name: s.Name, Configured: s.Configured, StartCommand: "claude"}
		if env := s.env(); len(env) > 0 {
			acc.Home = s.Home
			parts := []string{"env"}
			for _, kv := range env {
				parts = append(parts, shellQuote(kv))
			}
			acc.StartCommand = strings.Join(parts, " ") + " claude"
		}
		out = append(out, acc)
	}
	return out
}

// ClaudeSessionEntry is one Claude CLI conversation that can be opened in a
// terminal tab.
type ClaudeSessionEntry struct {
	SessionID string
	// Account names the Claude login the session belongs to: the name given
	// in Settings, else a detected one ("default", or "nolag" for
	// HOME=~/.claude-nolag).
	Account string
	// Title is the session's name: the one the user gave it, else the CLI's
	// generated title, else its last prompt.
	Title string
	// Named is true when Title is a name the user gave (/rename, --name).
	Named        bool
	Cwd          string
	LastModified time.Time
	// Active is true while a CLI process has the session open; Status is that
	// process's state ("busy", "idle", …).
	Active bool
	Status string
	// ResumeCommand reopens the session when run from Cwd.
	ResumeCommand string
}

// ListResumableClaudeSessions returns the most recently used Claude CLI
// sessions across every known config dir, newest first, capped at limit.
// Sessions that are open right now are always included.
func (a *App) ListResumableClaudeSessions(limit int) []ClaudeSessionEntry {
	type cand struct {
		path  string
		store claudeStore
		entry ClaudeSessionEntry
	}
	var cands []cand
	for _, named := range a.claudeStores() {
		store := named.claudeStore
		active := liveClaudeSessions(store)
		files, _ := filepath.Glob(filepath.Join(store.dir(), "projects", "*", "*.jsonl"))
		for _, f := range files {
			st, err := os.Stat(f)
			if err != nil || st.IsDir() {
				continue
			}
			id := strings.TrimSuffix(filepath.Base(f), ".jsonl")
			e := ClaudeSessionEntry{SessionID: id, Account: named.Name, LastModified: st.ModTime()}
			if live, ok := active[id]; ok {
				e.Active, e.Status = true, live.Status
				if live.Named {
					e.Title, e.Named = live.Name, true
				}
				e.Cwd = live.Cwd
			}
			e.ResumeCommand = TermClaudeInfo{SessionID: id, Env: store.env()}.ResumeCommand()
			if e.ResumeCommand == "" {
				continue
			}
			cands = append(cands, cand{path: f, store: store, entry: e})
		}
	}
	sort.Slice(cands, func(i, j int) bool {
		return cands[i].entry.LastModified.After(cands[j].entry.LastModified)
	})
	if limit > 0 && len(cands) > limit {
		kept := cands[:limit:limit]
		for _, c := range cands[limit:] {
			if c.entry.Active {
				kept = append(kept, c)
			}
		}
		cands = kept
	}

	// Transcripts can be tens of MB; only their ends are read, a few at a time.
	var wg sync.WaitGroup
	sem := make(chan struct{}, 8)
	for i := range cands {
		wg.Add(1)
		sem <- struct{}{}
		go func(c *cand) {
			defer wg.Done()
			defer func() { <-sem }()
			m := readClaudeTranscriptMeta(c.path)
			e := &c.entry
			if !e.Named {
				switch {
				case m.custom != "":
					e.Title, e.Named = m.custom, true
				case m.ai != "":
					e.Title = m.ai
				default:
					e.Title = m.lastPrompt
				}
			}
			if e.Cwd == "" {
				e.Cwd = m.cwd
			}
		}(&cands[i])
	}
	wg.Wait()

	out := make([]ClaudeSessionEntry, 0, len(cands))
	for _, c := range cands {
		if c.entry.Title == "" && !c.entry.Active {
			continue // never got as far as a prompt
		}
		out = append(out, c.entry)
	}
	return out
}

type liveClaudeSession struct {
	Name   string
	Named  bool
	Cwd    string
	Status string
}

// liveClaudeSessions maps session id → running CLI for one store, from its
// sessions/<pid>.json records whose process still exists.
func liveClaudeSessions(store claudeStore) map[string]liveClaudeSession {
	out := map[string]liveClaudeSession{}
	files, _ := filepath.Glob(filepath.Join(store.dir(), "sessions", "*.json"))
	for _, f := range files {
		data, err := os.ReadFile(f)
		if err != nil {
			continue
		}
		var rec struct {
			PID        int    `json:"pid"`
			SessionID  string `json:"sessionId"`
			Cwd        string `json:"cwd"`
			Name       string `json:"name"`
			NameSource string `json:"nameSource"`
			Status     string `json:"status"`
		}
		if json.Unmarshal(data, &rec) != nil || rec.SessionID == "" || rec.PID <= 0 {
			continue
		}
		if _, err := os.Stat("/proc/" + strconv.Itoa(rec.PID)); err != nil {
			continue
		}
		out[rec.SessionID] = liveClaudeSession{
			Name:   rec.Name,
			Named:  rec.Name != "" && rec.NameSource != "" && rec.NameSource != "derived",
			Cwd:    rec.Cwd,
			Status: rec.Status,
		}
	}
	return out
}

type claudeTranscriptMeta struct {
	custom, ai, lastPrompt, cwd string
}

const (
	claudeTailBytes = 256 * 1024
	claudeHeadBytes = 64 * 1024
)

var claudeCwdRe = regexp.MustCompile(`"cwd":("(?:[^"\\]|\\.)*")`)

// readClaudeTranscriptMeta pulls a session's titles and working directory out
// of its transcript. The CLI re-appends the title records as the conversation
// grows, so the end of the file has the current ones; the start is the
// fallback for anything the tail didn't hold.
func readClaudeTranscriptMeta(path string) claudeTranscriptMeta {
	var m claudeTranscriptMeta
	f, err := os.Open(path)
	if err != nil {
		return m
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return m
	}
	size := st.Size()
	start := size - claudeTailBytes
	if start < 0 {
		start = 0
	}
	tail := make([]byte, size-start)
	if _, err := f.ReadAt(tail, start); err != nil && err != io.EOF {
		return m
	}
	m.scan(tail)
	if start > 0 && (m.cwd == "" || (m.custom == "" && m.ai == "" && m.lastPrompt == "")) {
		head := make([]byte, claudeHeadBytes)
		n, _ := f.ReadAt(head, 0)
		var h claudeTranscriptMeta
		h.scan(head[:n])
		if m.custom == "" && m.ai == "" && m.lastPrompt == "" {
			m.custom, m.ai, m.lastPrompt = h.custom, h.ai, h.lastPrompt
		}
		if m.cwd == "" {
			m.cwd = h.cwd
		}
	}
	return m
}

// scan fills m from a chunk of transcript, later lines winning.
func (m *claudeTranscriptMeta) scan(chunk []byte) {
	for _, line := range bytes.Split(chunk, []byte{'\n'}) {
		var field *string
		var key string
		switch {
		case bytes.HasPrefix(line, []byte(`{"type":"custom-title"`)):
			field, key = &m.custom, "customTitle"
		case bytes.HasPrefix(line, []byte(`{"type":"ai-title"`)):
			field, key = &m.ai, "aiTitle"
		case bytes.HasPrefix(line, []byte(`{"type":"last-prompt"`)):
			field, key = &m.lastPrompt, "lastPrompt"
		default:
			continue
		}
		var rec map[string]any
		if json.Unmarshal(line, &rec) != nil {
			continue
		}
		if v, _ := rec[key].(string); v != "" {
			*field = strings.Join(strings.Fields(v), " ")
		}
	}
	if all := claudeCwdRe.FindAllSubmatch(chunk, -1); len(all) > 0 {
		var cwd string
		if json.Unmarshal(all[len(all)-1][1], &cwd) == nil {
			m.cwd = cwd
		}
	}
}
