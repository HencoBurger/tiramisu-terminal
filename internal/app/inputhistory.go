package app

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"log"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"
)

// Input history: what the user entered, in terminals, in chats and to the
// Claude CLI, in ~/.tiramisu/history.jsonl, oldest first.
//
// The Claude CLI keeps an exact record of its own prompts, so those are copied
// from there instead of being read off its screen. A copy, because it forgets
// the text of long pastes after a while.

// InputKind says what took the input.
type InputKind string

const (
	InputShell  InputKind = "terminal"
	InputClaude InputKind = "claude"
	InputChat   InputKind = "chat"
)

type InputEntry struct {
	At   int64     `json:"at"` // Unix milliseconds
	Kind InputKind `json:"kind"`
	Text string    `json:"text"`
	Dir  string    `json:"dir,omitempty"`
	// Session and Tab are the ids of the window session and the tab in it that it
	// was entered in; "" if unknown. Claude is the CLI's own session.
	Session string `json:"session,omitempty"`
	Tab     string `json:"tab,omitempty"`
	Claude  string `json:"claude,omitempty"`
}

func (e InputEntry) Time() time.Time { return time.UnixMilli(e.At) }

// historyFiles holds the record's lock, which other Tiramisu windows respect.
type historyFiles struct {
	path string // the record; next to it is what has been copied from Claude
	lock *os.File
}

func (a *App) openHistory() (*historyFiles, error) {
	dir, err := a.configDir()
	if err != nil {
		return nil, err
	}
	h := &historyFiles{path: filepath.Join(dir, "history.jsonl")}
	if h.lock, err = os.OpenFile(h.path+".lock", os.O_CREATE|os.O_RDWR, 0o600); err != nil {
		return nil, err
	}
	if err = syscall.Flock(int(h.lock.Fd()), syscall.LOCK_EX); err != nil {
		h.lock.Close()
		return nil, err
	}
	return h, nil
}

func (h *historyFiles) close() { h.lock.Close() } // which unlocks it

func (h *historyFiles) append(entries []InputEntry) error {
	if len(entries) == 0 {
		return nil
	}
	f, err := os.OpenFile(h.path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return err
	}
	_, err = f.Write(encodeInputs(entries))
	return errors.Join(err, f.Close())
}

func encodeInputs(entries []InputEntry) []byte {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	for _, e := range entries {
		_ = enc.Encode(e)
	}
	return b.Bytes()
}

