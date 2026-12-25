//go:build linux

package app

import (
	"bytes"
	"context"
	"encoding/json"
	"os/exec"
	"strings"
	"testing"
	"time"

	"tiramisu/internal/stage"
)

// mcp runs a session of `tiramisu mcp` against this process and returns the
// replies by request id.
func mcp(t *testing.T, calls ...string) map[int]map[string]any {
	t.Helper()
	var out bytes.Buffer
	if err := stage.ServeMCP(strings.NewReader(strings.Join(calls, "\n")+"\n"), &out); err != nil {
		t.Fatal(err)
	}
	replies := map[int]map[string]any{}
	dec := json.NewDecoder(&out)
	for dec.More() {
		var m struct {
			ID     int            `json:"id"`
			Result map[string]any `json:"result"`
		}
		if err := dec.Decode(&m); err != nil {
			t.Fatal(err)
		}
		replies[m.ID] = m.Result
	}
	return replies
}

func TestStageOverMCP(t *testing.T) {
	for _, bin := range []string{"Xvfb", "xmessage"} {
		if _, err := exec.LookPath(bin); err != nil {
			t.Skip(bin + " not installed")
		}
	}
	a := NewApp()
	a.ctx = context.Background()
	for _, kv := range a.StageEnv("tab-1") {
		k, v, _ := strings.Cut(kv, "=")
		t.Setenv(k, v)
	}
	defer a.closeStages()

	r := mcp(t,
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18"}}`,
		`{"jsonrpc":"2.0","method":"notifications/initialized"}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/list"}`,
		`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"stage_look","arguments":{}}}`)
	if n := len(r[2]["tools"].([]any)); n != 7 {
		t.Fatalf("%d tools", n)
	}
	if r[3]["isError"] != true {
		t.Fatalf("look without a stage: %v", r[3])
	}

	r = mcp(t, `{"id":1,"method":"tools/call","params":{"name":"stage_open","arguments":{"command":"xmessage -center hello"}}}`)
	content := r[1]["content"].([]any)
	if len(content) != 2 || content[1].(map[string]any)["type"] != "image" ||
		!strings.Contains(content[0].(map[string]any)["text"].(string), "xmessage") {
		t.Fatalf("open: %.600v", r[1])
	}
	first := a.Stage("tab-1")
	if first == nil || a.Stage("tab-2") != nil {
		t.Fatal("the stage is not owned by its terminal")
	}

	// Opening again replaces the app; stopping the terminal ends it.
	mcp(t, `{"id":1,"method":"tools/call","params":{"name":"stage_open","arguments":{"command":"xmessage again"}}}`)
	second := a.Stage("tab-1")
	if !first.Closed() || second == nil || second == first {
		t.Fatal("the first stage was not replaced")
	}
	_ = a.TerminalStop("tab-1")
	select {
	case <-second.Done():
	case <-time.After(10 * time.Second):
		t.Fatal("the stage outlived its terminal")
	}
}

func TestQuitWhileStageOpens(t *testing.T) {
	if _, err := exec.LookPath("Xvfb"); err != nil {
		t.Skip("Xvfb not installed")
	}
	a := NewApp()
	got := make(chan error, 1)
	go func() {
		_, err := a.stageCall(context.Background(), stage.Request{Owner: "t", Tool: "stage_open", Args: json.RawMessage(`{"command":"sleep 60"}`)})
		got <- err
	}()
	time.Sleep(500 * time.Millisecond)
	start := time.Now()
	a.closeStages()
	if took := time.Since(start); took > 6*time.Second {
		t.Fatalf("closing took %v", took)
	}
	if err := <-got; err == nil {
		t.Fatal("open succeeded although the app was closing")
	}
}

func TestMCPOutsideTiramisuHasNoTools(t *testing.T) {
	t.Setenv(stage.SockEnv, "")
	r := mcp(t, `{"id":1,"method":"tools/list"}`)
	if n := len(r[1]["tools"].([]any)); n != 0 {
		t.Fatalf("%d tools", n)
	}
}
