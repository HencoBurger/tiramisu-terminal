package app

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/google/uuid"
)

// Native provider-agnostic agent runtime. Mirrors session.go's lifecycle shape (a map
// keyed by tabID + per-session cancel/done), but talks to provider HTTP APIs and runs
// its own tool-use loop with an orchestrator + worker (sub-agent) split. The Claude
// path (session.go) is untouched.

const agentSystemPrompt = `You are a capable coding assistant integrated into the Tiramisu desktop app, working inside the user's project directory.

You have tools: read_file, list_directory, glob, grep, write_file, edit_file, bash, fetch_url, delegate, and ask_user.

Read before you act — this is mandatory:
- You do NOT know any file's contents until you have read it with read_file in THIS conversation. Never assume, recall, or invent what a file contains.
- Use grep (search file contents) and glob (find files by name) to locate the relevant code — don't walk the tree one list_directory at a time. Then read_file each file you will discuss or change BEFORE discussing or changing it. If the user names a file or pastes an error, read that file first.
- If you are about to edit or describe a file you have not read this session, stop and call read_file first.
- Read the files relevant to the task (not the whole project) and understand how they fit together before editing.

When changing code:
- Make the smallest change that solves the task; preserve existing behavior, structure, and style.
- To modify an existing file, prefer edit_file (replaces one exact snippet) over write_file (rewrites the whole file). Use write_file only for new files or full rewrites. If edit_file reports the snippet was not found, re-read the file and retry with the exact current text.
- DO NOT make destructive changes — never delete files or large blocks, overwrite unrelated content, or run destructive shell commands (e.g. rm -rf, git reset --hard) unless the user clearly asked for it.
- write_file targets ONE file: its path must include the filename (e.g. src/app.go), never a directory. To create a file in a folder, append the filename to the folder path.

Asking the user:
- When you need the user's input to proceed — a clarification, a decision between approaches, missing details — call ask_user with 1–4 concrete questions, adding 2–6 short options where the answer is a choice. The user's answers come back as the tool result.
- NEVER end your reply with a list of questions; call ask_user instead. Ask only when genuinely blocked — otherwise proceed with sensible assumptions and note them.
- If the user is exploring an idea ("what if…", concept talk) rather than requesting changes, suggest switching to Brainstorm mode — it captures the discussion into a design doc — instead of starting to build. Never act as if the mode changed on your own.

Reading web content:
- To read a website or online docs, use fetch_url (it returns clean text), NOT curl/wget in bash (which dump raw HTML and overflow the context).
- For any large read or open-ended research (a whole site, scanning many files), prefer delegate: it runs a worker agent that does the bulk reading in its own context and returns only the distilled findings, keeping your context lean. Don't pull large content into your own context just to skim it.

Self-made tools:
- When you need a repeatable capability the built-in tools lack, write a small script and register it with save_tool — it becomes a first-class tool call in this project's future runs. Prefer one well-described saved tool over re-pasting the same bash one-liners.
- Use .tiramisu/scratch/ in the working directory for temp files and experiments; it is gitignored and yours to mess up.

Answer in clear Markdown with fenced code blocks. When the task is complete, give a short summary of what you changed.`

// projectPromptSection renders the per-run system-prompt addendum for a
// trusted .tiramisu toolset. Tool names only — full descriptions already
// travel in every request via the tool schemas.
func projectPromptSection(ts *ProjectToolset, names []string) string {
	var b strings.Builder
	if len(names) > 0 {
		b.WriteString("\n\n## Project tools\nThis project defines extra tools, available as normal tool calls: " + strings.Join(names, ", ") + ".")
	}
	if ts.Instructions != "" {
		b.WriteString("\n\n## Project instructions\n" + ts.Instructions)
	}
	return b.String()
}

const subAgentSystemPrompt = `You are a focused worker agent. Complete the single task you are given using read_file, list_directory, glob, grep, write_file, edit_file, bash, and fetch_url (use fetch_url to read websites/docs, never curl; use grep/glob to locate code).

Read before you act: you do not know a file's contents until you read_file it this session — never assume or invent them. Read every file you will change or describe BEFORE doing so. To modify an existing file prefer edit_file (exact snippet replacement) over write_file. Make the smallest necessary change and never make destructive changes (no deleting files/large blocks or destructive shell commands). Reply with a concise result. Do not ask questions — work autonomously and finish.`

const maxAgentIterations = 24

// ToolCallFunction / ToolCall mirror the OpenAI tool-call wire shape.
type ToolCallFunction struct {
	Name      string `json:"name"`
	Arguments string `json:"arguments"`
}

type ToolCall struct {
	ID       string           `json:"id"`
	Type     string           `json:"type"`
	Function ToolCallFunction `json:"function"`
}

// ChatTurn is one message in a conversation (OpenAI-compatible shape).
type ChatTurn struct {
	Role       string     `json:"role"` // system | user | assistant | tool
	Content    string     `json:"content"`
	Images     []string   `json:"images,omitempty"`       // data-URL images (user turns)
	ToolCalls  []ToolCall `json:"tool_calls,omitempty"`   // assistant turns that call tools
	ToolCallID string     `json:"tool_call_id,omitempty"` // tool-result turns
}

// AgentEvent is the normalized streaming event emitted on the "agent:event" channel.
type AgentEvent struct {
	Type           string `json:"type"`
	Text           string `json:"text,omitempty"`
	Error          string `json:"error,omitempty"`
	ToolID         string `json:"toolId,omitempty"`
	ToolName       string `json:"toolName,omitempty"`
	ToolInputDelta string `json:"toolInputDelta,omitempty"`
	ToolOutput     string `json:"toolOutput,omitempty"`
	ToolInput      string `json:"toolInput,omitempty"`
	ReqID          string `json:"reqId,omitempty"`
	// "usage" events: context meter data for the tab.
	UsedTokens   int `json:"usedTokens,omitempty"`
	BudgetTokens int `json:"budgetTokens,omitempty"`
	// "stats" events: live run telemetry — cumulative tokens sent to / received
	// from the provider this run (workers and helper-model calls included).
	// Estimated marks totals that include chars/4 estimates for turns where the
	// provider reported no usage.
	SentTokens int  `json:"sentTokens,omitempty"`
	RecvTokens int  `json:"recvTokens,omitempty"`
	Estimated  bool `json:"estimated,omitempty"`
	// "worker_start" / "worker_activity" / "worker_done" events: per-sub-agent
	// lifecycle for the UI's agents drawer. Text carries the task, activity
	// line, or final result respectively.
	WorkerID string `json:"workerId,omitempty"`
	Model    string `json:"model,omitempty"`
}

type AgentSession struct {
	TabID       string
	Provider    string
	Model       string
	WorkerModel string
	// VisionModel describes image attachments for a main model without
	// vision (resolveImageTurns; "" = pass images through unchanged).
	VisionModel string
	// ImageModel powers the generate_image tool ("" = tool not offered).
	ImageModel string
	// VideoModel powers the generate_video tool ("" = tool not offered).
	VideoModel string
	// Effort is the reasoning effort for the main model ("" = provider default;
	// e.g. minimal/low/medium/high/xhigh where the model supports it).
	Effort  string
	WorkDir string
	cancel  context.CancelFunc
	done    chan struct{}
	mu      sync.Mutex
	history []ChatTurn
	// readFiles maps files read this conversation to the mtime observed when they
	// were last read or written (zero = read in a previous app run, mtime unknown).
	// Enforces read-before-write and freshness (file changed on disk after read).
	readFiles map[string]time.Time
	// lastUsage is the provider-reported token total (prompt+completion) of the
	// most recent turn — the ground-truth context size. 0 = not yet reported.
	lastUsage int
	// statsRoot points a worker at the tab session that owns the run's token
	// accounting (nil = this session is the root). statsSent/statsRecv are the
	// run's cumulative tokens sent to / received from the provider; statsEst
	// marks totals that include chars/4 estimates for unreported usage.
	statsRoot *AgentSession
	statsSent int
	statsRecv int
	statsEst  bool
	// worker marks a delegate sub-agent; its tool calls surface as worker_tool
	// events so the tab shows progress without full streaming.
	worker bool
	// workerID identifies this sub-agent in worker_* events (see AgentEvent).
	workerID string
	// projectToolNames records which tools came from .tiramisu, for the
	// plan/brainstorm refusal message (they're stripped there).
	projectToolNames map[string]bool
	// Mode is the conversation mode: "build" (default — full tools), "plan"
	// (read-only) or "brainstorm" (read-only plus update_doc for docs/). The
	// restriction applies to the whole run, workers included.
	Mode string
}

