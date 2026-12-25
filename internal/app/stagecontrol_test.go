//go:build linux

package app

import (
	"context"
	"encoding/json"
	"os/exec"
	"strings"
	"testing"
	"time"

	"tiramisu/internal/stage"
)

func TestTakeOver(t *testing.T) {
	for _, bin := range []string{"Xvfb", "xmessage"} {
		if _, err := exec.LookPath(bin); err != nil {
			t.Skip(bin + " not installed")
		}
	}
	a := NewApp()
	defer a.closeStages()
	asked := make(chan string, 9)
	defer a.Bus.Subscribe("stage:asks", func(args []any) { asked <- args[1].(string) })()
	type answer struct {
		rep stage.Reply
		err error
	}
	start := func(ctx context.Context, tool, args string) chan answer {
		got := make(chan answer, 1)
		go func() {
			rep, err := a.stageCall(ctx, stage.Request{Owner: "t", Tool: tool, Args: json.RawMessage(args)})
			got <- answer{rep, err}
		}()
		return got
	}
	end := func(got chan answer) answer {
		t.Helper()
		select {
		case r := <-got:
			return r
		case <-time.After(20 * time.Second):
			t.Fatal("no answer")
			return answer{}
		}
	}
	bg := context.Background()
	call := func(tool, args string) answer { t.Helper(); return end(start(bg, tool, args)) }
	refused := func(r answer, why string) {
		t.Helper()
		if r.err == nil || !strings.Contains(r.err.Error(), why) || len(r.rep.PNG) > 0 {
			t.Errorf("got %q, %v; want an error with %q", r.rep.Text, r.err, why)
		}
	}
	key := stage.Input{Kind: stage.InputKey, Keys: "tab"}

	if a.StageTakeOver("t") == nil {
		t.Error("took over nothing")
	}
	refused(call("stage_ask_user", `{"message":"hi"}`), "no stage is open")
	if r := call("stage_open", `{"command":"xmessage -center hello"}`); r.err != nil {
		t.Fatal(r.err)
	}
	if a.StageInput("t", key) == nil {
		t.Error("input while it was Claude's turn")
	}

	// Taking over cuts short what Claude does, and hides the stage from it.
	act := start(bg, "stage_act", `{"steps":[{"action":"wait","ms":20000}]}`)
	time.Sleep(200 * time.Millisecond)
	if err := a.StageTakeOver("t"); err != nil {
		t.Fatal(err)
	}
	refused(end(act), "taken over")
	for _, tool := range []string{"stage_look", "stage_logs", "stage_open", "stage_close"} {
		refused(call(tool, `{"command":"true"}`), "taken over")
	}
	if err := a.StageInput("t", key); err != nil {
		t.Error(err)
	}
	wait := start(bg, "stage_ask_user", `{}`)
	select {
	case r := <-wait:
		t.Fatalf("didn't wait: %v", r)
	case <-time.After(200 * time.Millisecond):
	}
	a.StageHandBack("t")
	if r := end(wait); r.err != nil || !strings.Contains(r.rep.Text, "handed it back") || len(r.rep.PNG) == 0 {
		t.Errorf("after handing back: %q %v", r.rep.Text, r.err)
	}
	if r := call("stage_look", ""); r.err != nil || strings.Contains(r.rep.Text, "handed it back") {
		t.Errorf("told twice: %q %v", r.rep.Text, r.err)
	}
	if a.StageInput("t", key) == nil {
		t.Error("input after handing back")
	}

	// Claude asks; the user declines, then accepts.
	refused(call("stage_ask_user", `{}`), "hasn't taken over")
	ask := start(bg, "stage_ask_user", `{"message":"Sign in"}`)
	if m := <-asked; m != "Sign in" || a.StageControl("t") != (StageControl{false, "Sign in"}) {
		t.Errorf("asked %q, control %+v", m, a.StageControl("t"))
	}
	a.StageHandBack("t")
	refused(end(ask), "chose not to")
	ask = start(bg, "stage_ask_user", `{"message":"Sign in"}`)
	<-asked
	_ = a.StageTakeOver("t")
	a.StageHandBack("t")
	if r := end(ask); r.err != nil || !strings.Contains(r.rep.Text, "handed it back") {
		t.Errorf("after signing in: %q %v", r.rep.Text, r.err)
	}

	// Handing back before Claude gets to wait is not lost.
	_ = a.StageTakeOver("t")
	a.StageHandBack("t")
	if r := call("stage_ask_user", `{}`); r.err != nil || !strings.Contains(r.rep.Text, "handed it back") {
		t.Errorf("waiting too late: %q %v", r.rep.Text, r.err)
	}

	// An interrupted Claude no longer asks, and a late user is no error for good.
	ctx, cancel := context.WithCancel(bg)
	ask = start(ctx, "stage_ask_user", `{"message":"Sign in"}`)
	<-asked
	cancel()
	refused(end(ask), "canceled")
	if c := a.StageControl("t"); c != (StageControl{}) {
		t.Errorf("still asking: %+v", c)
	}
	defer func(d time.Duration) { stageAskWait = d }(stageAskWait)
	stageAskWait = 50 * time.Millisecond
	refused(call("stage_ask_user", `{"message":"Sign in"}`), "hasn't finished")
	if a.StageControl("t").Ask == "" {
		t.Error("the ask went away while the user may be reading it")
	}
	stageAskWait = time.Minute
	wait = start(bg, "stage_ask_user", `{}`)
	time.Sleep(100 * time.Millisecond)
	a.StageClose("t")
	refused(end(wait), "closed")
}
