package ui

import (
	"encoding/json"
)

// claudeEvent is the subset of the Claude CLI NDJSON schema we consume — a port
// of the shapes handled in frontend/src/utils/eventParser.ts.
type claudeEvent struct {
	Type      string          `json:"type"`
	SessionID string          `json:"session_id"`
	Event     *claudeInner    `json:"event"`   // stream_event wrapper
	Message   *claudeMessage  `json:"message"` // assistant / user complete message
	Result    json.RawMessage `json:"result"`
	// result event top-level fields
	TotalCostUSD *float64 `json:"total_cost_usd"`
}

type claudeInner struct {
	Type         string        `json:"type"`
	Message      *claudeMsgRef `json:"message"`
	ContentBlock *claudeBlock  `json:"content_block"`
	Delta        *claudeDelta  `json:"delta"`
}

type claudeMsgRef struct {
	Role string `json:"role"`
}

type claudeBlock struct {
	Type string `json:"type"`
	ID   string `json:"id"`
	Name string `json:"name"`
}

type claudeDelta struct {
	Type        string `json:"type"`
	Text        string `json:"text"`
	PartialJSON string `json:"partial_json"`
}

type claudeMessage struct {
	Role    string          `json:"role"`
	Content []claudeContent `json:"content"`
	Usage   *claudeUsage    `json:"usage"`
}

type claudeContent struct {
	Type      string          `json:"type"`
	Text      string          `json:"text"`
	ID        string          `json:"id"`
	Name      string          `json:"name"`
	Input     json.RawMessage `json:"input"`
	ToolUseID string          `json:"tool_use_id"`
	Content   json.RawMessage `json:"content"`
	IsError   bool            `json:"is_error"`
}

type claudeUsage struct {
	InputTokens              int `json:"input_tokens"`
	OutputTokens             int `json:"output_tokens"`
	CacheCreationInputTokens int `json:"cache_creation_input_tokens"`
	CacheReadInputTokens     int `json:"cache_read_input_tokens"`
}

// applyClaudeEvent applies one Claude CLI NDJSON line to a tab's state — a port
// of frontend/src/utils/eventParser.ts. Returns true if the UI should refresh.
func applyClaudeEvent(t *TabState, line string, fx chatEffects) bool {
	var e claudeEvent
	if json.Unmarshal([]byte(line), &e) != nil {
		return false
	}

	switch e.Type {
	case "system":
		if e.SessionID != "" {
			t.mu.Lock()
			t.SessionID = e.SessionID
			t.mu.Unlock()
			t.setStatus(StatusThink)
			return true
		}

	case "stream_event":
		if e.Event == nil {
			return false
		}
		return applyClaudeStream(t, e.Event)

	case "assistant":
		if e.Message != nil {
			applyClaudeAssistant(t, e.Message)
			return true
		}

	case "user":
		if e.Message != nil {
			applyClaudeToolResults(t, e.Message)
			return true
		}

	case "result":
		if e.SessionID != "" {
			t.mu.Lock()
			t.SessionID = e.SessionID
			t.mu.Unlock()
		}
		if e.TotalCostUSD != nil {
			t.mu.Lock()
			t.TotalCost = *e.TotalCostUSD
			t.mu.Unlock()
		}
		t.finalizeToolOutputs()
		t.markRunElapsed()
		t.setWorker("")
		t.setStatus(StatusDone)
		fx.finished(StatusDone)
		return true
	}
	return false
}