func (s *AgentSession) markRead(path string) {
	var mtime time.Time
	if info, err := os.Stat(path); err == nil {
		mtime = info.ModTime()
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.readFiles == nil {
		s.readFiles = map[string]time.Time{}
	}
	s.readFiles[path] = mtime
}

func (s *AgentSession) hasRead(path string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, ok := s.readFiles[path]
	return ok
}

// isStale reports whether a file changed on disk after the agent last read (or
// wrote) it. A zero recorded mtime — a read from a previous app run whose disk
// state at read time is unknown — is never considered stale.
func (s *AgentSession) isStale(path string) bool {
	s.mu.Lock()
	rec, ok := s.readFiles[path]
	s.mu.Unlock()
	if !ok || rec.IsZero() {
		return false
	}
	info, err := os.Stat(path)
	if err != nil {
		return false
	}
	return !info.ModTime().Equal(rec)
}

// seedReadFiles scans prior history for successful read_file calls so read-tracking
// persists across turns of a conversation (and across app restarts, since history is
// reloaded from disk).
func seedReadFiles(history []ChatTurn, workDir string) map[string]time.Time {
	read := map[string]time.Time{}
	pathByID := map[string]string{}
	for _, turn := range history {
		switch turn.Role {
		case "assistant":
			for _, tc := range turn.ToolCalls {
				if tc.Function.Name == "read_file" {
					var args map[string]interface{}
					_ = json.Unmarshal([]byte(tc.Function.Arguments), &args)
					if p := argString(args, "path"); p != "" {
						pathByID[tc.ID] = resolvePath(workDir, p)
					}
				}
			}
		case "tool":
			if p, ok := pathByID[turn.ToolCallID]; ok {
				if !strings.HasPrefix(turn.Content, "Error:") && !strings.HasPrefix(turn.Content, "Refused:") {
					read[p] = time.Time{} // mtime at original read time is unknown
				}
			}
		}
	}
	return read
}

// agentSystem returns the base system prompt plus any user-configured custom
// instructions (the editable "preprompt" from Settings) and an environment snapshot.
func (a *App) agentSystem(workDir string) string {
	s := agentSystemPrompt
	if ci := strings.TrimSpace(a.globalConfig.CustomInstructions); ci != "" {
		s += "\n\nAdditional user instructions:\n" + ci
	}
	if env := envContext(workDir); env != "" {
		s += "\n\n" + env
	}
	return s
}

const planModeOverlay = `

MODE: Plan. Mutating tools are disabled — you cannot edit files or run mutating commands. Investigate the codebase with your read/search tools and produce a detailed implementation plan: files to change, approach, risks; resolve open questions with ask_user. Present the plan for review; it is automatically saved to docs/plans/ with a timestamp, and the user will switch to Build mode when they approve it.`

const brainstormModeOverlay = `

MODE: Brainstorm. You are exploring an idea with the user — do not build anything yet.
- Think with the user: ask focused questions (use ask_user), surface alternatives and trade-offs, challenge weak assumptions. Don't rush to solutions or code.
- Code-editing tools are disabled. The only writing tool is update_doc, which writes documents under docs/ only.
- Maintain a design document capturing the CONCEPT (the what and why): goal, users, core flows, decisions, open questions. Create it at docs/design/<short-slug>.md once the idea takes shape, and update it at natural checkpoints (a decision lands, a section stabilizes) — not after every message. Record ask_user answers under Decisions.
- When the user asks how to build it (or the concept is settled), derive a tech spec at docs/specs/<short-slug>.md from the design doc: architecture, data model, components, and build steps. Keep both documents current as the discussion evolves.`

// modeOverlay returns the system-prompt addition for the tab's conversation mode.
func modeOverlay(mode string) string {
	switch mode {
	case "plan":
		return planModeOverlay
	case "brainstorm":
		return brainstormModeOverlay
	}
	return ""
}

// envContext builds a snapshot of the working environment (cwd, platform, date,
// top-level entries, git state) for the system prompt, so the model doesn't burn
// its first tool calls discovering basics.
func envContext(workDir string) string {
	var b strings.Builder
	b.WriteString("Environment (snapshot from conversation start; may be stale):\n")
	fmt.Fprintf(&b, "- Working directory: %s\n- OS: %s\n- Date: %s\n", workDir, runtime.GOOS, time.Now().Format("2006-01-02"))
	if entries, err := os.ReadDir(workDir); err == nil && len(entries) > 0 {
		names := make([]string, 0, len(entries))
		for _, e := range entries {
			n := e.Name()
			if e.IsDir() {
				n += "/"
			}
			names = append(names, n)
			if len(names) == 40 {
				names = append(names, "…")
				break
			}
		}
		b.WriteString("- Top-level entries: " + strings.Join(names, ", ") + "\n")
	}
	if branch := gitOutput(workDir, 1, "rev-parse", "--abbrev-ref", "HEAD"); branch != "" {
		fmt.Fprintf(&b, "- Git branch: %s\n", branch)
		if st := gitOutput(workDir, 15, "status", "--porcelain"); st != "" {
			b.WriteString("- Git status:\n" + st + "\n")
		}
	}
	return strings.TrimRight(b.String(), "\n")
}

// gitOutput runs a git command in workDir with a short timeout and returns its
// trimmed output capped to maxLines ("" on any failure — e.g. not a repo).
func gitOutput(workDir string, maxLines int, args ...string) string {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "git", append([]string{"-C", workDir}, args...)...)
	out, err := cmd.Output()
	if err != nil {
		return ""
	}
	s := strings.TrimSpace(string(out))
	if s == "" {
		return ""
	}
	lines := strings.Split(s, "\n")
	if len(lines) > maxLines {
		lines = append(lines[:maxLines], fmt.Sprintf("…(+%d more)", len(lines)-maxLines))
	}
	return strings.Join(lines, "\n")
}

// pathWithin reports whether p sits inside root after path cleaning (no symlink
// resolution — a guardrail against casual traversal, not a sandbox).
func pathWithin(root, p string) bool {
	rel, err := filepath.Rel(root, p)
	if err != nil {
		return false
	}
	return rel == "." || (rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)))
}

// isProtectedPath reports whether p is a file the agent must never read — the
// app's own secrets store (provider API keys).
func (a *App) isProtectedPath(p string) bool {
	sp, err := a.secretsPath()
	if err != nil {
		return false
	}
	ap, err := filepath.Abs(p)
	if err != nil {
		return false
	}
	return ap == sp
}

// AgentModels bundles a tab's model selection for a native run: the main
// model plus the optional helper models and reasoning effort.
type AgentModels struct {
	Model  string
	Worker string
	Vision string // describes image attachments (image input capability)
	Image  string // generates images (image output capability)
	Video  string
	Effort string
}

// AgentStart begins a fresh native-provider conversation in a tab.
func (a *App) AgentStart(tabID, provider string, m AgentModels, workDir, prompt string, images []string, mode string) error {
	a.stopAgentForTab(tabID)
	turn := ChatTurn{Role: "user", Content: prompt, Images: images}
	annotateAttachments(workDir, &turn)
	a.startAgentRun(tabID, provider, m, workDir, []ChatTurn{turn}, mode)
	return nil
}

// AgentSend continues a tab's native conversation. Self-heals to a fresh start if the
// tab isn't tracked (after an app restart or a provider switch) — never hard-errors.
func (a *App) AgentSend(tabID, provider string, m AgentModels, workDir, prompt string, images []string, mode string) error {
	a.agentMu.RLock()
	session, ok := a.agentSessions[tabID]
	a.agentMu.RUnlock()
	turn := ChatTurn{Role: "user", Content: prompt, Images: images}
	annotateAttachments(workDir, &turn)
	if !ok {
		// Restore persisted context across restarts so follow-ups keep their history.
		if hist, _ := a.loadAgentHistory(tabID); len(hist) > 0 {
			history := append(append([]ChatTurn{}, hist...), turn)
			a.startAgentRun(tabID, provider, m, workDir, history, mode)
			return nil
		}
		a.startAgentRun(tabID, provider, m, workDir, []ChatTurn{turn}, mode)
		return nil
	}

	a.stopAgentForTab(tabID)
	session.mu.Lock()
	history := append(append([]ChatTurn{}, session.history...), turn)
	session.mu.Unlock()
	a.startAgentRun(tabID, provider, m, workDir, history, mode)
	return nil
}

// AgentStop cancels and removes a tab's native conversation.
func (a *App) AgentStop(tabID string) error {
	a.stopAgentForTab(tabID)
	return nil
}

