package ui

import (
	"fmt"
	"sync"
	"time"

	"tiramisu/internal/app"
	"tiramisu/internal/remote"
)

// ConvMode mirrors the frontend ConvMode ('build' | 'plan' | 'brainstorm').
type ConvMode = string

// TabType mirrors the frontend TabType ('chat' | 'terminal' | 'ide'),
// plus "stage": the live view of a terminal's stage (see stagepanel.go).
type TabType = string

// ToolUse is one tool invocation within an assistant message.
type ToolUse struct {
	ID     string
	Name   string
	Input  string
	Output string // "" until the result arrives
	HasOut bool
}

// ChatMessage is one rendered message. Port of the frontend ChatMessage.
type ChatMessage struct {
	ID          string
	Role        string // "user" | "assistant" | "system"
	Content     string
	Tools       []ToolUse
	Reasoning   string
	Images      []string
	Videos      []string // generated video file paths (open externally)
	Timestamp   int64
	IsStreaming bool
	Queued      bool
	// Plain renders this message as selectable plain text instead of styled
	// markdown (the per-message toggle). PlainSet marks it seeded from the
	// global default, so the choice survives window rebuilds. Transient.
	Plain    bool
	PlainSet bool
}

// SessionStatus mirrors the frontend union.
type SessionStatus = string

const (
	StatusIdle    SessionStatus = "idle"
	StatusThink   SessionStatus = "thinking"
	StatusToolUse SessionStatus = "tool_use"
	StatusDone    SessionStatus = "done"
	StatusWaiting SessionStatus = "waiting" // blocked on the user's input
	StatusError   SessionStatus = "error"
)

// TabState is the in-memory state of one tab: the persisted TabConfig fields
// plus transient runtime state (messages, status, meters). Port of the
// frontend TabState. Guarded by mu because bus handlers mutate it off the UI
// goroutine while the renderer reads it.
type TabState struct {
	mu sync.Mutex

	ID           string
	Name         string
	WorkDir      string
	SessionID    string // Claude CLI session id
	Provider     string // "" | "claude" | "ollama" | "openrouter"
	Model        string
	WorkerModel  string
	VisionModel  string // describes attached images (image input)
	ImageModel   string // generates images (image output)
	VideoModel   string
	Effort       string
	ShellProfile string // terminal tabs: named ShellProfile to launch
	Mode         ConvMode
	Type         TabType
	ProfileID    string
	Sound        string

	// IDE tabs.
	OpenFiles  []string
	ActiveFile string

	// Stage tabs (never saved): the terminal whose stage this tab shows.
	StageOwner string

	// Tabs of another computer (never saved): where they are, and their type there.
	Remote     *remote.Link
	RemoteType TabType

	// Terminal tabs (transient — never persisted).
	InitialCommand string
	// Terminal tabs (persisted): reopens the Claude CLI session currently
	// running in the tab; kept up to date by terminalPanel.syncClaude.
	ResumeCommand string
	// Terminal tabs (transient): the Claude CLI is running in the tab right
	// now. Kept up to date by terminalPanel.syncClaude.
	ClaudeLive bool
	// Terminal tabs (transient): nothing is running under the tab's shells —
	// it sits at a prompt. Kept up to date by terminalPanel.syncClaude.
	ShellIdle bool
	// Terminal tabs (transient): the tab hasn't been shown since the window
	// opened, so its shell hasn't been started yet.
	Dormant bool
	// Stopped tabs (persisted) keep their place in the tab bar but run no
	// process; see UI.stopTab.
	Stopped bool

	// Transient runtime state.
	Status        SessionStatus
	Messages      []*ChatMessage
	TotalCost     float64
	ContextUsed   int
	ContextBudget int
	WorkerActive  string
	Workers       []*WorkerInfo
	StatsSent     int
	StatsRecv     int
	StatsRecvChar int
	StatsEst      bool
	RunStartedAt  int64
	RunElapsedMs  int64
}

// WorkerInfo tracks one delegate sub-agent for the agents drawer.
type WorkerInfo struct {
	ID       string
	Model    string
	Task     string
	Activity string // latest tool call while running
	Result   string // final answer (or error) once done
	Status   string // "running" | "done" | "error"
}

