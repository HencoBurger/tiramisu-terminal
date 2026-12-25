//go:build linux

package stage

import (
	"bytes"
	"context"
	"fmt"
	"image"
	"image/png"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"
)

func openTestApp(t *testing.T, mode, prefix string) *desktop {
	t.Helper()
	if _, err := exec.LookPath("Xvfb"); err != nil {
		t.Skip("Xvfb not installed")
	}
	s, err := Open(context.Background(), Options{
		Command: prefix + os.Args[0], Env: append(os.Environ(), "STAGE_TEST_APP="+mode), Width: 640, Height: 480,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	if !strings.Contains(s.Status(), "stage test app") {
		t.Fatalf("no window: %s\n%s", s.Status(), s.Logs(50))
	}
	return s.(*desktop)
}

// waitLogs waits until the app has printed all of want, in order.
func waitLogs(t *testing.T, s Stage, want ...string) {
	t.Helper()
	joined := strings.Join(want, "\n")
	for deadline := time.Now().Add(3 * time.Second); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
		if strings.Contains(s.Logs(500), joined) {
			return
		}
	}
	t.Fatalf("app did not print\n%s\ngot\n%s", joined, s.Logs(500))
}

func TestSeeAndClick(t *testing.T) {
	s := openTestApp(t, "1", "")
	// The app asked for 900x700: without a window manager, fitting it is on us.
	if !strings.Contains(s.Status(), "640x480 at (0,0)") {
		t.Errorf("window not fitted to the screen: %s", s.Status())
	}
	before, settled, err := s.Look()
	if err != nil || !settled {
		t.Fatalf("look: settled=%v err=%v", settled, err)
	}
	if c := before.Image().RGBAAt(600, 400); c.R != 0xff || c.B != 0 {
		t.Fatalf("colour before the click = %v, want red", c)
	}
	if err := s.Act(context.Background(), []Step{{Action: "click", X: 123, Y: 45, Count: 2}, {Action: "scroll", X: 50, Y: 60, DY: -1}}); err != nil {
		t.Fatal(err)
	}
	waitLogs(t, s, "press 1 at 123,45", "release 1 at 123,45", "press 1 at 123,45", "release 1 at 123,45", "press 4 at 50,60")
	after, _, err := s.Look()
	if err != nil {
		t.Fatal(err)
	}
	if c := after.Image().RGBAAt(600, 400); c.B != 0xff || c.R != 0 {
		t.Fatalf("colour after the click = %v, want blue", c)
	}
	data, err := after.PNG(image.Rect(10, 20, 110, 70))
	if err != nil {
		t.Fatal(err)
	}
	if img, err := png.Decode(bytes.NewReader(data)); err != nil || img.Bounds().Dx() != 100 || img.Bounds().Dy() != 50 {
		t.Fatalf("region: %v %v", img, err)
	}
	if err := s.Act(context.Background(), []Step{{Action: "drag", X: 10, Y: 10, ToX: 200, ToY: 100}}); err != nil {
		t.Fatal(err)
	}
	waitLogs(t, s, "press 1 at 10,10", "release 1 at 200,100")
}

func TestType(t *testing.T) {
	s := openTestApp(t, "1", "")
	// é is on no key of the default layout, nor is the snowman.
	const text = "aB!é☃\n"
	if err := s.Act(context.Background(), []Step{{Action: "type", Text: text}, {Action: "key", Keys: "ctrl+t"}}); err != nil {
		t.Fatal(err)
	}
	waitLogs(t, s, "key 74 ctrl=true")
	pos := 0
	logs := s.Logs(500)
	for _, r := range text {
		want := fmt.Sprintf("key %x ctrl=false", runeKeysym(r))
		i := strings.Index(logs[pos:], want)
		if i < 0 {
			t.Fatalf("%q did not arrive in order (%s):\n%s", r, want, logs)
		}
		pos += i + len(want)
	}
}

// The first look must not show a window that hasn't drawn itself yet.
func TestOpenWaitsForDrawing(t *testing.T) {
	s := openTestApp(t, "slow", "")
	f, _, err := s.Look()
	if err != nil || f.black() {
		t.Fatalf("still black (%v)", err)
	}
}

// Tiramisu can run on a stage itself. The outer stage must leave the inner
// display alone, or the inner app loses it before it can clean up.
func TestNestedServerIsNotMarked(t *testing.T) {
	t.Setenv(markEnv, "outer")
	s := openTestApp(t, "1", "")
	env, err := os.ReadFile(fmt.Sprintf("/proc/%d/environ", s.server.pid()))
	if err != nil || bytes.Contains(env, []byte(markEnv+"=outer")) {
		t.Fatalf("marked, or unreadable (%v)", err)
	}
}

func TestInvalidBatchDoesNothing(t *testing.T) {
	s := openTestApp(t, "1", "")
	err := s.Act(context.Background(), []Step{{Action: "click", X: 5, Y: 5}, {Action: "click", X: 5000, Y: 5}})
	if err == nil || !strings.Contains(err.Error(), "step 2") {
		t.Fatalf("err = %v", err)
	}
	time.Sleep(100 * time.Millisecond)
	if strings.Contains(s.Logs(50), "press") {
		t.Fatal("the valid step ran although the batch was rejected")
	}
}

func TestSettleGivesUp(t *testing.T) {
	s := openTestApp(t, "spin", "")
	start := time.Now()
	f, settled, err := s.Look()
	if err != nil || f == nil {
		t.Fatal(err)
	}
	if took := time.Since(start); settled || took > settleMax+2*time.Second {
		t.Fatalf("settled=%v after %v", settled, took)
	}
}

func TestCloseEndsEverything(t *testing.T) {
	// A helper that ignores SIGTERM, in a session of its own.
	s := openTestApp(t, "1", `setsid sh -c 'trap "" TERM; while :; do sleep 0.2; done' & `)
	if len(markedProcs(s.app.mark)) < 3 {
		t.Fatalf("processes = %v", markedProcs(s.app.mark))
	}
	server := s.server.pid()
	s.Close()
	if left := markedProcs(s.app.mark); len(left) > 0 {
		t.Fatalf("still running: %v", left)
	}
	if _, err := os.Stat(fmt.Sprintf("/proc/%d", server)); err == nil {
		t.Fatal("Xvfb still running")
	}
	if _, err := os.Stat(s.dir); err == nil {
		t.Fatal("private directory left behind")
	}
	if _, _, err := s.Look(); err != ErrClosed {
		t.Fatalf("look after close: %v", err)
	}
}

// An app gets one SIGTERM and the time to act on it.
func TestCloseIsPolite(t *testing.T) {
	out := t.TempDir() + "/log"
	s := openTestApp(t, "1", `sh -c 'trap "echo term >>`+out+`; sleep 0.5; echo clean >>`+out+`; exit" TERM; while :; do sleep 0.1; done' & `)
	s.Close()
	if got, _ := os.ReadFile(out); string(got) != "term\nclean\n" {
		t.Fatalf("got %q", got)
	}
}

func TestDisplayDeathClosesStage(t *testing.T) {
	s := openTestApp(t, "1", "")
	_ = s.server.cmd.Process.Kill()
	select {
	case <-s.Done():
	case <-time.After(10 * time.Second):
		t.Fatal("stage did not close")
	}
}

func TestAppThatFails(t *testing.T) {
	if _, err := exec.LookPath("Xvfb"); err != nil {
		t.Skip("Xvfb not installed")
	}
	s, err := Open(context.Background(), Options{Command: "echo boom >&2; exit 3"})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	waitLogs(t, s, "boom")
	if st := s.Status(); !strings.Contains(st, "exit status 3") {
		t.Fatalf("status = %q", st)
	}
}

func TestStageEnv(t *testing.T) {
	env := strings.Join(stageEnv([]string{"A=1", "DISPLAY=:0", "WAYLAND_DISPLAY=wayland-0"}, 7, "/a"), "\n")
	for _, bad := range []string{":0", "WAYLAND"} {
		if strings.Contains(env, bad) {
			t.Errorf("%s leaked into\n%s", bad, env)
		}
	}
	if !strings.Contains(env, "A=1") || !strings.Contains(env, "DISPLAY=:7") {
		t.Error(env)
	}
}

func TestParseChord(t *testing.T) {
	for in, want := range map[string][]uint32{
		"ctrl+shift+t": {0xffe3, 0xffe1, 't'}, "Page_Down": {0xff56}, "F12": {0xffc9}, "+": {'+'},
	} {
		if got, err := parseChord(in); err != nil || fmt.Sprint(got) != fmt.Sprint(want) {
			t.Errorf("%q = %x, %v", in, got, err)
		}
	}
	for _, bad := range []string{"", "ctrl+", "hyper+x"} {
		if _, err := parseChord(bad); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
}