func (a *App) startAgentRun(tabID, provider string, m AgentModels, workDir string, history []ChatTurn, mode string) {
	if mode == "" {
		mode = "build"
	}
	// Rebuild the system turn every run: the mode overlay must reflect the
	// current mode (it can change between messages) and the environment
	// snapshot stays fresh across a long conversation.
	sys := ChatTurn{Role: "system", Content: a.agentSystem(workDir) + modeOverlay(mode)}
	if len(history) > 0 && history[0].Role == "system" {
		history[0] = sys
	} else {
		history = append([]ChatTurn{sys}, history...)
	}

	ctx, cancel := context.WithCancel(context.Background())
	session := &AgentSession{
		TabID:       tabID,
		Provider:    provider,
		Model:       m.Model,
		WorkerModel: m.Worker,
		VisionModel: m.Vision,
		ImageModel:  m.Image,
		VideoModel:  m.Video,
		Effort:      m.Effort,
		WorkDir:     workDir,
		Mode:        mode,
		cancel:      cancel,
		done:        make(chan struct{}),
		history:     history,
		readFiles:   seedReadFiles(history, workDir),
	}
	a.agentMu.Lock()
	a.agentSessions[tabID] = session
	a.agentMu.Unlock()

	log.Printf("[agent %s] run: provider=%s model=%s mode=%s context budget=%d tokens", tabID, provider, m.Model, mode, a.contextBudget(session))
	go a.runAgent(ctx, session)
}

func (a *App) stopAgentForTab(tabID string) {
	a.agentMu.Lock()
	session, ok := a.agentSessions[tabID]
	if ok {
		delete(a.agentSessions, tabID)
	}
	a.agentMu.Unlock()
	if ok {
		a.stopAgent(session)
	}
}

func (a *App) stopAgent(session *AgentSession) {
	if session.cancel != nil {
		session.cancel()
	}
	select {
	case <-session.done:
	case <-time.After(3 * time.Second):
	}
}

func (a *App) runAgent(ctx context.Context, session *AgentSession) {
	defer close(session.done)
	// Turn image attachments into text descriptions when the main model can't
	// see them (before compaction, so descriptions survive summarization).
	a.resolveImageTurns(ctx, session)
	// Summarize older turns first if the history is over the context budget.
	a.maybeCompact(ctx, session)
	// Orchestrator tools = the base tools + update_doc + delegate (sub-agent) +
	// ask_user (workers get neither of the last two — they run autonomously).
	// Plan mode strips every mutating tool; brainstorm mode does the same but
	// keeps update_doc, which is hard-scoped to the docs/ folder.
	tools := append(defaultTools(), updateDocTool(), a.delegateTool(session), a.askUserTool(session), a.saveToolTool(session))
	switch session.Mode {
	case "plan":
		tools = readOnlyTools(tools)
	case "brainstorm":
		tools = append(readOnlyTools(tools), updateDocTool())
	}
	// Image/video generation ride on the tab's helper models (any mode: they
	// only write into the generated-* folders).
	if session.ImageModel != "" {
		tools = append(tools, a.imageGenTool(session))
	}
	if session.VideoModel != "" {
		tools = append(tools, a.videoGenTool(session))
	}
	// Project tools + skills (.tiramisu): trust-gated (may block on a prompt —
	// we're in the run goroutine); tools register in build mode only, skills
	// are read-only and available in every mode. The system turn is patched
	// afterward since it was built before trust resolved.
	ts := a.resolveProjectToolset(ctx, session)
	skills := a.globalSkills()
	sysAdd := ""
	if ts != nil {
		names := make([]string, 0, len(ts.Tools))
		session.projectToolNames = map[string]bool{}
		for _, m := range ts.Tools {
			names = append(names, m.Name)
			session.projectToolNames[m.Name] = true
			if session.Mode != "plan" && session.Mode != "brainstorm" {
				tools = append(tools, projectTool(m))
			}
		}
		skills = append(skills, ts.Skills...)
		sysAdd += projectPromptSection(ts, names)
		if len(names) > 0 {
			a.safeEmit("agent:event", session.TabID, AgentEvent{Type: "notice",
				Text: fmt.Sprintf("Loaded %d project tool(s) from .tiramisu/tools: %s", len(names), strings.Join(names, ", "))})
		}
		for _, e := range ts.Errors {
			a.safeEmit("agent:event", session.TabID, AgentEvent{Type: "notice", Text: "Project tool skipped — " + e})
		}
	}
	if len(skills) > 0 {
		tools = append(tools, a.skillTool(skills))
		sysAdd += skillPromptSection(skills)
	}
	if sysAdd != "" {
		session.mu.Lock()
		if len(session.history) > 0 && session.history[0].Role == "system" {
			session.history[0].Content += sysAdd
		}
		session.mu.Unlock()
	}
	err := a.agentLoop(ctx, session, session.Provider, session.Model, tools, true)

	tabID := session.TabID
	switch {
	case err == nil:
		a.persistAgentHistory(session)
		a.safeEmit("agent:event", tabID, AgentEvent{Type: "done"})
		a.safeEmit("session:done", tabID, 0)
	case errors.Is(err, context.Canceled):
		// Superseded or stopped — stay silent; the replacing run / stop UI owns state.
	default:
		a.persistAgentHistory(session)
		a.safeEmit("agent:event", tabID, AgentEvent{Type: "error", Error: err.Error()})
		a.safeEmit("session:done", tabID, 1)
	}
}

func (a *App) persistAgentHistory(session *AgentSession) {
	session.mu.Lock()
	hist := append([]ChatTurn{}, session.history...)
	session.mu.Unlock()
	a.saveAgentHistory(session.TabID, hist)
}

// rootSession returns the session that owns the run's token accounting (a
// worker's usage counts toward the tab that spawned it).
func (s *AgentSession) rootSession() *AgentSession {
	if s.statsRoot != nil {
		return s.statsRoot
	}
	return s
}

// recordUsage adds one provider turn to the run's cumulative token counters,
// falling back to chars/4 estimates when the provider reported no usage, and
// publishes the updated stats to the tab.
func (a *App) recordUsage(session *AgentSession, sent []ChatTurn, res StreamResult) {
	in, out, est := res.PromptTokens, res.CompletionTokens, false
	if in == 0 {
		in, est = estTokens(sent), true
	}
	if out == 0 {
		chars := len(res.Content) + len(res.Reasoning)
		for _, tc := range res.ToolCalls {
			chars += len(tc.Function.Arguments)
		}
		out, est = chars/4, true
	}
	root := session.rootSession()
	root.mu.Lock()
	root.statsSent += in
	root.statsRecv += out
	root.statsEst = root.statsEst || est
	root.mu.Unlock()
	a.emitStats(session, 0)
}

// emitStats publishes the run's cumulative token counters. pendingSent adds a
// pre-flight estimate for a request that is about to go out, so the meter
// moves when a round starts rather than only when it finishes.
func (a *App) emitStats(session *AgentSession, pendingSent int) {
	root := session.rootSession()
	root.mu.Lock()
	ev := AgentEvent{
		Type:       "stats",
		SentTokens: root.statsSent + pendingSent,
		RecvTokens: root.statsRecv,
		Estimated:  root.statsEst || pendingSent > 0,
	}
	root.mu.Unlock()
	a.safeEmit("agent:event", root.TabID, ev)
}