func (h *historyFiles) load() ([]InputEntry, error) {
	data, err := os.ReadFile(h.path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	var out []InputEntry
	for _, line := range bytes.Split(data, []byte("\n")) {
		var e InputEntry
		if len(line) > 0 && json.Unmarshal(line, &e) == nil {
			out = append(out, e)
		}
	}
	return out, err
}

// replaceFile writes a file in one go, so a crash can't leave half of it.
func replaceFile(path string, data []byte) error {
	if err := os.WriteFile(path+".new", data, 0o600); err != nil {
		return err
	}
	return os.Rename(path+".new", path)
}

// InputHistoryOn reports whether what the user enters is recorded.
func (a *App) InputHistoryOn() bool {
	a.configMu.Lock()
	defer a.configMu.Unlock()
	return !a.globalConfig.DisableInputHistory
}

// RecordInput adds something the user entered. Secrets kept with the session of
// the tab id are replaced by their names.
func (a *App) RecordInput(kind InputKind, id, text, dir string, at time.Time) {
	if strings.TrimSpace(text) == "" || !a.InputHistoryOn() {
		return
	}
	e := InputEntry{At: at.UnixMilli(), Kind: kind, Text: a.hideSecrets(id, text), Dir: dir}
	if a.SessionOf != nil {
		e.Session, e.Tab = a.SessionOf(id), tabOfPane(id)
	}
	h, err := a.openHistory()
	if err == nil {
		err = h.append([]InputEntry{e})
		h.close()
	}
	if err != nil {
		log.Printf("[history] %v", err)
	}
}

// inputPlace is a tab of a window session.
type inputPlace struct{ session, tab string }

// fill completes what isn't known of where a prompt was entered.
func (p inputPlace) fill(e *InputEntry) {
	if e.Session == "" {
		e.Session = p.session
	}
	if e.Tab == "" && e.Session == p.session {
		e.Tab = p.tab
	}
}

// tabOfPane is the tab a terminal pane ("<tab>" or "<tab>/p<n>") is in.
func tabOfPane(id string) string {
	tab, _, _ := strings.Cut(id, "/")
	return tab
}

// claudeLinks tells where a session of the Claude CLI is.
type claudeLinks struct {
	mu   sync.Mutex
	seen map[string]inputPlace
}

// LinkClaudeSession notes that the user entered something in a Claude CLI, in
// the terminal pane id.
func (a *App) LinkClaudeSession(claude, id string) {
	if a.SessionOf == nil || claude == "" {
		return
	}
	if session := a.SessionOf(id); session != "" {
		a.links.mu.Lock()
		defer a.links.mu.Unlock()
		if a.links.seen == nil {
			a.links.seen = map[string]inputPlace{}
		}
		a.links.seen[claude] = inputPlace{session, tabOfPane(id)}
	}
}

var resumeRe = regexp.MustCompile(`--resume ([0-9a-fA-F-]+)`)

// claudeLinks returns the places by Claude session: of what was entered
// since the start, and of the conversations open in saved tabs.
func (a *App) claudeLinks() map[string]inputPlace {
	links := map[string]inputPlace{}
	if dir, err := a.sessionsDir(); err == nil {
		files, _ := filepath.Glob(filepath.Join(globQuote(dir), "*.json"))
		for _, f := range files {
			var ws WindowSession
			data, err := os.ReadFile(f)
			if err != nil || json.Unmarshal(data, &ws) != nil {
				continue
			}
			for _, t := range ws.Tabs {
				if m := resumeRe.FindStringSubmatch(t.ResumeCommand); m != nil {
					links[m[1]] = inputPlace{ws.ID, t.ID}
				}
			}
		}
	}
	a.links.mu.Lock()
	defer a.links.mu.Unlock()
	maps.Copy(links, a.links.seen)
	return links
}

// InputHistory returns everything recorded, latest first.
func (a *App) InputHistory() ([]InputEntry, error) {
	a.CopyClaudeHistory()
	h, err := a.openHistory()
	if err != nil {
		return nil, err
	}
	defer h.close()
	list, err := h.load()
	links := a.claudeLinks() // for prompts from before they were noted
	for i, e := range list {
		if e.Claude != "" {
			links[e.Claude].fill(&list[i])
		}
	}
	slices.SortStableFunc(list, func(x, y InputEntry) int { return int(y.At - x.At) })
	return list, err
}

// DeleteInput removes one entry from the record.
func (a *App) DeleteInput(e InputEntry) error {
	h, err := a.openHistory()
	if err != nil {
		return err
	}
	defer h.close()
	list, err := h.load()
	if err != nil {
		return err
	}
	return replaceFile(h.path, encodeInputs(slices.DeleteFunc(list, func(x InputEntry) bool {
		x.Session, x.Tab = e.Session, e.Tab // which may have been filled in
		return x == e
	})))
}

// ClearInputHistory removes the whole record.
func (a *App) ClearInputHistory() error {
	h, err := a.openHistory()
	if err != nil {
		return err
	}
	defer h.close()
	return replaceFile(h.path, nil)
}

// claudeCopied is how far one Claude account's own history has been copied.
type claudeCopied struct {
	Size int64 `json:"size"`
	At   int64 `json:"at"` // of the latest prompt; tells what is new if the file was rewritten
}

// CopyClaudeHistory adds the prompts entered in the Claude CLI since the last
// time, for every account. While recording is off they are passed over.
func (a *App) CopyClaudeHistory() {
	stores := a.claudeStores()
	h, err := a.openHistory()
	if err != nil {
		log.Printf("[history] %v", err)
		return
	}
	defer h.close()
	on := a.InputHistoryOn()
	statePath := h.path + ".claude"
	copied := map[string]claudeCopied{}
	if data, err := os.ReadFile(statePath); err == nil && json.Unmarshal(data, &copied) != nil {
		log.Printf("[history] %s is damaged", statePath)
		return // rather than copying everything a second time
	}
	var fresh []InputEntry
	changed := false
	for _, s := range stores {
		dir := s.dir()
		if real, err := filepath.EvalSymlinks(dir); err == nil {
			dir = real
		}
		got, now, err := readClaudeHistory(dir, copied[dir])
		if err != nil || now == copied[dir] {
			continue
		}
		copied[dir], changed = now, true
		if on {
			fresh = append(fresh, got...)
		}
	}
	if !changed {
		return
	}
	data, _ := json.Marshal(copied)
	links := a.claudeLinks()
	for i, e := range fresh {
		links[e.Claude].fill(&fresh[i])
	}
	if err := h.append(fresh); err != nil {
		log.Printf("[history] %v", err)
		return
	}
	if err := replaceFile(statePath, data); err != nil {
		log.Printf("[history] %v", err)
	}
}

// readClaudeHistory returns the prompts in an account's history.jsonl that came
// after from.
func readClaudeHistory(dir string, from claudeCopied) ([]InputEntry, claudeCopied, error) {
	f, err := os.Open(filepath.Join(dir, "history.jsonl"))
	if err != nil {
		return nil, from, err
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil || fi.Size() == from.Size {
		return nil, from, err
	}
	now := from
	if fi.Size() < from.Size {
		now.Size = 0
	}
	if _, err := f.Seek(now.Size, io.SeekStart); err != nil {
		return nil, from, err
	}
	var out []InputEntry
	r := bufio.NewReaderSize(f, 1<<20)
	for {
		line, err := r.ReadBytes('\n')
		if err != nil {
			break // the rest of a line may still be coming
		}
		now.Size += int64(len(line))
		var p struct {
			Display string                 `json:"display"`
			Pasted  map[string]claudePaste `json:"pastedContents"`
			At      int64                  `json:"timestamp"`
			Project string                 `json:"project"`
			Session string                 `json:"sessionId"`
		}
		if json.Unmarshal(line, &p) != nil || strings.TrimSpace(p.Display) == "" || p.At <= from.At {
			continue
		}
		now.At = max(now.At, p.At)
		out = append(out, InputEntry{At: p.At, Kind: InputClaude, Text: expandPastes(p.Display, p.Pasted, dir), Dir: p.Project, Claude: p.Session})
	}
	return out, now, nil
}

type claudePaste struct {
	Content string `json:"content"`
	Hash    string `json:"contentHash"`
}

var (
	pasteRe     = regexp.MustCompile(`\[Pasted text #(\d+)[^\]\n]*\]`)
	pasteHashRe = regexp.MustCompile(`^[0-9a-f]+$`)
)

// expandPastes puts back pasted text that the CLI shows as [Pasted text #1 +5
// lines], as far as it still has it.
func expandPastes(text string, pasted map[string]claudePaste, dir string) string {
	return pasteRe.ReplaceAllStringFunc(text, func(m string) string {
		p := pasted[pasteRe.FindStringSubmatch(m)[1]]
		if p.Content == "" && pasteHashRe.MatchString(p.Hash) {
			data, _ := os.ReadFile(filepath.Join(dir, "paste-cache", p.Hash+".txt"))
			p.Content = string(data)
		}
		if p.Content == "" {
			return m
		}
		return p.Content
	})
}

// TerminalShellDir is the folder a terminal's shell is in, "" if unknown.
func (a *App) TerminalShellDir(termID string) string {
	a.termMu.RLock()
	defer a.termMu.RUnlock()
	return procDir(a.terminals[termID].pid())
}
