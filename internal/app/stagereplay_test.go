//go:build linux

package app

import (
	"context"
	"encoding/json"
	"image"
	"os/exec"
	"strings"
	"testing"
	"time"

	"tiramisu/internal/stage"
)

func TestReplay(t *testing.T) {
	for _, bin := range []string{"Xvfb", "xmessage"} {
		if _, err := exec.LookPath(bin); err != nil {
			t.Skip(bin + " not installed")
		}
	}
	a := NewApp()
	a.KeepSecretsInMemory()
	a.SessionOf = func(string) string { return "s" }
	if err := a.SetSessionSecrets("s", []SessionSecret{{Name: "pin", Value: "hunter2222"}}); err != nil {
		t.Fatal(err)
	}
	defer a.closeStages()
	call := func(tool, args string) error {
		_, err := a.stageCall(context.Background(), stage.Request{Owner: "t", Tool: tool, Args: json.RawMessage(args)})
		return err
	}
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	_ = call("stage_look", `{}`)
	if a.StageReplayVersion("t") != 0 {
		t.Error("something was recorded without a stage")
	}
	must(call("stage_open", `{"command":"xmessage -center hello"}`))
	must(call("stage_act", `{"steps":[{"action":"move","x":30,"y":40},{"action":"type","secret":"pin"}]}`))
	must(call("stage_look", `{"region":[10,20,100,50]}`))
	if call("stage_act", `{"steps":[{"action":"click","x":9999,"y":1}]}`) == nil {
		t.Error("clicked outside the screen")
	}
	must(a.StageTakeOver("t"))
	must(a.StageInput("t", stage.Input{Kind: stage.InputText, Text: "mine"}))
	if call("stage_look", `{}`) == nil {
		t.Error("looked during the user's turn")
	}
	a.StageHandBack("t")
	must(call("stage_close", `{}`))

	want := []struct {
		what string
		shot bool
	}{
		{"Opened ", true}, {"Move the mouse to 30, 40", true}, {"Type the secret “pin”", true},
		{"What Claude saw", true}, {"Claude looked closely", true}, {"That failed: step 1", false},
		{"You took over", false}, {"You handed", false}, {"The app was closed", false},
	}
	got := a.StageReplay("t")
	for i, m := range got {
		if strings.Contains(m.What, "hunter") || strings.Contains(m.What, "mine") {
			t.Errorf("leaked: %q", m.What)
		}
		if i >= len(want) || !strings.HasPrefix(m.What, want[i].what) || (m.Shot != nil) != want[i].shot {
			t.Errorf("moment %d: %q, picture %v", i, m.What, m.Shot != nil)
		}
	}
	if len(got) != len(want) {
		t.Fatalf("%d moments, want %d", len(got), len(want))
	}
	if !got[0].Start || !got[5].Failed || *got[1].Mark != image.Pt(30, 40) || got[4].Area != image.Rect(10, 20, 110, 70) {
		t.Error("the marks are wrong")
	}
	if img, err := got[0].Shot.Image(); err != nil || img.Bounds().Dx() != 1280 {
		t.Errorf("picture: %v", err)
	}
	if got[0].Shot != got[1].Shot {
		t.Error("the same picture was kept twice")
	}

	a.StageForget("t")
	a.recordNote("t", "late", false)
	if a.StageReplayVersion("t") != 0 || a.StageReplay("t") != nil {
		t.Error("it wasn't forgotten")
	}
}

// Opening another app doesn't leave the end of the first out of order.
func TestReplayReopen(t *testing.T) {
	for _, bin := range []string{"Xvfb", "xmessage"} {
		if _, err := exec.LookPath(bin); err != nil {
			t.Skip(bin + " not installed")
		}
	}
	a := NewApp()
	defer a.closeStages()
	for _, text := range []string{"one", "two"} {
		if _, err := a.stageCall(context.Background(), stage.Request{Owner: "t", Tool: "stage_open",
			Args: json.RawMessage(`{"command":"xmessage ` + text + `"}`)}); err != nil {
			t.Fatal(err)
		}
	}
	time.Sleep(100 * time.Millisecond)
	got := a.StageReplay("t")
	if len(got) != 2 || !got[0].Start || !got[1].Start {
		t.Fatalf("%d moments", len(got))
	}
}

func TestReplayForgetsOldest(t *testing.T) {
	r := &recording{}
	shared := &StageShot{size: replayBytes / 2}
	r.size = shared.size
	r.add(&StageMoment{Shot: shared})
	r.add(&StageMoment{Shot: shared})
	big := &StageShot{size: replayBytes/2 + 1}
	r.size += big.size
	r.add(&StageMoment{Shot: big})
	if len(r.moments) != 1 || r.size != big.size || shared.uses != 0 {
		t.Errorf("%d moments, %d bytes, %d uses", len(r.moments), r.size, shared.uses)
	}
	for range replayMoments + 5 {
		r.add(&StageMoment{})
	}
	if len(r.moments) != replayMoments || r.size != 0 {
		t.Errorf("%d moments, %d bytes", len(r.moments), r.size)
	}
}

func TestDescribeStep(t *testing.T) {
	for want, st := range map[string]stage.Step{
		"Click at 1, 2":                  {Action: "click", X: 1, Y: 2},
		"Double-click at 1, 2":           {Action: "click", X: 1, Y: 2, Count: 2},
		"Right-click at 1, 2":            {Action: "click", X: 1, Y: 2, Button: "right"},
		"Long press at 1, 2":             {Action: "click", X: 1, Y: 2, MS: 800},
		"Scroll up 3":                    {Action: "scroll", DY: -3},
		"Press ctrl+z, 3 times":          {Action: "key", Keys: "ctrl+z", Count: 3},
		"Type “a b”":                     {Action: "type", Text: "a\nb"},
		"Type the secret “pin”":          {Action: "type", Text: "value", Secret: "pin"},
		"Resize the screen to 390 × 844": {Action: "resize", Width: 390, Height: 844},
		"Wait 1.5s":                      {Action: "wait", MS: 1500},
		"Go to http://localhost:3000/ok": {Action: "goto", URL: "http://localhost:3000/ok"},
	} {
		if got := describeStep(st); got != want {
			t.Errorf("got %q, want %q", got, want)
		}
	}
}