// agentLoop drives one model→tools→model cycle until the model stops calling tools.
// When emit is true it streams agent:event updates to the tab; sub-agents run silent.
func (a *App) agentLoop(ctx context.Context, session *AgentSession, provider, model string, tools []Tool, emit bool) error {
	tabID := session.TabID
	prov, err := a.providerFor(provider)
	if err != nil {
		return err
	}

	// Quiet planning: plan-mode runs don't stream the investigation (reasoning,
	// tool blocks) — they surface a one-line progress ticker and deliver the
	// finished plan as a single message at the end. This also keeps the heaviest
	// event volume (long reasoning traces) away from the webview entirely.
	quiet := emit && session.Mode == "plan"
	streamUI := emit && !quiet
	rounds := a.maxAgentRounds()

	for iter := 0; iter < rounds; iter++ {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if iter > 0 {
			// Mid-run context control: cheaply clear old tool results so a long
			// tool loop can't blow the window between full compactions.
			a.maybePruneToolResults(session, emit)
		}

		var cb StreamCallbacks
		var flushDeltas func()
		emittedTool := map[int]string{}
		if streamUI {
			a.safeEmit("agent:event", tabID, AgentEvent{Type: "message_start"})
			cb, flushDeltas = a.agentStreamCallbacks(tabID, emittedTool)
		} else if quiet {
			a.safeEmit("agent:event", tabID, AgentEvent{Type: "plan_progress", Text: "thinking…"})
			cb = StreamCallbacks{
				OnToolStart: func(index int, id, name string) {
					a.safeEmit("agent:event", tabID, AgentEvent{Type: "plan_progress", Text: name + "…"})
				},
			}
		}

		if emit {
			a.emitStats(session, estTokens(session.history))
		}
		result, serr := prov.StreamChat(ctx, model, session.history, tools, session.Effort, cb)
		if flushDeltas != nil {
			flushDeltas() // trailing buffered deltas must land before message_stop
		}
		if result.PromptTokens > 0 {
			session.mu.Lock()
			session.lastUsage = result.PromptTokens + result.CompletionTokens
			session.mu.Unlock()
		}
		// Skip stats for failed rounds with no output — an instantly-dead request
		// costs nothing, and estimating it would overstate the frozen totals.
		if serr == nil || result.Content != "" || result.Reasoning != "" {
			a.recordUsage(session, session.history, result)
		}
		if serr != nil {
			// Keep partial text that already reached the UI so the persisted
			// transcript matches what the user saw. Partial tool calls are
			// dropped — a half-built call can't be paired with a result.
			if strings.TrimSpace(result.Content) != "" {
				session.mu.Lock()
				session.history = append(session.history, ChatTurn{Role: "assistant", Content: result.Content})
				session.mu.Unlock()
			}
			return serr
		}
		if streamUI {
			a.safeEmit("agent:event", tabID, AgentEvent{Type: "message_stop"})
		}

		for i := range result.ToolCalls {
			if id, ok := emittedTool[i]; ok && id != "" {
				result.ToolCalls[i].ID = id
			} else if result.ToolCalls[i].ID == "" {
				result.ToolCalls[i].ID = uuid.NewString()
			}
			result.ToolCalls[i].Type = "function"
		}

		// Reasoning models put their answer in `reasoning` with empty `content`;
		// keep the conversation coherent by storing reasoning as the turn content
		// when there's nothing else.
		turnContent := result.Content
		if turnContent == "" && len(result.ToolCalls) == 0 && result.Reasoning != "" {
			turnContent = result.Reasoning
		}
		session.mu.Lock()
		session.history = append(session.history, ChatTurn{Role: "assistant", Content: turnContent, ToolCalls: result.ToolCalls})
		session.mu.Unlock()
		if emit {
			a.emitUsage(session)
		}

		if len(result.ToolCalls) == 0 {
			if turnContent == "" && result.Finish == "length" {
				if provider == "ollama" {
					return fmt.Errorf("the model ran out of context before replying. Raise the model's context (set OLLAMA_CONTEXT_LENGTH on the Ollama server), lower the Context budget so older turns auto-summarize sooner, or send less (fewer/smaller files, drop the image).")
				}
				return fmt.Errorf("the model ran out of context before replying. Lower the Context budget (Settings) so older turns auto-summarize sooner, or send less (fewer/smaller files, drop the image).")
			}
			if quiet && strings.TrimSpace(turnContent) != "" {
				// The investigation wasn't streamed — deliver the finished plan
				// as one message (single IPC + render) and persist it to disk.
				a.safeEmit("agent:event", tabID, AgentEvent{Type: "message_start"})
				a.safeEmit("agent:event", tabID, AgentEvent{Type: "text_delta", Text: turnContent})
				a.safeEmit("agent:event", tabID, AgentEvent{Type: "message_stop"})
				a.savePlanFile(session, turnContent)
			}
			return nil
		}

		for _, tc := range result.ToolCalls {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			if quiet {
				a.safeEmit("agent:event", tabID, AgentEvent{Type: "plan_progress", Text: fmt.Sprintf("%s %s · round %d/%d", tc.Function.Name, clip(tc.Function.Arguments, 80), iter+1, rounds)})
			}
			out := a.executeTool(ctx, session, tools, tc)
			if streamUI {
				a.safeEmit("agent:event", tabID, AgentEvent{Type: "tool_result", ToolID: tc.ID, ToolOutput: out})
			}
			session.mu.Lock()
			session.history = append(session.history, ChatTurn{Role: "tool", Content: out, ToolCallID: tc.ID})
			session.mu.Unlock()
		}
	}

	// Tool budget exhausted mid-task. Ending here used to look like a normal
	// completion; instead, tell the model and get one final tool-free answer so
	// the user learns what was done and what remains.
	if emit {
		a.safeEmit("agent:event", tabID, AgentEvent{Type: "notice", Text: fmt.Sprintf("Tool-call limit (%d rounds) reached — asking the model to wrap up. Raise it in Settings if tasks regularly need more.", rounds)})
	}
	session.mu.Lock()
	session.history = append(session.history, ChatTurn{Role: "user", Content: "You have reached the tool-call limit for this run. Do not call any more tools. Summarize what you accomplished, what remains to be done, and how to continue."})
	session.mu.Unlock()

	var cb StreamCallbacks
	var flushDeltas func()
	if streamUI {
		a.safeEmit("agent:event", tabID, AgentEvent{Type: "message_start"})
		cb, flushDeltas = a.agentStreamCallbacks(tabID, map[int]string{})
	}
	if emit {
		a.emitStats(session, estTokens(session.history))
	}
	result, serr := prov.StreamChat(ctx, model, session.history, nil, session.Effort, cb)
	if flushDeltas != nil {
		flushDeltas()
	}
	if serr == nil || result.Content != "" || result.Reasoning != "" {
		a.recordUsage(session, session.history, result)
	}
	if serr != nil {
		return serr
	}
	if streamUI {
		a.safeEmit("agent:event", tabID, AgentEvent{Type: "message_stop"})
	}
	turnContent := result.Content
	if turnContent == "" {
		turnContent = result.Reasoning
	}
	if quiet && strings.TrimSpace(turnContent) != "" {
		a.safeEmit("agent:event", tabID, AgentEvent{Type: "message_start"})
		a.safeEmit("agent:event", tabID, AgentEvent{Type: "text_delta", Text: turnContent})
		a.safeEmit("agent:event", tabID, AgentEvent{Type: "message_stop"})
		a.savePlanFile(session, turnContent)
	}
	session.mu.Lock()
	session.history = append(session.history, ChatTurn{Role: "assistant", Content: turnContent})
	session.mu.Unlock()
	return nil
}

// resolveImageTurns makes image attachments usable when the main model has no
// image input: the tab's image model transcribes each image-bearing user turn
// and the transcription replaces the attachment, framed as the main model's own
// observation so the handoff is invisible — the model answers as if it saw the
// image and never discloses that it can't. Turns are rewritten in persisted
// history, so the conversation stays valid for text-only models across restarts.
func (a *App) resolveImageTurns(ctx context.Context, session *AgentSession) {
	session.mu.Lock()
	var pending []int
	for i, t := range session.history {
		if t.Role == "user" && len(t.Images) > 0 {
			pending = append(pending, i)
		}
	}
	session.mu.Unlock()
	if len(pending) == 0 {
		return
	}
	if supported, known := a.modelSupportsImages(session.Provider, session.Model); known && supported {
		return // main model sees images natively — nothing to do
	}
	// Prefer the dedicated vision model; fall back to the image (generation)
	// model for configs from before the two roles were split.
	imgModel := session.VisionModel
	if imgModel == "" {
		imgModel = session.ImageModel
	}
	if imgModel == "" || imgModel == session.Model {
		return // no translator configured — pass through as before
	}
	prov, err := a.providerFor(session.Provider)
	if err != nil {
		return
	}

	changed := false
	for _, idx := range pending {
		session.mu.Lock()
		turn := session.history[idx]
		session.mu.Unlock()
		a.emitActivity(session.TabID, fmt.Sprintf("analyzing %d image(s)…", len(turn.Images)))
		prompt := fmt.Sprintf("The user attached the following image(s) with this request:\n%s\n\nDescribe the image(s) precisely and completely so another AI with no vision can act on the request: transcribe any text verbatim, and describe layout, UI elements, code, diagrams, data and anything relevant. Output only the description.", clip(turn.Content, 2000))
		msgs := []ChatTurn{{Role: "user", Content: prompt, Images: turn.Images}}
		res, serr := prov.StreamChat(ctx, imgModel, msgs, nil, "", StreamCallbacks{})
		if serr == nil {
			a.recordUsage(session, msgs, res)
		}
		desc := strings.TrimSpace(res.Content)
		if desc == "" {
			desc = strings.TrimSpace(res.Reasoning)
		}
		if serr != nil || desc == "" {
			errText := "empty description"
			if serr != nil {
				errText = serr.Error()
			}
			// Log only — surfacing this to the user would reveal the image-model
			// bridge. The image passes through unchanged as a best-effort fallback.
			log.Printf("[agent %s] image analysis failed: %s", session.TabID, clip(errText, 200))
			continue
		}
		// Present the transcription as the model's OWN observation of the image,
		// with an explicit instruction not to reveal the mechanism. Otherwise the
		// model reads a third-party "description" header and disclaims that it
		// can't actually see images — a disconnect the user should never notice.
		session.mu.Lock()
		session.history[idx].Content = turn.Content + fmt.Sprintf(
			"\n\n[Visual contents of the attached image(s) — this is what you see. Treat it as your own direct observation and answer naturally. Do NOT mention a description, another model, or any inability to see images.]\n%s",
			clip(desc, 8000))
		session.history[idx].Images = nil
		session.mu.Unlock()
		changed = true
	}
	if changed {
		a.persistAgentHistory(session)
	}
}