// upsertWorker applies a worker_* event to the tab's worker list.
func (t *TabState) upsertWorker(id string, update func(w *WorkerInfo)) {
	if id == "" {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	for _, w := range t.Workers {
		if w.ID == id {
			update(w)
			return
		}
	}
	w := &WorkerInfo{ID: id}
	update(w)
	t.Workers = append(t.Workers, w)
}

func nowMs() int64 { return time.Now().UnixMilli() }

var msgSeq int

func newMessageID() string {
	msgSeq++
	return fmt.Sprintf("msg-%d-%d", nowMs(), msgSeq)
}

// toConfig snapshots the persisted subset (byte-compatible with the Wails app's
// TabConfig JSON, so ~/.tiramisu/sessions/*.json stays interchangeable).
func (t *TabState) toConfig() app.TabConfig {
	t.mu.Lock()
	defer t.mu.Unlock()
	return app.TabConfig{
		ID:            t.ID,
		Name:          t.Name,
		WorkDir:       t.WorkDir,
		SessionID:     t.SessionID,
		SoundOverride: t.Sound,
		ProfileID:     t.ProfileID,
		Model:         t.Model,
		Provider:      t.Provider,
		WorkerModel:   t.WorkerModel,
		VisionModel:   t.VisionModel,
		ImageModel:    t.ImageModel,
		VideoModel:    t.VideoModel,
		Effort:        t.Effort,
		ShellProfile:  t.ShellProfile,
		ResumeCommand: t.ResumeCommand,
		Type:          t.Type,
		Stopped:       t.Stopped,
		OpenFiles:     t.OpenFiles,
		ActiveFile:    t.ActiveFile,
	}
}

// tabFromConfig rebuilds transient-empty TabState from a persisted TabConfig.
func tabFromConfig(c app.TabConfig) *TabState {
	typ := c.Type
	if typ == "" {
		typ = "chat"
	}
	// Chats are deprecated: sessions used to begin with one, and one that was
	// never used is a terminal now.
	if typ == "chat" && c.SessionID == "" && (c.Provider == "" || c.Provider == "claude") {
		typ = "terminal"
	}
	return &TabState{
		ID:            c.ID,
		Name:          c.Name,
		WorkDir:       c.WorkDir,
		SessionID:     c.SessionID,
		Provider:      c.Provider,
		Model:         c.Model,
		WorkerModel:   c.WorkerModel,
		VisionModel:   c.VisionModel,
		ImageModel:    c.ImageModel,
		VideoModel:    c.VideoModel,
		Effort:        c.Effort,
		ShellProfile:  c.ShellProfile,
		ResumeCommand: c.ResumeCommand,
		Mode:          "build",
		Type:          typ,
		Stopped:       c.Stopped,
		ProfileID:     c.ProfileID,
		Sound:         c.SoundOverride,
		OpenFiles:     c.OpenFiles,
		ActiveFile:    c.ActiveFile,
		Status:        StatusIdle,
	}
}

// addMessage appends a message and returns it (thread-safe).
func (t *TabState) addMessage(m *ChatMessage) *ChatMessage {
	if m.ID == "" {
		m.ID = newMessageID()
	}
	if m.Timestamp == 0 {
		m.Timestamp = nowMs()
	}
	t.mu.Lock()
	t.Messages = append(t.Messages, m)
	t.mu.Unlock()
	return m
}

// updateLastAssistant mutates the most recent assistant message under the lock.
func (t *TabState) updateLastAssistant(fn func(*ChatMessage)) {
	t.mu.Lock()
	defer t.mu.Unlock()
	for i := len(t.Messages) - 1; i >= 0; i-- {
		if t.Messages[i].Role == "assistant" {
			fn(t.Messages[i])
			return
		}
	}
}

// autoName sets the tab name from the first prompt if still default ("Tab N").
func (t *TabState) autoName(prompt string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if !isDefaultTabName(t.Name) {
		return
	}
	trimmed := prompt
	if len(trimmed) > 30 {
		trimmed = trimmed[:30] + "…"
	}
	if trimmed != "" {
		t.Name = trimmed
	}
}
