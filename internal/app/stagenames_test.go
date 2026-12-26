//go:build linux

package app

import (
	"context"
	"encoding/json"
	"fmt"
	"os/exec"
	"strings"
	"sync"
	"testing"

	"tiramisu/internal/stage"
)

func TestStageID(t *testing.T) {
	for name, want := range map[string]string{"": "t/p2", " Main ": "t/p2", "Rider": "t/p2#rider", "user 2": "t/p2#user 2"} {
		if id, err := stageID("t/p2", name); err != nil || id != want {
			t.Errorf("%q: %q, %v", name, id, err)
		}
	}
	for _, bad := range []string{"a#b", "a/b", "é", strings.Repeat("x", 25)} {
		if _, err := stageID("t", bad); err == nil {
			t.Errorf("%q was accepted", bad)
		}
	}
	if stagePane("t/p2#rider") != "t/p2" || StageName("t/p2#rider") != "rider" || StageName("t") != "" {
		t.Error("an id isn't taken apart well")
	}
}

func TestSeveralStages(t *testing.T) {
	for _, bin := range []string{"Xvfb", "xmessage"} {
		if _, err := exec.LookPath(bin); err != nil {
			t.Skip(bin + " not installed")
		}
	}
	a := NewApp()
	defer a.closeStages()
	call := func(tool, args string) (string, error) {
		rep, err := a.stageCall(context.Background(), stage.Request{Owner: "t", Tool: tool, Args: json.RawMessage(args)})
		return rep.Text, err
	}
	var opens sync.WaitGroup
	for _, name := range []string{"rider", "driver"} { // at the same time
		opens.Add(1)
		go func() {
			defer opens.Done()
			if _, err := call("stage_open", fmt.Sprintf(`{"stage":%q,"command":"xmessage I am the %s"}`, name, name)); err != nil {
				t.Error(err)
			}
		}()
	}
	opens.Wait()
	rider, driver := a.Stage("t#rider"), a.Stage("t#driver")
	if rider == nil || driver == nil || a.Stage("t") != nil {
		t.Fatal("the stages aren't kept apart")
	}
	if text, err := call("stage_look", `{"stage":"Rider"}`); err != nil || !strings.HasPrefix(text, `Stage "rider" (also open: driver)`) {
		t.Errorf("look: %q, %v", text, err)
	}
	if _, err := call("stage_look", `{}`); err == nil || !strings.Contains(err.Error(), "there is: driver, rider") {
		t.Errorf("look without a name: %v", err)
	}

	// Taking one over leaves the other to Claude, and each has its own replay.
	if err := a.StageTakeOver("t#rider"); err != nil {
		t.Fatal(err)
	}
	if _, err := call("stage_act", `{"stage":"rider","steps":[{"action":"move","x":1,"y":1}]}`); err == nil {
		t.Error("used the stage that the user has")
	}
	if err := a.StageResize("t#driver", 500, 400); err == nil {
		t.Error("the user resized Claude's stage")
	}
	if err := a.StageResize("t#rider", 390, 844); err != nil {
		t.Error(err)
	}
	if _, err := call("stage_act", `{"stage":"driver","steps":[{"action":"resize","width":800,"height":600},{"action":"move","x":1,"y":1}]}`); err != nil {
		t.Error(err)
	}
	if w, h := driver.Size(); w != 800 || h != 600 {
		t.Errorf("driver is %dx%d", w, h)
	}
	a.StageHandBack("t#rider")
	if text, err := call("stage_look", `{"stage":"rider"}`); err != nil || !strings.Contains(text, "it is now 390x844") {
		t.Errorf("after the user resized it: %q, %v", text, err)
	}
	for _, m := range a.StageReplay("t#rider") {
		if strings.Contains(m.What, "Resize") {
			t.Error("the driver's step is in the rider's replay")
		}
	}

	for _, name := range []string{"three", "main"} {
		if _, err := call("stage_open", fmt.Sprintf(`{"stage":%q,"command":"xmessage hi"}`, name)); err != nil {
			t.Error(err)
		}
	}
	if _, err := call("stage_open", `{"stage":"five","command":"xmessage hi"}`); err == nil || !strings.Contains(err.Error(), "4 stages are open") {
		t.Errorf("a fifth: %v", err)
	}
	if _, err := call("stage_close", `{"stage":"driver"}`); err != nil {
		t.Error(err)
	}
	<-driver.Done()
	if rider.Closed() || a.Stage("t") == nil {
		t.Error("closing one closed another")
	}
	_ = a.TerminalStop("t")
	<-rider.Done()
	if len(a.otherStages("t#none")) != 0 {
		t.Error("stages outlived their terminal")
	}
}