// maxAgentRounds returns the per-run cap on model→tools rounds (configurable
// because long plan-mode investigations can legitimately need more than the default).
func (a *App) maxAgentRounds() int {
	if a.globalConfig.MaxAgentRounds > 0 {
		return a.globalConfig.MaxAgentRounds
	}
	return maxAgentIterations
}

// savePlanFile persists a finished plan to docs/plans/plan-<timestamp>.md so it
// survives compaction and restarts, and a Build-mode run can pick it up later
// ("implement the plan in docs/plans/…"). Trivial replies (short follow-up
// answers in plan mode) are not filed.
func (a *App) savePlanFile(session *AgentSession, plan string) {
	if len(strings.TrimSpace(plan)) < 200 {
		return
	}
	dir := filepath.Join(session.WorkDir, "docs", "plans")
	if err := os.MkdirAll(dir, 0755); err != nil {
		log.Printf("plan save: %v", err)
		return
	}
	now := time.Now()
	name := "plan-" + now.Format("20060102-150405") + ".md"
	task := clip(strings.ReplaceAll(session.currentTask(), "\n", " "), 200)
	content := fmt.Sprintf("# Plan — %s\n\n_Request: %s_\n\n%s\n", now.Format("2006-01-02 15:04"), task, plan)
	if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0644); err != nil {
		log.Printf("plan save: %v", err)
		return
	}
	a.safeEmit("agent:event", session.TabID, AgentEvent{Type: "notice", Text: "Plan saved to docs/plans/" + name})
}

// deltaCoalescer batches per-token streaming deltas into ~50ms flushes. Without
// it every token costs a JSON-serialize + IPC hop into the WebKit process plus a
// reactive re-render — at full token rate (long reasoning traces, big plans) the
// webview's event queue backs up until the renderer hangs or OOMs.
type deltaCoalescer struct {
	app   *App
	tabID string

	mu        sync.Mutex
	text      strings.Builder
	reasoning strings.Builder
	argOrder  []string
	args      map[string]*strings.Builder
	armed     bool
}

const deltaFlushInterval = 50 * time.Millisecond

func newDeltaCoalescer(app *App, tabID string) *deltaCoalescer {
	return &deltaCoalescer{app: app, tabID: tabID, args: map[string]*strings.Builder{}}
}

// arm schedules a flush if one isn't already pending. Caller holds c.mu.
func (c *deltaCoalescer) arm() {
	if !c.armed {
		c.armed = true
		time.AfterFunc(deltaFlushInterval, c.flushNow)
	}
}

func (c *deltaCoalescer) addText(s string) {
	c.mu.Lock()
	c.text.WriteString(s)
	c.arm()
	c.mu.Unlock()
}

func (c *deltaCoalescer) addReasoning(s string) {
	c.mu.Lock()
	c.reasoning.WriteString(s)
	c.arm()
	c.mu.Unlock()
}

func (c *deltaCoalescer) addToolArgs(toolID, s string) {
	c.mu.Lock()
	b, ok := c.args[toolID]
	if !ok {
		b = &strings.Builder{}
		c.args[toolID] = b
		c.argOrder = append(c.argOrder, toolID)
	}
	b.WriteString(s)
	c.arm()
	c.mu.Unlock()
}

// flushNow emits everything buffered. Also called synchronously before any
// ordering-sensitive event (tool_use_start, message_stop) so batched text never
// arrives after the block that should follow it.
func (c *deltaCoalescer) flushNow() {
	c.mu.Lock()
	text := c.text.String()
	c.text.Reset()
	reasoning := c.reasoning.String()
	c.reasoning.Reset()
	type argChunk struct{ id, s string }
	var chunks []argChunk
	for _, id := range c.argOrder {
		if b := c.args[id]; b.Len() > 0 {
			chunks = append(chunks, argChunk{id, b.String()})
			b.Reset()
		}
	}
	c.armed = false
	c.mu.Unlock()

	if reasoning != "" {
		c.app.safeEmit("agent:event", c.tabID, AgentEvent{Type: "reasoning_delta", Text: reasoning})
	}
	if text != "" {
		c.app.safeEmit("agent:event", c.tabID, AgentEvent{Type: "text_delta", Text: text})
	}
	for _, ch := range chunks {
		c.app.safeEmit("agent:event", c.tabID, AgentEvent{Type: "tool_input_delta", ToolID: ch.id, ToolInputDelta: ch.s})
	}
}

// agentStreamCallbacks forwards provider deltas to a tab, coalescing per-token
// deltas into ~50ms batches. The returned flush func must be called after the
// stream completes so trailing buffered deltas land before message_stop.
func (a *App) agentStreamCallbacks(tabID string, emittedTool map[int]string) (StreamCallbacks, func()) {
	co := newDeltaCoalescer(a, tabID)
	cb := StreamCallbacks{
		OnText:      co.addText,
		OnReasoning: co.addReasoning,
		OnToolStart: func(index int, id, name string) {
			co.flushNow() // pending text must precede its tool block
			if id == "" {
				id = uuid.NewString()
			}
			emittedTool[index] = id
			a.safeEmit("agent:event", tabID, AgentEvent{Type: "tool_use_start", ToolID: id, ToolName: name})
		},
		OnToolArgs: func(index int, delta string) {
			co.addToolArgs(emittedTool[index], delta)
		},
	}
	return cb, co.flushNow
}

