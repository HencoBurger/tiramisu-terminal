package stage

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"time"
)

// Environment variables that tie `tiramisu mcp` to the terminal it runs in.
const (
	SockEnv  = "TIRAMISU_STAGE_SOCK"
	OwnerEnv = "TIRAMISU_STAGE_OWNER"
)

// Request is one tool call, sent by `tiramisu mcp` to the Tiramisu window over
// its unix socket: one JSON request and one JSON reply per connection.
type Request struct {
	Owner string          `json:"owner"` // the terminal the call comes from
	Tool  string          `json:"tool"`
	Args  json.RawMessage `json:"args,omitempty"`
	Dir   string          `json:"dir,omitempty"` // the caller's directory and environment,
	Env   []string        `json:"env,omitempty"` // which the app on the stage inherits
}

// Reply is a tool call's result.
type Reply struct {
	Text  string `json:"text,omitempty"`
	PNG   []byte `json:"png,omitempty"`
	Error string `json:"error,omitempty"`
}

// call gives up when ctx ends, which tells the other side too.
func call(ctx context.Context, sock string, req Request) (Reply, error) {
	conn, err := net.DialTimeout("unix", sock, 5*time.Second)
	if err != nil {
		return Reply{}, fmt.Errorf("Tiramisu is not reachable (was it restarted? open a new terminal tab): %w", err)
	}
	defer conn.Close()
	defer context.AfterFunc(ctx, func() { conn.Close() })()
	if err := json.NewEncoder(conn).Encode(req); err != nil {
		return Reply{}, err
	}
	var rep Reply
	err = json.NewDecoder(conn).Decode(&rep)
	return rep, err
}
