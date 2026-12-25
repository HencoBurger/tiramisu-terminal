package ui

import (
	"context"
	"net"
	"sync"
	"testing"
	"time"

	"tiramisu/internal/app"
)

// TestOllamaChatEndToEnd drives a real native-runtime run against a local
// Ollama and asserts the full pipeline — agent runtime → event bus → parser →
// TabState — produces an assistant reply and a completion. Skipped when Ollama
// is unreachable. This is the parity check the Fyne widgets sit on top of.
func TestOllamaChatEndToEnd(t *testing.T) {
	conn, err := net.DialTimeout("tcp", "localhost:11434", time.Second)
	if err != nil {
		t.Skip("ollama not reachable on :11434")
	}
	conn.Close()

	t.Setenv("HOME", t.TempDir())
	a := app.NewApp()
	a.KeepSecretsInMemory()
	app.Startup(a, context.Background())

	st := &TabState{
		ID: "itest-chat", WorkDir: t.TempDir(),
		Provider: "ollama", Model: "qwen3-vl:2b", Mode: "build", Status: StatusIdle,
	}

	var mu sync.Mutex
	done := make(chan SessionStatus, 1)
	fx := &chanFX{done: done}

	a.Bus.Subscribe("agent:event", func(args []any) {
		if len(args) != 2 {
			return
		}
		if tid, _ := args[0].(string); tid != st.ID {
			return
		}
		ev, ok := args[1].(app.AgentEvent)
		if !ok {
			return
		}
		mu.Lock()
		applyAgentEvent(st, ev, fx)
		mu.Unlock()
	})

	if err := a.AgentStart(st.ID, "ollama", app.AgentModels{Model: "qwen3-vl:2b"}, st.WorkDir,
		"Reply with a short greeting. Do not use any tools.", nil, "build"); err != nil {
		t.Fatalf("AgentStart: %v", err)
	}

	select {
	case status := <-done:
		if status != StatusDone {
			t.Fatalf("run finished with status %q", status)
		}
	case <-time.After(120 * time.Second):
		t.Fatal("timed out waiting for the run to finish")
	}

	mu.Lock()
	defer mu.Unlock()
	var reply *ChatMessage
	for _, m := range st.Messages {
		if m.Role == "assistant" && (m.Content != "" || m.Reasoning != "") {
			reply = m
		}
	}
	if reply == nil {
		t.Fatalf("no assistant reply produced; messages=%d", len(st.Messages))
	}
	t.Logf("assistant reply: %q", firstN(reply.Content, 120))
}

type chanFX struct {
	done chan SessionStatus
}

func (c *chanFX) permission(reqID, tool, input string) {}
func (c *chanFX) trust(reqID, summary string)          {}
func (c *chanFX) ask(reqID, payload string)            {}
func (c *chanFX) clearPrompts()                        {}
func (c *chanFX) finished(s SessionStatus) {
	select {
	case c.done <- s:
	default:
	}
}

func firstN(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n]
}