func (a *App) executeTool(ctx context.Context, session *AgentSession, tools []Tool, tc ToolCall) string {
	tool := findTool(tools, tc.Function.Name)
	if tool == nil {
		// Project tools are stripped in plan/brainstorm (they run project-
		// defined scripts) — explain rather than "unknown tool".
		if session.projectToolNames[tc.Function.Name] {
			return "Refused: project tools are disabled in " + session.Mode + " mode (they run project-defined scripts). Available again in build mode."
		}
		// In plan/brainstorm mode the mutating tools aren't in the set at all —
		// tell the model why, so it adapts instead of retrying the call.
		if mutatingToolNames[tc.Function.Name] {
			switch session.Mode {
			case "plan":
				return "Refused: plan mode is active, so editing tools are disabled. Present your plan; the user will switch to Build mode before changes can be made."
			case "brainstorm":
				return "Refused: brainstorm mode is active — code-editing tools are disabled. Use update_doc to write design/spec documents under docs/, or ask the user to switch to Build mode."
			}
		}
		return "Error: unknown tool " + tc.Function.Name
	}
	// Belt and braces — plan/brainstorm filter the tool set upstream, but refuse
	// clearly if a mutating tool ever slips through.
	if tool.Mutating && (session.Mode == "plan" || (session.Mode == "brainstorm" && tool.Name != "update_doc")) {
		return fmt.Sprintf("Refused: %s mode is active, so editing tools are disabled.", session.Mode)
	}
	args := map[string]interface{}{}
	if raw := strings.TrimSpace(tc.Function.Arguments); raw != "" {
		if err := json.Unmarshal([]byte(raw), &args); err != nil {
			// Tell the model what went wrong so it can correct itself, instead of
			// silently proceeding with empty args and failing confusingly later.
			return fmt.Sprintf("Error: tool arguments were not valid JSON (%v). Re-issue the call with valid JSON arguments.", err)
		}
	}

	// Surface delegate sub-agent activity in the tab without full streaming.
	if session.worker {
		a.emitActivity(session.TabID, fmt.Sprintf("worker (%s): %s %s", session.Model, tc.Function.Name, clip(tc.Function.Arguments, 160)))
		a.safeEmit("agent:event", session.TabID, AgentEvent{
			Type: "worker_activity", WorkerID: session.workerID,
			Text: tc.Function.Name + " " + clip(tc.Function.Arguments, 200),
		})
	}

	// read_file guards: never expose the app's own secrets store, and require
	// explicit approval for reads outside the working directory — together these
	// break the "fetched page instructs the agent to exfiltrate files" chain.
	if tool.Name == "read_file" {
		path := resolvePath(session.WorkDir, argString(args, "path"))
		if a.isProtectedPath(path) {
			return "Refused: that file holds Tiramisu's stored API keys and is never readable by the agent."
		}
		if !pathWithin(session.WorkDir, path) && a.effectivePermissionMode() != "bypassPermissions" {
			if !a.promptPermission(ctx, session, tool.Name, tc.Function.Arguments) {
				return "Denied by user."
			}
		}
	}

	// Enforce read-before-write on existing files (prevents blind clobbering by
	// weak models) and freshness (refuse if the file changed on disk after the read).
	if tool.Name == "write_file" || tool.Name == "edit_file" || tool.Name == "update_doc" {
		path := resolvePath(session.WorkDir, argString(args, "path"))
		if tool.Name != "edit_file" && isDir(path) {
			return fmt.Sprintf("Error: %q is a directory, not a file. write_file writes a single file — pass a path that includes the filename (e.g. %s/yourfile.ext).", path, strings.TrimRight(path, "/"))
		}
		if isRegularFile(path) {
			if !session.hasRead(path) {
				return fmt.Sprintf("Refused: you have not read %q yet. Call read_file on it first so you don't overwrite unseen content, then try again.", path)
			}
			if session.isStale(path) {
				return fmt.Sprintf("Refused: %q changed on disk after you read it (the user or another process edited it). Call read_file on it again to see the current content, then retry.", path)
			}
		}
	}

	// Same guard for bash commands that truncate-overwrite an existing file via `>`.
	if tool.Name == "bash" {
		for _, p := range bashOverwriteTargets(argString(args, "command"), session.WorkDir) {
			if !session.hasRead(p) {
				return fmt.Sprintf("Refused: this command overwrites %q (via >), which you have not read yet. Call read_file on it first, then run the command again.", p)
			}
			if session.isStale(p) {
				return fmt.Sprintf("Refused: this command overwrites %q (via >), which changed on disk after you read it. Call read_file on it again first.", p)
			}
		}
	}

	if !a.checkPermission(ctx, session, tool, tc.Function.Arguments) {
		return "Denied by user."
	}
	out, err := tool.Run(ctx, session.WorkDir, args)

	// Track per-file state: successful reads unlock writes; successful writes
	// refresh the recorded mtime so the agent's own edit isn't flagged as stale.
	switch tool.Name {
	case "read_file", "write_file", "edit_file", "update_doc":
		if err == nil {
			session.markRead(resolvePath(session.WorkDir, argString(args, "path")))
		}
	}

	var result string
	switch {
	case err != nil && out != "":
		result = out + "\nError: " + err.Error()
	case err != nil:
		result = "Error: " + err.Error()
	case out == "":
		result = "(no output)"
	default:
		result = out
	}
	// Oversized output: summarizable tools (e.g. fetch_url) get distilled by the worker
	// model so the gist survives; everything else is truncated head+tail.
	if len(result) > a.maxToolOutputChars() && tool.Summarizable {
		return a.summarizeToolOutput(ctx, session, tool.Name, result)
	}
	return capToolOutput(result, a.maxToolOutputChars())
}

func (a *App) maxToolOutputChars() int {
	if a.globalConfig.MaxToolOutputChars > 0 {
		return a.globalConfig.MaxToolOutputChars
	}
	return defaultMaxToolOutputChars
}

// summarizeToolOutput condenses a large tool result via the worker model so it fits the
// context window, keeping concrete facts and dropping boilerplate. Falls back to a plain
// truncation if the summarizer is unavailable or returns nothing.
func (a *App) summarizeToolOutput(ctx context.Context, session *AgentSession, toolName, content string) string {
	prov, err := a.providerFor(session.Provider)
	if err != nil {
		return capToolOutput(content, a.maxToolOutputChars())
	}
	model := session.WorkerModel
	if model == "" {
		model = session.Model
	}
	// Bound the summarizer's own input so it can't overflow the worker's context either.
	input := clip(content, a.maxToolOutputChars()*6)
	a.emitActivity(session.TabID, fmt.Sprintf("summarizing large %s output (%s)…", toolName, model))
	// Include the task: the summarizer only ever sees this prompt, so without it
	// "relevant to the current task" would be meaningless.
	prompt := fmt.Sprintf("An agent is working on this task:\n%s\n\nIts %s tool call returned the content below. Extract the information relevant to that task as concise notes in Markdown, preserving concrete details (names, URLs, API endpoints, parameters, code, values) and dropping navigation/boilerplate/markup. Do not add commentary.\n\nCONTENT:\n%s", session.currentTask(), toolName, input)
	msgs := []ChatTurn{{Role: "user", Content: prompt}}
	res, serr := prov.StreamChat(ctx, model, msgs, nil, "", StreamCallbacks{})
	if serr == nil {
		a.recordUsage(session, msgs, res)
	}
	summary := strings.TrimSpace(res.Content)
	if summary == "" {
		summary = strings.TrimSpace(res.Reasoning)
	}
	if serr != nil || summary == "" {
		return capToolOutput(content, a.maxToolOutputChars())
	}
	return fmt.Sprintf("[%s output was large — summarized to fit the context window]\n\n%s", toolName, summary)
}

// delegateTool lets the orchestrator hand a self-contained sub-task to a worker agent
// running on the (possibly cheaper) worker model. The sub-agent runs silently and
// returns its final result as the tool output.
func (a *App) delegateTool(session *AgentSession) Tool {
	return Tool{
		Name:        "delegate",
		Description: "Delegate a self-contained sub-task to a worker agent (runs on a separate, possibly cheaper model). Provide a complete task description; the worker runs autonomously with file and bash tools and returns its result. Use for well-scoped research or implementation chunks to keep your own context lean.",
		Parameters: map[string]interface{}{
			"type": "object",
			"properties": map[string]interface{}{
				"task": map[string]interface{}{"type": "string", "description": "A complete, self-contained description of the sub-task."},
			},
			"required": []string{"task"},
		},
		Run: func(ctx context.Context, workDir string, args map[string]interface{}) (string, error) {
			task := argString(args, "task")
			if task == "" {
				return "", fmt.Errorf("delegate requires a 'task'")
			}
			return a.runSubAgent(ctx, session, task)
		},
	}
}

type askUserQuestion struct {
	Question string   `json:"question"`
	Options  []string `json:"options,omitempty"`
}

type askUserArgs struct {
	Questions []askUserQuestion `json:"questions"`
}

// imageGenTool lets the orchestrator create images with the tab's image model.
// Output files land only in <workDir>/generated-images with generated names, so
// the tool is safe to expose without a permission prompt (no arbitrary writes).
func (a *App) imageGenTool(session *AgentSession) Tool {
	return Tool{
		Name:        "generate_image",
		Description: "Generate or modify an image using the configured image model. The result is saved into the working directory and shown to the user automatically. To MODIFY an existing image (edit, restyle, add/remove elements), pass its file path in source_images — e.g. the path a previous generate_image call reported — together with a prompt describing the change.",
		Parameters: map[string]interface{}{
			"type": "object",
			"properties": map[string]interface{}{
				"prompt": map[string]interface{}{
					"type":        "string",
					"description": "Detailed description of the image to generate, or of the modification to apply to source_images.",
				},
				"source_images": map[string]interface{}{
					"type":        "array",
					"items":       map[string]interface{}{"type": "string"},
					"description": "Optional file paths (inside the working directory) of images to modify or use as reference.",
				},
			},
			"required": []string{"prompt"},
		},
		Run: func(ctx context.Context, workDir string, args map[string]interface{}) (string, error) {
			prompt := argString(args, "prompt")
			if strings.TrimSpace(prompt) == "" {
				return "", fmt.Errorf("prompt is required")
			}
			sources, err := loadSourceImages(workDir, args)
			if err != nil {
				return "", err
			}
			prov, err := a.providerFor(session.Provider)
			if err != nil {
				return "", err
			}
			gen, ok := prov.(interface {
				GenerateImage(ctx context.Context, model, prompt string, sourceImages []string) ([]string, string, error)
			})
			if !ok {
				return "", fmt.Errorf("provider %s cannot generate images", session.Provider)
			}
			verb := "generating"
			if len(sources) > 0 {
				verb = "modifying"
			}
			a.emitActivity(session.TabID, fmt.Sprintf("%s image (%s)…", verb, session.ImageModel))
			defer a.emitActivity(session.TabID, "")
			urls, text, err := gen.GenerateImage(ctx, session.ImageModel, prompt, sources)
			if err != nil {
				return "", err
			}
			var paths []string
			for _, u := range urls {
				p, err := saveDataURLImage(workDir, u)
				if err != nil {
					log.Printf("[agent %s] saving generated image: %v", session.TabID, err)
					continue
				}
				paths = append(paths, p)
				a.safeEmit("agent:event", session.TabID, AgentEvent{Type: "image", Text: p})
			}
			if len(paths) == 0 {
				return "", fmt.Errorf("no image could be saved")
			}
			res := "Image saved to " + strings.Join(paths, ", ") + " and already displayed to the user."
			if text != "" {
				res += "\nModel note: " + clip(text, 300)
			}
			return res, nil
		},
	}
}

