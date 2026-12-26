//go:build linux

package app

import (
	"bytes"
	"context"
	"encoding/json"
	"image/png"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"tiramisu/internal/stage"
)

func TestStageScreenshot(t *testing.T) {
	for _, bin := range []string{"Xvfb", "xmessage"} {
		if _, err := exec.LookPath(bin); err != nil {
			t.Skip(bin + " not installed")
		}
	}
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", "")
	var copied []byte
	old := copyPNG
	copyPNG = func(b []byte) bool { copied = b; return true }
	defer func() { copyPNG = old }()

	a := NewApp()
	defer a.closeStages()
	if _, _, err := a.StageScreenshot("tab-1"); err == nil {
		t.Error("a screenshot of nothing")
	}
	if _, err := a.stageCall(context.Background(), stage.Request{Owner: "tab-1", Tool: "stage_open", Env: os.Environ(),
		Args: json.RawMessage(`{"command":"xmessage hello","width":640,"height":480}`)}); err != nil {
		t.Fatal(err)
	}
	if err := a.StageTakeOver("tab-1"); err != nil { // the user can take one on their turn too
		t.Fatal(err)
	}
	path, ok, err := a.StageScreenshot("tab-1")
	if err != nil || !ok || !strings.HasPrefix(path, filepath.Join(home, "Pictures", "Tiramisu")+"/") {
		t.Fatalf("%q %v %v", path, ok, err)
	}
	data, _ := os.ReadFile(path)
	img, err := png.Decode(bytes.NewReader(data))
	if err != nil || img.Bounds().Dx() != 640 || !bytes.Equal(data, copied) {
		t.Errorf("saved %v, %v", img, err)
	}
}