func applyClaudeStream(t *TabState, ev *claudeInner) bool {
	switch ev.Type {
	case "message_start":
		if ev.Message != nil && ev.Message.Role == "assistant" {
			t.addMessage(&ChatMessage{Role: "assistant", IsStreaming: true})
			t.setStatus(StatusThink)
			return true
		}

	case "content_block_start":
		if ev.ContentBlock != nil && ev.ContentBlock.Type == "tool_use" {
			t.setStatus(StatusToolUse)
			t.setWorker(ev.ContentBlock.Name + "…")
			t.updateLastAssistant(func(m *ChatMessage) {
				m.Tools = append(m.Tools, ToolUse{ID: ev.ContentBlock.ID, Name: ev.ContentBlock.Name})
			})
			return true
		}

	case "content_block_delta":
		if ev.Delta == nil {
			return false
		}
		if ev.Delta.Type == "text_delta" && ev.Delta.Text != "" {
			t.updateLastAssistant(func(m *ChatMessage) { m.Content += ev.Delta.Text })
			t.addRecvChars(len(ev.Delta.Text))
			return true
		}
		if ev.Delta.Type == "input_json_delta" && ev.Delta.PartialJSON != "" {
			t.updateLastAssistant(func(m *ChatMessage) {
				if n := len(m.Tools); n > 0 {
					m.Tools[n-1].Input += ev.Delta.PartialJSON
				}
			})
			return true
		}

	case "message_stop":
		t.updateLastAssistant(func(m *ChatMessage) { m.IsStreaming = false })
		return true
	}
	return false
}

// applyClaudeAssistant finalizes a streaming assistant message (or adds a
// complete one) and folds in the turn's token usage.
func applyClaudeAssistant(t *TabState, msg *claudeMessage) {
	if msg.Usage != nil {
		t.mu.Lock()
		t.StatsSent += msg.Usage.InputTokens + msg.Usage.CacheCreationInputTokens + msg.Usage.CacheReadInputTokens
		t.StatsRecv += msg.Usage.OutputTokens
		t.mu.Unlock()
	}

	text := ""
	var tools []ToolUse
	for _, b := range msg.Content {
		switch b.Type {
		case "text":
			text += b.Text
		case "tool_use":
			tools = append(tools, ToolUse{ID: b.ID, Name: b.Name, Input: string(b.Input)})
		}
	}

	t.mu.Lock()
	defer t.mu.Unlock()
	var last *ChatMessage
	if n := len(t.Messages); n > 0 {
		last = t.Messages[n-1]
	}
	if last != nil && last.Role == "assistant" && last.IsStreaming {
		last.Content = text
		last.IsStreaming = false
		for _, tu := range tools {
			if !hasTool(last.Tools, tu.ID) {
				last.Tools = append(last.Tools, tu)
			}
		}
		return
	}
	if text != "" || len(tools) > 0 {
		t.Messages = append(t.Messages, &ChatMessage{
			ID: newMessageID(), Role: "assistant", Content: text, Tools: tools, Timestamp: nowMs(),
		})
	}
}

// applyClaudeToolResults matches tool_result blocks back to their tool_use.
// Once results land the model is composing again, so the status line drops
// the tool name and returns to thinking.
func applyClaudeToolResults(t *TabState, msg *claudeMessage) {
	applied := false
	for _, b := range msg.Content {
		if b.Type != "tool_result" || b.ToolUseID == "" {
			continue
		}
		t.setToolOutput(b.ToolUseID, orText(decodeClaudeContent(b.Content), "(no output)"))
		applied = true
	}
	if applied {
		t.setWorker("")
		t.setStatus(StatusThink)
	}
}

func (t *TabState) finalizeToolOutputs() {
	t.mu.Lock()
	defer t.mu.Unlock()
	for _, m := range t.Messages {
		for j := range m.Tools {
			if !m.Tools[j].HasOut {
				m.Tools[j].Output = "(no output)"
				m.Tools[j].HasOut = true
			}
		}
	}
}

func hasTool(tools []ToolUse, id string) bool {
	for _, tu := range tools {
		if tu.ID == id {
			return true
		}
	}
	return false
}

// decodeClaudeContent flattens a tool_result content field (string, or array of
// {text} blocks) to plain text.
func decodeClaudeContent(raw json.RawMessage) string {
	if len(raw) == 0 {
		return ""
	}
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return s
	}
	var blocks []struct {
		Text string `json:"text"`
	}
	if json.Unmarshal(raw, &blocks) == nil {
		out := ""
		for _, b := range blocks {
			out += b.Text
		}
		return out
	}
	return string(raw)
}
