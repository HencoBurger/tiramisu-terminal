package ui

import (
	"testing"

	"tiramisu/internal/app"
)

// recordFX records the interactive side effects a parser triggers.
type recordFX struct {
	perms   []string
	asks    []string
	done    []SessionStatus
	cleared int
}

func (r *recordFX) permission(reqID, tool, input string) { r.perms = append(r.perms, tool) }
func (r *recordFX) trust(reqID, summary string)          {}
func (r *recordFX) ask(reqID, payload string)            { r.asks = append(r.asks, payload) }
func (r *recordFX) finished(s SessionStatus)             { r.done = append(r.done, s) }
func (r *recordFX) clearPrompts()                        { r.cleared++ }

// TestAgentStreamSequence replays a realistic native-runtime run: assistant
// text, a tool call with a result, meters, and completion.
func TestAgentStreamSequence(t *testing.T) {
	st := &TabState{Status: StatusIdle, RunStartedAt: nowMs() - 1000}
	fx := &recordFX{}
	ev := func(e app.AgentEvent) { applyAgentEvent(st, e, fx) }

	ev(app.AgentEvent{Type: "message_start"})
	ev(app.AgentEvent{Type: "text_delta", Text: "Let me check "})
	ev(app.AgentEvent{Type: "text_delta", Text: "that file."})
	ev(app.AgentEvent{Type: "tool_use_start", ToolID: "t1", ToolName: "read_file"})
	ev(app.AgentEvent{Type: "tool_input_delta", ToolID: "t1", ToolInputDelta: `{"path":"a.go"}`})
	ev(app.AgentEvent{Type: "tool_result", ToolID: "t1", ToolOutput: "package main"})
	ev(app.AgentEvent{Type: "usage", UsedTokens: 1200, BudgetTokens: 8000})
	ev(app.AgentEvent{Type: "stats", SentTokens: 1500, RecvTokens: 40, Estimated: false})
	ev(app.AgentEvent{Type: "message_stop"})
	ev(app.AgentEvent{Type: "done"})

	if len(st.Messages) != 1 {
		t.Fatalf("want 1 message, got %d", len(st.Messages))
	}
	m := st.Messages[0]
	if m.Role != "assistant" || m.Content != "Let me check that file." {
		t.Fatalf("assistant content wrong: %q", m.Content)
	}
	if m.IsStreaming {
		t.Fatal("message should not be streaming after done")
	}
	if len(m.Tools) != 1 || m.Tools[0].Name != "read_file" || m.Tools[0].Input != `{"path":"a.go"}` {
		t.Fatalf("tool wrong: %+v", m.Tools)
	}
	if m.Tools[0].Output != "package main" || !m.Tools[0].HasOut {
		t.Fatalf("tool output wrong: %+v", m.Tools[0])
	}
	if st.ContextUsed != 1200 || st.ContextBudget != 8000 {
		t.Fatalf("context meter wrong: %d/%d", st.ContextUsed, st.ContextBudget)
	}
	if st.StatsSent != 1500 || st.StatsRecv != 40 {
		t.Fatalf("stats wrong: %d/%d", st.StatsSent, st.StatsRecv)
	}
	if st.Status != StatusDone {
		t.Fatalf("status = %q, want done", st.Status)
	}
	if len(fx.done) != 1 || fx.done[0] != StatusDone {
		t.Fatalf("finished effects = %v", fx.done)
	}
	if st.RunElapsedMs <= 0 {
		t.Fatal("run elapsed not recorded")
	}
}

