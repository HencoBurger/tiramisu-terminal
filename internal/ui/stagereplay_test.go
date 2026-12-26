//go:build linux

package ui

import (
	"image"
	"image/png"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/test"

	"tiramisu/internal/app"
	"tiramisu/internal/stage"
)

// The replay of a real stage: Claude's side goes over the socket.
func TestStageReplay(t *testing.T) {
	for _, bin := range []string{"Xvfb", "xmessage"} {
		if _, err := exec.LookPath(bin); err != nil {
			t.Skip(bin + " not installed")
		}
	}
	u, _ := newShellForTest(t, "api")
	for _, kv := range u.app.StageEnv("term") {
		k, v, _ := strings.Cut(kv, "=")
		t.Setenv(k, v)
	}
	claude := func(tool, args string) {
		t.Helper()
		in := strings.NewReader(`{"id":1,"method":"tools/call","params":{"name":"` + tool + `","arguments":` + args + "}}\n")
		if err := stage.ServeMCP(in, io.Discard); err != nil {
			t.Fatal(err)
		}
	}
	p := newStagePanel(u, &TabState{StageOwner: "term"})
	win := fyne.CurrentApp().NewWindow("")
	defer win.Close()
	win.SetContent(p.root)
	win.Resize(fyne.NewSize(1000, 700))
	if !p.again.Disabled() {
		t.Error("nothing has been recorded yet")
	}

	claude("stage_open", `{"command":"xmessage -center -buttons one,two 'Hello from the stage'","width":800,"height":500}`)
	defer p.onClose()
	claude("stage_act", `{"steps":[{"action":"move","x":400,"y":250},{"action":"drag","x":100,"y":100,"to_x":300,"to_y":200}]}`)
	p.showStage(u.app.Stage("term"))
	if p.again.Disabled() {
		t.Fatal("there is something to replay")
	}
	test.Tap(p.again)
	r := p.replay
	if !r.open() || p.screen.Visible() || p.side.Visible() || p.again.Text != "Back to live" || !strings.HasPrefix(p.status.Text, "Replay") {
		t.Fatal("the replay didn't take the place of the live picture")
	}
	if len(r.moments) != 4 || r.at != 0 || !r.prev.Disabled() || r.next.Disabled() || r.count.Text != "1 / 4" {
		t.Fatalf("at %d of %d, %q", r.at, len(r.moments), r.count.Text)
	}
	test.Tap(r.next)
	test.Tap(r.next)
	time.Sleep(300 * time.Millisecond) // the picture is decoded on the side
	if r.at != 2 || !strings.Contains(r.what.Text, "Drag from 100, 100") || r.img.Image == nil {
		t.Fatalf("at %d: %q", r.at, r.what.Text)
	}
	if c := r.img.Image.(*image.RGBA).RGBAAt(200, 150); c != markColor {
		t.Errorf("no mark halfway the drag: %v", c)
	}
	if out := os.Getenv("TIRAMISU_TEST_OUT"); out != "" {
		f, _ := os.Create(filepath.Join(out, "replay.png"))
		_ = png.Encode(f, win.Canvas().Capture())
		f.Close()
	}

	// What comes in meanwhile doesn't move it, not even the app's end.
	claude("stage_look", `{}`)
	claude("stage_close", `{}`)
	r.refresh()
	if r.at != 2 || r.count.Text != "3 / 6" {
		t.Errorf("moved to %q", r.count.Text)
	}
	r.slider.SetValue(4)
	if r.at != 4 {
		t.Errorf("the slider leads to %d", r.at)
	}
	test.Tap(r.play)
	if r.playing == nil {
		t.Fatal("not playing")
	}
	deadline := time.Now().Add(5 * time.Second)
	for r.playing != nil && time.Now().Before(deadline) {
		settle()
	}
	if r.at != 5 || r.playing != nil || !strings.Contains(r.what.Text, "The app was closed") || r.img.Image == nil {
		t.Errorf("played to %d: %q", r.at, r.what.Text)
	}
	test.Tap(r.play) // again from the start
	if r.at != 0 || r.playing == nil {
		t.Errorf("at %d", r.at)
	}
	p.showStage(nil)
	test.Tap(p.again)
	if r.open() || r.playing != nil || !p.screen.Visible() || p.again.Disabled() {
		t.Error("not back to live, or the replay is gone with the app")
	}
	p.onClose()
	if u.app.StageReplay("term") != nil {
		t.Error("closing the tab should drop the replay")
	}
}

func TestReplayMarksStayInside(t *testing.T) {
	img := image.NewRGBA(image.Rect(0, 0, 100, 80))
	corner := image.Pt(99, 79)
	for _, m := range []*app.StageMoment{
		{Mark: &corner}, {Mark: &corner, MarkTo: &image.Point{}}, {Mark: &corner, MarkTo: &corner}, {Area: image.Rect(50, 50, 500, 500)},
	} {
		m.Shot = &app.StageShot{}
		if marked(img, m).Bounds() != img.Bounds() {
			t.Error("the picture changed size")
		}
	}
	if marked(img, &app.StageMoment{Mark: &corner}) != image.Image(img) {
		t.Error("marked an older picture")
	}
}
