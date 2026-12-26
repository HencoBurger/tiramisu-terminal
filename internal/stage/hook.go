package stage

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"time"
)

// HookTool is the Tool of a Request that carries a HookEvent.
const HookTool = "hook"

// hookWait bounds a hook: Claude waits for it after every edit and command.
const hookWait = 8 * time.Second

// HookEvent is what Tiramisu needs to know of an event of the Claude CLI, out
// of the JSON its hooks get.
type HookEvent struct {
	Event    string `json:"hook_event_name"`
	Cwd      string `json:"cwd"`
	Duration int64  `json:"duration_ms"`
	Input    struct {
		File     string `json:"file_path"`
		Notebook string `json:"notebook_path"`
		Command  string `json:"command"`
	} `json:"tool_input"`
	// Again: Claude is already going on because of a Stop hook.
	Again bool `json:"stop_hook_active"`
	Tasks []struct {
		Type   string `json:"type"`
		Status string `json:"status"`
	} `json:"background_tasks"`
}

// ServeHook is a hook of the Claude CLI: it reports the event on stdin to the
// Tiramisu terminal it runs in, and writes the answer, if there is one, which
// keeps Claude from stopping. An error never does: it is only for a log.
// Outside Tiramisu it does nothing.
func ServeHook(in io.Reader, out io.Writer) error {
	sock, owner := os.Getenv(SockEnv), os.Getenv(OwnerEnv)
	if sock == "" || owner == "" {
		return nil
	}
	var ev HookEvent
	if err := json.NewDecoder(in).Decode(&ev); err != nil {
		return err
	}
	args, err := json.Marshal(ev)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), hookWait)
	defer cancel()
	rep, err := call(ctx, sock, Request{Owner: owner, Tool: HookTool, Args: args})
	if err != nil {
		return err
	}
	if rep.Error != "" {
		return errors.New(rep.Error)
	}
	if rep.Text == "" || ev.Event != "Stop" {
		return nil
	}
	return json.NewEncoder(out).Encode(object{"decision": "block", "reason": rep.Text})
}
