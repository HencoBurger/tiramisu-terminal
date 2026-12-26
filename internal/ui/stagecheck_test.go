package ui

import (
	"os/exec"
	"path/filepath"
	"testing"
)

func TestStageCheckItem(t *testing.T) {
	u, _ := newShellForTest(t, "api")
	dir := filepath.Join(t.TempDir(), "shop")
	if out, err := exec.Command("git", "init", "-q", dir).CombinedOutput(); err != nil {
		t.Skipf("git: %s", out)
	}
	tab := &Tab{State: &TabState{ID: "t", Type: "terminal", WorkDir: dir}}

	item := u.stageCheckItem(tab)
	if item.Label != "Remind Claude to Test shop" || item.Checked || item.Disabled {
		t.Fatalf("%+v", item)
	}
	item.Action()
	if n := len(u.win.Canvas().Overlays().List()); n != 1 {
		t.Errorf("%d dialogs; the accounts aren't connected", n)
	}
	item = u.stageCheckItem(tab)
	if !item.Checked {
		t.Fatal("it isn't on")
	}
	item.Action()
	if u.stageCheckItem(tab).Checked {
		t.Fatal("it is still on")
	}

	tab.State.WorkDir = "/"
	if !u.stageCheckItem(tab).Disabled {
		t.Error("everything is no project")
	}
}
