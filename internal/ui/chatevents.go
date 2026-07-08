package ui

import (
	"encoding/json"

	"tiramisu/internal/app"
)

// chatEffects are the side effects a parsed event can trigger beyond mutating
// TabState: interactive prompts and run completion. The panel implements it;
// tests use a recorder.
type chatEffects interface {
	permission(reqID, tool, input string)
	trust(reqID, summary string) // project-tools trust prompt
	ask(reqID, payload string)
	finished(status SessionStatus) // "done" or "error"
	clearPrompts()
}

// applyAgentEvent applies one native-runtime AgentEvent to a tab's state — a
// direct port of frontend/src/utils/agentEventParser.ts. Returns true if the UI
// should refresh (any visible state changed).
func applyAgentEvent(t *TabState, ev app.AgentEvent, fx chatEffects) bool {
	switch ev.Type {
	case "message_start":
		t.addMessage(&ChatMessage{Role: "assistant", IsStreaming: true})
		t.setStatus(StatusThink)
		t.setWorker("")
		fx.clearPrompts()

	case "text_delta":
		if ev.Text != "" {
			t.updateLastAssistant(func(m *ChatMessage) { m.Content += ev.Text })
			t.addRecvChars(len(ev.Text))
		}

	case "reasoning_delta":
		if ev.Text != "" {
			t.updateLastAssistant(func(m *ChatMessage) { m.Reasoning += ev.Text })
			t.addRecvChars(len(ev.Text))
			t.setStatus(StatusThink)
		}

	case "tool_use_start":
		t.setStatus(StatusToolUse)
		t.setWorker(ev.ToolName + "…")
		t.updateLastAssistant(func(m *ChatMessage) {
			m.Tools = append(m.Tools, ToolUse{ID: ev.ToolID, Name: ev.ToolName})
		})

	case "tool_input_delta":
		if ev.ToolInputDelta != "" {
			t.updateLastAssistant(func(m *ChatMessage) {
				for i := range m.Tools {
					if m.Tools[i].ID == ev.ToolID {
						m.Tools[i].Input += ev.ToolInputDelta
						return
					}
				}
			})
			t.addRecvChars(len(ev.ToolInputDelta))
		}

	case "tool_result":
		t.setToolOutput(ev.ToolID, orText(ev.ToolOutput, "(no output)"))
		t.setWorker("")

	case "usage":
		t.mu.Lock()
		t.ContextUsed = ev.UsedTokens
		t.ContextBudget = ev.BudgetTokens
		t.mu.Unlock()

	case "stats":
		t.mu.Lock()
		t.StatsSent = ev.SentTokens
		t.StatsRecv = ev.RecvTokens
		t.StatsRecvChar = 0
		t.StatsEst = ev.Estimated
		t.mu.Unlock()

	case "message_stop":
		t.updateLastAssistant(func(m *ChatMessage) { m.IsStreaming = false })
		t.mu.Lock()
		t.StatsRecvChar = 0
		t.mu.Unlock()

	case "activity":
		if ev.Text != "" {
			t.setStatus(StatusToolUse)
			t.setWorker(ev.Text)
		} else {
			t.setWorker("")
		}

	case "image":
		// A generated image (file path) — attach to the current assistant
		// message so it renders inline.
		if ev.Text != "" {
			t.updateLastAssistant(func(m *ChatMessage) { m.Images = append(m.Images, ev.Text) })
		}

	case "video":
		// A generated video (file path) — rendered as an open-externally row.
		if ev.Text != "" {
			t.updateLastAssistant(func(m *ChatMessage) { m.Videos = append(m.Videos, ev.Text) })
		}

	case "worker_start":
		t.upsertWorker(ev.WorkerID, func(w *WorkerInfo) {
			w.Model = ev.Model
			w.Task = ev.Text
			w.Status = "running"
		})

	case "worker_activity":
		t.upsertWorker(ev.WorkerID, func(w *WorkerInfo) {
			if w.Status == "" {
				w.Status = "running"
			}
			w.Activity = ev.Text
		})

	case "worker_done":
		t.upsertWorker(ev.WorkerID, func(w *WorkerInfo) {
			if ev.Error != "" {
				w.Status = "error"
				w.Result = ev.Error
			} else {
				w.Status = "done"
				w.Result = ev.Text
			}
			w.Activity = ""
		})

	case "plan_progress":
		t.setStatus(StatusToolUse)
		t.setWorker("planning: " + ev.Text)

	case "notice":
		if ev.Text != "" {
			t.addMessage(&ChatMessage{Role: "system", Content: ev.Text})
		}

	case "permission_request":
		fx.permission(ev.ReqID, ev.ToolName, ev.ToolInput)

	case "project_trust_request":
		fx.trust(ev.ReqID, ev.Text)

	case "ask_user":
		// Only surface if it parses to at least one question.
		var payload struct {
			Questions []struct {
				Question string `json:"question"`
			} `json:"questions"`
		}
		if json.Unmarshal([]byte(ev.ToolInput), &payload) == nil && len(payload.Questions) > 0 {
			fx.ask(ev.ReqID, ev.ToolInput)
		}

	case "done":
		t.updateLastAssistant(func(m *ChatMessage) { m.IsStreaming = false })
		t.setWorker("")
		t.markRunElapsed()
		fx.clearPrompts()
		t.setStatus(StatusDone)
		fx.finished(StatusDone)

	case "error":
		t.updateLastAssistant(func(m *ChatMessage) { m.IsStreaming = false })
		t.setWorker("")
		t.markRunElapsed()
		fx.clearPrompts()
		t.addMessage(&ChatMessage{Role: "system", Content: "Error: " + orText(ev.Error, "unknown error")})
		t.setStatus(StatusError)
		fx.finished(StatusError)

	default:
		return false
	}
	return true
}

// --- small TabState helpers used by the parsers ---

func (t *TabState) setStatus(s SessionStatus) {
	t.mu.Lock()
	t.Status = s
	t.mu.Unlock()
}

func (t *TabState) setWorker(s string) {
	t.mu.Lock()
	t.WorkerActive = s
	t.mu.Unlock()
}

func (t *TabState) addRecvChars(n int) {
	t.mu.Lock()
	t.StatsRecvChar += n
	t.mu.Unlock()
}

func (t *TabState) markRunElapsed() {
	t.mu.Lock()
	if t.RunStartedAt != 0 {
		t.RunElapsedMs = nowMs() - t.RunStartedAt
	}
	t.mu.Unlock()
}

// setToolOutput finds a tool by id across all messages (newest first) and sets
// its output — the tool may belong to an earlier assistant message.
func (t *TabState) setToolOutput(id, out string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	for i := len(t.Messages) - 1; i >= 0; i-- {
		for j := range t.Messages[i].Tools {
			if t.Messages[i].Tools[j].ID == id {
				t.Messages[i].Tools[j].Output = out
				t.Messages[i].Tools[j].HasOut = true
				return
			}
		}
	}
}

func orText(s, def string) string {
	if s == "" {
		return def
	}
	return s
}