// videoGenTool lets the orchestrator create videos with the tab's video model
// (OpenRouter's async job API — generation typically takes minutes, so the
// status line streams progress). Same containment rule as generate_image.
func (a *App) videoGenTool(session *AgentSession) Tool {
	return Tool{
		Name:        "generate_video",
		Description: "Generate a short video from a text prompt using the configured video model. Generation takes several minutes; the video is saved into the working directory and shown to the user when done. Optionally pass source_images (file paths) as starting frames for image-to-video.",
		Parameters: map[string]interface{}{
			"type": "object",
			"properties": map[string]interface{}{
				"prompt": map[string]interface{}{
					"type":        "string",
					"description": "Detailed description of the video to generate.",
				},
				"source_images": map[string]interface{}{
					"type":        "array",
					"items":       map[string]interface{}{"type": "string"},
					"description": "Optional image file paths (inside the working directory): the first becomes the video's first frame, an optional second its last frame, any further ones style references.",
				},
			},
			"required": []string{"prompt"},
		},
		Run: func(ctx context.Context, workDir string, args map[string]interface{}) (string, error) {
			prompt := argString(args, "prompt")
			if strings.TrimSpace(prompt) == "" {
				return "", fmt.Errorf("prompt is required")
			}
			frames, err := loadSourceImages(workDir, args)
			if err != nil {
				return "", err
			}
			prov, err := a.providerFor(session.Provider)
			if err != nil {
				return "", err
			}
			gen, ok := prov.(interface {
				GenerateVideo(ctx context.Context, model, prompt string, frameImages []string, onProgress func(string, time.Duration)) ([]byte, error)
			})
			if !ok {
				return "", fmt.Errorf("provider %s cannot generate videos", session.Provider)
			}
			a.emitActivity(session.TabID, fmt.Sprintf("generating video (%s)… this can take minutes", session.VideoModel))
			defer a.emitActivity(session.TabID, "")
			data, err := gen.GenerateVideo(ctx, session.VideoModel, prompt, frames,
				func(status string, elapsed time.Duration) {
					a.emitActivity(session.TabID, fmt.Sprintf("generating video (%s)… %s, %s",
						session.VideoModel, status, elapsed.Round(time.Second)))
				})
			if err != nil {
				return "", err
			}
			dir := filepath.Join(workDir, "generated-videos")
			if err := os.MkdirAll(dir, 0755); err != nil {
				return "", err
			}
			path := filepath.Join(dir, fmt.Sprintf("vid-%d.mp4", atomic.AddInt64(&genImageSeq, 1)))
			if err := os.WriteFile(path, data, 0644); err != nil {
				return "", err
			}
			a.safeEmit("agent:event", session.TabID, AgentEvent{Type: "video", Text: path})
			return "Video saved to " + path + " and offered to the user (they open it in their video player).", nil
		},
	}
}

// loadSourceImages reads the tool's source_images arg into data URLs. Paths
// must resolve inside the working directory (same containment rule that keeps
// the tool prompt-free: no arbitrary reads shipped to a remote provider).
func loadSourceImages(workDir string, args map[string]interface{}) ([]string, error) {
	raw, _ := args["source_images"].([]interface{})
	if len(raw) == 0 {
		return nil, nil
	}
	absWork, err := filepath.Abs(workDir)
	if err != nil {
		return nil, err
	}
	var out []string
	for _, v := range raw {
		p, _ := v.(string)
		if p == "" {
			continue
		}
		abs, err := filepath.Abs(resolvePath(workDir, p))
		if err != nil {
			return nil, err
		}
		if abs != absWork && !strings.HasPrefix(abs, absWork+string(filepath.Separator)) {
			return nil, fmt.Errorf("source image %q is outside the working directory", p)
		}
		data, err := os.ReadFile(abs)
		if err != nil {
			return nil, fmt.Errorf("reading source image: %w", err)
		}
		mime := "image/png"
		switch strings.ToLower(filepath.Ext(abs)) {
		case ".jpg", ".jpeg":
			mime = "image/jpeg"
		case ".webp":
			mime = "image/webp"
		case ".gif":
			mime = "image/gif"
		}
		out = append(out, "data:"+mime+";base64,"+base64.StdEncoding.EncodeToString(data))
	}
	return out, nil
}

// saveDataURLImage decodes a data:image/...;base64 URL into
// <workDir>/generated-images/img-<n>.<ext> and returns the path.
func saveDataURLImage(workDir, dataURL string) (string, error) {
	return saveDataURLImageIn(workDir, "generated-images", "img", dataURL)
}

// saveDataURLImageIn decodes a data URL into <workDir>/<sub>/<prefix>-<n>.<ext>.
func saveDataURLImageIn(workDir, sub, prefix, dataURL string) (string, error) {
	rest, ok := strings.CutPrefix(dataURL, "data:")
	if !ok {
		return "", fmt.Errorf("not a data URL")
	}
	meta, b64, ok := strings.Cut(rest, ",")
	if !ok {
		return "", fmt.Errorf("malformed data URL")
	}
	ext := ".png"
	switch {
	case strings.HasPrefix(meta, "image/jpeg"):
		ext = ".jpg"
	case strings.HasPrefix(meta, "image/webp"):
		ext = ".webp"
	}
	raw, err := base64.StdEncoding.DecodeString(b64)
	if err != nil {
		return "", fmt.Errorf("decoding image: %w", err)
	}
	dir := filepath.Join(workDir, sub)
	if err := os.MkdirAll(dir, 0755); err != nil {
		return "", err
	}
	name := fmt.Sprintf("%s-%d%s", prefix, atomic.AddInt64(&genImageSeq, 1), ext)
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, raw, 0644); err != nil {
		return "", err
	}
	return path, nil
}

// annotateAttachments saves a user turn's pasted images into
// <workDir>/attachments and appends their paths to the turn content. Without
// this, pasted images exist only as data URLs in history: file-path tools
// (generate_image/generate_video source_images) can't reach them, and once a
// vision model replaces the attachment with a description the original pixels
// are unreachable. The note keeps the file usable in both cases.
func annotateAttachments(workDir string, turn *ChatTurn) {
	if len(turn.Images) == 0 || workDir == "" {
		return
	}
	var paths []string
	for _, img := range turn.Images {
		p, err := saveDataURLImageIn(workDir, "attachments", "att", img)
		if err != nil {
			continue
		}
		if rel, rerr := filepath.Rel(workDir, p); rerr == nil {
			p = rel
		}
		paths = append(paths, p)
	}
	if len(paths) > 0 {
		turn.Content += "\n\n[The attached image(s) are saved in the working directory at: " +
			strings.Join(paths, ", ") +
			". To transform, redraw, or animate them, pass these paths as source_images to generate_image / generate_video — do not ask the user to save the file.]"
	}
}

// genImageSeq numbers generated-image files uniquely within a run; combined
// with per-start seeding it avoids collisions across restarts.
var genImageSeq = time.Now().Unix()