func TestAgentPermissionAndAsk(t *testing.T) {
	st := &TabState{Status: StatusIdle}
	fx := &recordFX{}
	applyAgentEvent(st, app.AgentEvent{Type: "permission_request", ReqID: "r1", ToolName: "bash", ToolInput: `{"command":"ls"}`}, fx)
	applyAgentEvent(st, app.AgentEvent{Type: "ask_user", ReqID: "r2", ToolInput: `{"questions":[{"question":"Which?"}]}`}, fx)
	// Malformed ask must be ignored.
	applyAgentEvent(st, app.AgentEvent{Type: "ask_user", ReqID: "r3", ToolInput: `{"questions":[]}`}, fx)

	if len(fx.perms) != 1 || fx.perms[0] != "bash" {
		t.Fatalf("permission effect = %v", fx.perms)
	}
	if len(fx.asks) != 1 {
		t.Fatalf("ask effect count = %d, want 1", len(fx.asks))
	}
}

func TestAgentError(t *testing.T) {
	st := &TabState{Status: StatusThink, RunStartedAt: nowMs() - 500}
	st.addMessage(&ChatMessage{Role: "assistant", IsStreaming: true})
	fx := &recordFX{}
	applyAgentEvent(st, app.AgentEvent{Type: "error", Error: "boom"}, fx)

	if st.Status != StatusError {
		t.Fatalf("status = %q, want error", st.Status)
	}
	last := st.Messages[len(st.Messages)-1]
	if last.Role != "system" || last.Content != "Error: boom" {
		t.Fatalf("error system message wrong: %+v", last)
	}
	if fx.done[0] != StatusError {
		t.Fatalf("finished = %v", fx.done)
	}
}

// TestClaudeStreamSequence replays the Claude CLI NDJSON path.
func TestClaudeStreamSequence(t *testing.T) {
	st := &TabState{Status: StatusIdle, RunStartedAt: nowMs() - 1000}
	fx := &recordFX{}
	line := func(s string) { applyClaudeEvent(st, s, fx) }

	line(`{"type":"system","session_id":"sess-1"}`)
	line(`{"type":"stream_event","event":{"type":"message_start","message":{"role":"assistant"}}}`)
	line(`{"type":"stream_event","event":{"type":"content_block_delta","delta":{"type":"text_delta","text":"Hello"}}}`)
	line(`{"type":"stream_event","event":{"type":"content_block_start","content_block":{"type":"tool_use","id":"tu1","name":"Read"}}}`)
	line(`{"type":"stream_event","event":{"type":"content_block_delta","delta":{"type":"input_json_delta","partial_json":"{\"file\":1}"}}}`)
	line(`{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"tu1","content":"file body"}]}}`)
	line(`{"type":"result","session_id":"sess-1","total_cost_usd":0.0123}`)

	if st.SessionID != "sess-1" {
		t.Fatalf("session id = %q", st.SessionID)
	}
	if len(st.Messages) != 1 {
		t.Fatalf("want 1 message, got %d", len(st.Messages))
	}
	m := st.Messages[0]
	if m.Content != "Hello" {
		t.Fatalf("content = %q", m.Content)
	}
	if len(m.Tools) != 1 || m.Tools[0].Name != "Read" || m.Tools[0].Input != `{"file":1}` {
		t.Fatalf("tool wrong: %+v", m.Tools)
	}
	if m.Tools[0].Output != "file body" {
		t.Fatalf("tool output = %q", m.Tools[0].Output)
	}
	if st.TotalCost != 0.0123 {
		t.Fatalf("cost = %v", st.TotalCost)
	}
	if st.Status != StatusDone || len(fx.done) != 1 {
		t.Fatalf("not finished: status=%q finished=%v", st.Status, fx.done)
	}
}

// TestClaudeAssistantUsage checks cache-token accounting on the complete-message path.
func TestClaudeAssistantUsage(t *testing.T) {
	st := &TabState{}
	fx := &recordFX{}
	applyClaudeEvent(st, `{"type":"assistant","message":{"role":"assistant","content":[{"type":"text","text":"hi"}],"usage":{"input_tokens":10,"output_tokens":5,"cache_read_input_tokens":100}}}`, fx)
	if st.StatsSent != 110 || st.StatsRecv != 5 {
		t.Fatalf("usage accounting wrong: sent=%d recv=%d", st.StatsSent, st.StatsRecv)
	}
}