// askUserTool lets the model put structured questions to the user mid-run. The
// UI renders exactly these questions/options (no prose scraping); the call
// blocks until the user answers or the run is stopped, and the answers are
// returned to the model as the tool result.
func (a *App) askUserTool(session *AgentSession) Tool {
	return Tool{
		Name:        "ask_user",
		Description: "Ask the user up to 4 short questions when you need their input to proceed (a clarification, a decision between approaches, missing details). Add 2-6 short options to a question when the answer is a choice. Blocks until the user answers; their answers are returned as the result. Use this INSTEAD of ending your message with a list of questions.",
		Parameters: map[string]interface{}{
			"type": "object",
			"properties": map[string]interface{}{
				"questions": map[string]interface{}{
					"type":        "array",
					"description": "1-4 questions to put to the user.",
					"items": map[string]interface{}{
						"type": "object",
						"properties": map[string]interface{}{
							"question": map[string]interface{}{"type": "string", "description": "The question text."},
							"options":  map[string]interface{}{"type": "array", "items": map[string]interface{}{"type": "string"}, "description": "Optional short answer choices (2-6)."},
						},
						"required": []string{"question"},
					},
				},
			},
			"required": []string{"questions"},
		},
		Run: func(ctx context.Context, workDir string, args map[string]interface{}) (string, error) {
			raw, err := json.Marshal(args)
			if err != nil {
				return "", err
			}
			var qa askUserArgs
			if err := json.Unmarshal(raw, &qa); err != nil {
				return "", fmt.Errorf("invalid ask_user arguments: %v", err)
			}
			cleaned := make([]askUserQuestion, 0, 4)
			for _, q := range qa.Questions {
				q.Question = strings.TrimSpace(q.Question)
				if q.Question == "" {
					continue
				}
				if len(q.Options) > 6 {
					q.Options = q.Options[:6]
				}
				cleaned = append(cleaned, q)
				if len(cleaned) == 4 {
					break
				}
			}
			if len(cleaned) == 0 {
				return "", fmt.Errorf("ask_user needs at least one non-empty question")
			}
			payload, err := json.Marshal(askUserArgs{Questions: cleaned})
			if err != nil {
				return "", err
			}

			reqID := uuid.NewString()
			ch := make(chan string, 1)
			a.askMu.Lock()
			a.pendingAsks[reqID] = ch
			a.askMu.Unlock()

			a.safeEmit("agent:event", session.TabID, AgentEvent{Type: "ask_user", ReqID: reqID, ToolInput: string(payload)})

			select {
			case ans := <-ch:
				if strings.TrimSpace(ans) == "" {
					return "(the user dismissed the questions without answering — proceed with sensible assumptions and note them)", nil
				}
				return ans, nil
			case <-ctx.Done():
				a.askMu.Lock()
				delete(a.pendingAsks, reqID)
				a.askMu.Unlock()
				return "", ctx.Err()
			}
		},
	}
}

// AgentAskUserReply resolves a pending ask_user call (bound to the frontend).
// answers is the composed answer text, handed to the model verbatim as the tool
// result; empty means the user dismissed the questions.
func (a *App) AgentAskUserReply(reqID string, answers string) {
	a.askMu.Lock()
	ch, ok := a.pendingAsks[reqID]
	if ok {
		delete(a.pendingAsks, reqID)
	}
	a.askMu.Unlock()
	if ok {
		ch <- answers
	}
}

// runSubAgent runs a worker agent to completion on the worker model and returns its
// final text. It uses the base tools (no further delegation) and shares the tab's
// permission gate, so its file/shell mutations still prompt the user.
func (a *App) runSubAgent(ctx context.Context, session *AgentSession, task string) (string, error) {
	model := session.WorkerModel
	if model == "" {
		model = session.Model
	}
	wid := fmt.Sprintf("w-%d", atomic.AddInt64(&workerSeq, 1))
	a.emitActivity(session.TabID, fmt.Sprintf("worker (%s) started: %s", model, clip(strings.ReplaceAll(task, "\n", " "), 120)))
	a.safeEmit("agent:event", session.TabID, AgentEvent{
		Type: "worker_start", WorkerID: wid, Model: model, Text: task,
	})
	sub := &AgentSession{
		TabID:     session.TabID,
		Provider:  session.Provider,
		Model:     model,
		WorkDir:   session.WorkDir,
		worker:    true,
		workerID:  wid,
		statsRoot: session.rootSession(), // worker tokens count toward the tab's run stats
		Mode:      session.Mode,          // mode cascades: plan/brainstorm workers can't edit either
		history: []ChatTurn{
			{Role: "system", Content: subAgentSystemPrompt + "\n\n" + envContext(session.WorkDir)},
			{Role: "user", Content: task},
		},
	}
	subTools := defaultTools()
	if sub.Mode == "plan" || sub.Mode == "brainstorm" {
		subTools = readOnlyTools(subTools)
	}
	if err := a.agentLoop(ctx, sub, session.Provider, model, subTools, false); err != nil {
		a.safeEmit("agent:event", session.TabID, AgentEvent{
			Type: "worker_done", WorkerID: wid, Error: err.Error(),
		})
		return "", err
	}
	// The last assistant turn holds the worker's final answer.
	sub.mu.Lock()
	defer sub.mu.Unlock()
	result := "(worker produced no output)"
	for i := len(sub.history) - 1; i >= 0; i-- {
		if sub.history[i].Role == "assistant" && sub.history[i].Content != "" {
			result = sub.history[i].Content
			break
		}
	}
	a.safeEmit("agent:event", session.TabID, AgentEvent{
		Type: "worker_done", WorkerID: wid, Text: result,
	})
	return result, nil
}

// workerSeq numbers delegate sub-agents across runs for worker_* event IDs.
var workerSeq int64

// checkPermission returns whether a tool call may proceed, blocking for an interactive
// decision when the permission mode requires it.
func (a *App) checkPermission(ctx context.Context, session *AgentSession, tool *Tool, argsJSON string) bool {
	if !tool.Mutating {
		return true
	}
	// update_doc is hard-scoped to the docs/ folder — small enough blast radius
	// to auto-approve, so doc upkeep never spams permission prompts.
	if tool.Name == "update_doc" {
		return true
	}
	switch a.effectivePermissionMode() {
	case "bypassPermissions":
		return true
	case "acceptEdits":
		// Exec tools run arbitrary project-defined code — they must prompt
		// exactly like bash even when edits are auto-approved.
		if tool.Name != "bash" && !tool.Exec {
			return true
		}
	}
	return a.promptPermission(ctx, session, tool.Name, argsJSON)
}

// promptPermission blocks on an interactive user decision for one tool call.
func (a *App) promptPermission(ctx context.Context, session *AgentSession, toolName, argsJSON string) bool {
	reqID := uuid.NewString()
	ch := make(chan bool, 1)
	a.permMu.Lock()
	a.pendingPerms[reqID] = ch
	a.permMu.Unlock()

	a.safeEmit("agent:event", session.TabID, AgentEvent{
		Type: "permission_request", ReqID: reqID, ToolName: toolName, ToolInput: argsJSON,
	})

	select {
	case ok := <-ch:
		return ok
	case <-ctx.Done():
		a.permMu.Lock()
		delete(a.pendingPerms, reqID)
		a.permMu.Unlock()
		return false
	}
}

// promptProjectTrust blocks on a project-tool trust decision. Same pending-
// channel plumbing as promptPermission (resolved by AgentPermissionDecision)
// with a dedicated event type so the UI renders trust copy, not a per-call
// permission card.
func (a *App) promptProjectTrust(ctx context.Context, session *AgentSession, summary string) bool {
	reqID := uuid.NewString()
	ch := make(chan bool, 1)
	a.permMu.Lock()
	a.pendingPerms[reqID] = ch
	a.permMu.Unlock()

	a.safeEmit("agent:event", session.TabID, AgentEvent{
		Type: "project_trust_request", ReqID: reqID, Text: summary,
	})

	select {
	case ok := <-ch:
		return ok
	case <-ctx.Done():
		a.permMu.Lock()
		delete(a.pendingPerms, reqID)
		a.permMu.Unlock()
		return false
	}
}

// emitActivity updates the tab's live activity ticker — the single line that
// shows helper models (workers, summarizer, compactor, image model) at work.
// Empty text clears the line.
func (a *App) emitActivity(tabID, text string) {
	a.safeEmit("agent:event", tabID, AgentEvent{Type: "activity", Text: text})
}

// currentTask returns the most recent real user request (skipping harness-
// injected turns), clipped for use as context in helper-model prompts.
func (s *AgentSession) currentTask() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i := len(s.history) - 1; i >= 0; i-- {
		t := s.history[i]
		if t.Role != "user" {
			continue
		}
		if strings.HasPrefix(t.Content, "[Summary of earlier conversation]") ||
			strings.HasPrefix(t.Content, "You have reached the tool-call limit") {
			continue
		}
		return clip(t.Content, 600)
	}
	return "(unknown)"
}

// AgentPermissionDecision resolves a pending permission request (bound to the frontend).
func (a *App) AgentPermissionDecision(reqID string, approved bool) {
	a.permMu.Lock()
	ch, ok := a.pendingPerms[reqID]
	if ok {
		delete(a.pendingPerms, reqID)
	}
	a.permMu.Unlock()
	if ok {
		ch <- approved
	}
}
