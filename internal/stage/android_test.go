//go:build linux

package stage

import (
	"context"
	"encoding/binary"
	"fmt"
	"image"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestEmulatorClient(t *testing.T) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	var p http.Protocols
	p.SetUnencryptedHTTP2(true)
	srv := &http.Server{Protocols: &p, Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		got = append(got, fmt.Sprintf("%s %x", filepath.Base(r.URL.Path), body))
		w.Header().Set("Content-Type", "application/grpc")
		w.Header().Set("Trailer", "Grpc-Status, Grpc-Message")
		if r.Header.Get("Authorization") != "Bearer secret" {
			w.Header().Set("Grpc-Status", "16")
			w.Header().Set("Grpc-Message", "bad token")
			return
		}
		var msg []byte
		if strings.HasSuffix(r.URL.Path, "getScreenshot") {
			msg = pbBytes(nil, 1, pbInt(pbInt(pbInt(nil, 1, 1), 3, 2), 4, 1))
			msg = pbInt(pbBytes(msg, 4, []byte{1, 2, 3, 255, 4, 5, 6, 255}), 5, 9)
		}
		_, _ = w.Write(append(binary.BigEndian.AppendUint32([]byte{0}, uint32(len(msg))), msg...))
		w.Header().Set("Grpc-Status", "0")
	})}
	go srv.Serve(l)
	defer srv.Close()
	port := l.Addr().(*net.TCPAddr).Port

	c := newEmuClient(port, "secret")
	defer c.close()
	f, _, err := c.screenshot(context.Background(), 2, 1)
	if err != nil {
		t.Fatal(err)
	}
	if px := f.Image().RGBAAt(1, 0); px.R != 4 || px.G != 5 || px.B != 6 {
		t.Fatalf("pixel = %v", px)
	}
	if err := c.touch(context.Background(), 300, 5, true); err != nil {
		t.Fatal(err)
	}
	if want := "sendTouch 000000000a" + "0a0808ac0210052080" + "08"; got[1] != want {
		t.Fatalf("touch = %s, want %s", got[1], want)
	}
	bad := newEmuClient(port, "wrong")
	defer bad.close()
	if _, _, err := bad.screenshot(context.Background(), 0, 0); err == nil || !strings.Contains(err.Error(), "bad token") {
		t.Fatalf("err = %v", err)
	}
}

func TestDescribeUI(t *testing.T) {
	dump := `<?xml version='1.0' encoding='UTF-8' standalone='yes' ?><hierarchy rotation="0"><node index="0" text="" resource-id="" class="android.widget.FrameLayout" content-desc="" clickable="false" enabled="true" bounds="[0,0][1080,2400]">` +
		`<node text="Save &amp; close" resource-id="com.example:id/save" class="android.widget.Button" content-desc="" clickable="true" enabled="false" bounds="[100,200][300,400]"/>` +
		`<node text="" resource-id="" class="android.widget.Switch" content-desc="Wi-Fi" checkable="true" checked="false" clickable="false" enabled="true" bounds="[0,0][100,100]"/>` +
		`<node text="gone" class="android.widget.TextView" enabled="true" bounds="[0,0][0,0]"/>` +
		`</node></hierarchy>UI hierchary dumped to: /dev/tty`
	got, err := describeUI([]byte(dump), 2)
	if err != nil {
		t.Fatal(err)
	}
	want := "Elements, with their centre:\n- Button \"Save & close\" #save (100,150) clickable disabled\n- Switch desc \"Wi-Fi\" (25,25) unchecked"
	if got != want {
		t.Fatalf("got\n%s\nwant\n%s", got, want)
	}
	if _, err := describeUI([]byte("ERROR: could not get idle state."), 2); err == nil || !strings.Contains(err.Error(), "idle state") {
		t.Fatalf("err = %v", err)
	}
}

func TestAndroidCommands(t *testing.T) {
	for in, want := range map[string]string{
		"back": "input keyevent KEYCODE_BACK", "Return": "input keyevent KEYCODE_ENTER",
		"ctrl+a": "input keycombination KEYCODE_CTRL_LEFT KEYCODE_A",
	} {
		if got, err := androidKeyCommand(in); err != nil || got != want {
			t.Errorf("%q: got %s, %v", in, got, err)
		}
	}
	if _, err := androidKeyCommand("; rm"); err == nil {
		t.Error("an unknown key was accepted")
	}
	for _, st := range []Step{{Action: "move"}, {Action: "click", Button: "right"}, {Action: "click", X: 600}} {
		if st.checkAndroid(540, 1200) == nil {
			t.Errorf("%+v was accepted", st)
		}
	}
}

func TestFindSDK(t *testing.T) {
	home := t.TempDir()
	for _, f := range []string{"Sdk/emulator/emulator", ".android/avd/pixel.ini", ".android/avd/tablet.ini"} {
		p := filepath.Join(home, f)
		_ = os.MkdirAll(filepath.Dir(p), 0o755)
		_ = os.WriteFile(p, nil, 0o755)
	}
	sdk, err := findSDK([]string{"HOME=" + home, "ANDROID_HOME=" + home + "/Sdk"})
	if err != nil || sdk.home != home || sdk.avds != home+"/.android/avd" {
		t.Fatalf("%+v, %v", sdk, err)
	}
	_ = os.MkdirAll(home+"/.android/avd/pixel.avd", 0o755)
	_ = os.WriteFile(home+"/.android/avd/pixel.avd/config.ini", []byte("hw.cpu.ncore = 2\nhw.ramSize=3072M\n"), 0o644)
	for freeGB, want := range map[int]string{10: "[-memory 6144 -cores 4]", 7: "[-memory 4096 -cores 4]"} {
		if args, _ := sdk.boost("pixel", freeGB<<20, 16); fmt.Sprint(args) != want {
			got := fmt.Sprint(args)
			t.Errorf("boost with %d GB free = %s, want %s", freeGB, got, want)
		}
	}
	if got, ram := sdk.boost("pixel", 5<<20, 4); len(got) > 0 || ram != 3072 {
		t.Errorf("boost on a small computer = %v, %d MB", got, ram)
	}
	if err := sdk.check("pixel"); err != nil {
		t.Error(err)
	}
	if err := sdk.check("phone"); err == nil || !strings.Contains(err.Error(), "pixel, tablet") {
		t.Errorf("err = %v", err)
	}
}

// TestRealEmulator drives Android's Settings app on an emulator, for example:
//
//	TIRAMISU_TEST_AVD=my_avd go test -run RealEmulator -v ./internal/stage
//
// It leaves the emulator's own state alone.
func TestRealEmulator(t *testing.T) {
	avd := os.Getenv("TIRAMISU_TEST_AVD")
	if avd == "" {
		t.Skip("TIRAMISU_TEST_AVD not set")
	}
	sdk, err := findSDK(os.Environ())
	if err != nil {
		t.Fatal(err)
	}
	disk := func() (s string) {
		for _, f := range []string{"userdata-qemu.img", "userdata-qemu.img.qcow2"} {
			if fi, err := os.Stat(filepath.Join(sdk.avds, avd+".avd", f)); err == nil {
				s += fmt.Sprint(f, fi.Size(), fi.ModTime())
			}
		}
		return s
	}
	before := disk()
	start := time.Now()
	lap := func(what string) { t.Logf("%6.1fs %s", time.Since(start).Seconds(), what) }
	ctx := context.Background()
	const settings = "adb shell am start -W -f 0x10008000 -a android.settings.SETTINGS" // as a new task
	st, err := Open(ctx, Options{AVD: avd, Command: settings})
	if err != nil {
		t.Fatal(err)
	}
	s := st.(*android)
	defer s.Close()
	lap("open")
	save := func(name string) {
		if dir := os.Getenv("TIRAMISU_TEST_OUT"); dir != "" {
			f, _, err := s.Look()
			if err != nil {
				t.Fatal(err)
			}
			b, _ := f.PNG(image.Rectangle{})
			_ = os.WriteFile(filepath.Join(dir, name+".png"), b, 0o644)
		}
	}
	act := func(steps ...Step) {
		t.Helper()
		if err := s.Act(context.Background(), steps); err != nil {
			t.Fatal(err)
		}
	}
	elements := func(want string) string {
		t.Helper()
		var out string
		for i := 0; i < 4; i++ {
			if out, err = s.Elements(); err == nil && strings.Contains(out, want) {
				return out
			}
			time.Sleep(time.Second)
		}
		t.Fatalf("%q is not on the screen (%v):\n%s\n%s", want, err, out, s.Status())
		return ""
	}
	if !strings.Contains(s.Status(), "com.android.settings") {
		t.Fatalf("settings not in front:\n%s\n%s", s.Status(), s.Logs(20))
	}
	list := elements("Search")
	lap("elements")
	save("settings")

	f1, _, err := s.Look()
	if err != nil {
		t.Fatal(err)
	}
	act(Step{Action: "scroll", X: 270, Y: 700, DY: 4})
	f2, _, _ := s.Look()
	if f2.Same(f1) {
		t.Error("scrolling changed nothing")
	}
	lap("scroll and look")
	if png, err := s.Zoom(f2, image.Rect(0, 100, 270, 300)); err != nil || len(png) == 0 {
		t.Error(err)
	}
	act(Step{Action: "scroll", X: 270, Y: 700, DY: -12})

	// Open the search box and type what a shell or `input` could mangle.
	x, y := 0, 0
	for _, l := range strings.Split(list, "\n") {
		if strings.Contains(l, "Search") && x == 0 {
			_, _ = fmt.Sscanf(l[strings.LastIndex(l, "("):], "(%d,%d)", &x, &y)
		}
	}
	save("before-tap")
	act(Step{Action: "click", X: x, Y: y})
	_, _, _ = s.Look()
	// Short of memory, Android ends apps, and at worst the one under test.
	short, _ := s.shell(context.Background(), "echo $(logcat -b events -d | grep -c am_low_memory) times low on memory, $(logcat -b events -d | grep -c am_proc_died) processes ended, $(grep MemTotal /proc/meminfo)")
	t.Log(strings.TrimSpace(short))
	if !strings.Contains(s.Status(), "SearchActivity") {
		save("no-search")
		out, _ := s.shell(context.Background(), "logcat -b events -v time -d | grep -E 'am_proc_died|am_kill|am_crash|am_anr|am_wtf|wm_finish|wm_destroy|wm_task_|wm_resume|wm_set_resumed|wm_relaunch|am_low|wm_stop|user_' | tail -60")
		t.Log(out)
		t.Fatalf("search did not open: %s", s.Status())
	}
	act(Step{Action: "type", Text: `it's $HOME %s`})
	elements(`it's $HOME %s`)
	act(Step{Action: "type", Text: "é☃"}, Step{Action: "type", Text: "1234"})
	elements(`it's $HOME %sé☃1234`)
	lap("typed")
	save("typed")

	// A secret arrives whole and doesn't stay on the clipboard.
	const secret = "Kw-Horse_7&x!teh Pass"
	act(Step{Action: "key", Keys: "ctrl+a"}, Step{Action: "type", Text: secret, Private: &Private{Password: true}})
	s.LetGo()
	elements(`"` + secret + `"`)
	save("secret")
	act(Step{Action: "key", Keys: "ctrl+a"}, Step{Action: "key", Keys: "backspace"})
	if _, err := s.shell(ctx, "input keyevent KEYCODE_PASTE"); err != nil {
		t.Error(err)
	}
	time.Sleep(time.Second)
	if out, err := s.Elements(); err != nil || strings.Contains(out, "Horse") {
		t.Errorf("the secret can still be pasted (%v):\n%s", err, out)
	}
	act(Step{Action: "type", Text: "é☃1234"})
	lap("secret")

	// The user takes over: live keys, their clipboard, then a finger.
	input := func(ins ...Input) {
		t.Helper()
		for _, in := range ins {
			if err := s.Input(in); err != nil {
				t.Fatal(err)
			}
		}
		sleep(context.Background(), 1500*time.Millisecond)
	}
	input(Input{Kind: InputText, Text: "Abx"}, Input{Kind: InputKey, Keys: "backspace"}, Input{Kind: InputPaste, Text: "ünd"})
	elements("é☃1234Abünd")
	input(Input{Kind: InputKey, Keys: "escape"}, Input{Kind: InputKey, Keys: "home"})
	if st := s.Status(); !strings.Contains(st, "Launcher") {
		t.Errorf("Home didn't go home: %s", st)
	}
	w, h := s.Size()
	input(Input{Kind: InputDown, X: w / 2, Y: h * 3 / 4, Button: "left"})
	for i := 1; i <= 10; i++ {
		if err := s.Input(Input{Kind: InputMove, X: w / 2, Y: h*3/4 - i*h/20}); err != nil {
			t.Fatal(err)
		}
	}
	input(Input{Kind: InputUp, X: w / 2, Y: h / 4})
	save("user-swiped")
	s.LetGo()
	lap("user")

	act(Step{Action: "key", Keys: "home"})
	time.Sleep(time.Second)
	if strings.Contains(s.Status(), "com.android.settings") {
		t.Error("the home key did nothing")
	}
	if done, err := Rerun(ctx, st, Options{AVD: avd, Command: settings}); !done || err != nil {
		t.Fatalf("rerun: %v %v", done, err)
	}
	if !strings.Contains(s.Status(), "com.android.settings") {
		t.Errorf("the second command did not bring settings back: %s", s.Status())
	}
	lap("rerun")
	s.NewLogs(5)
	_, _ = s.shell(ctx, "am crash com.android.settings")
	time.Sleep(2 * time.Second)
	if out := s.NewLogs(5); !strings.Contains(out, "in com.android.settings:") {
		t.Errorf("the crash went unnoticed: %q\n%s", out, s.Logs(20))
	}
	if out := s.NewLogs(5); strings.Contains(out, "in com.android.settings:") {
		t.Error("the crash was reported twice")
	}
	lap("crash")
	s.Close()
	lap("closed")
	if left := append(markedProcs(s.emu.mark), markedProcs(s.app.mark)...); len(left) > 0 {
		t.Errorf("still running: %v", left)
	}
	if _, err := os.Stat(s.dir); err == nil {
		t.Error("the stage's directory was left behind")
	}
	if disk() != before {
		t.Error("the emulator's own disk changed")
	}
}

// Turning the phone turns the picture, the touches and the elements with it.
func TestRealEmulatorTurns(t *testing.T) {
	avd := os.Getenv("TIRAMISU_TEST_AVD")
	if avd == "" {
		t.Skip("TIRAMISU_TEST_AVD not set")
	}
	ctx := context.Background()
	st, err := Open(ctx, Options{AVD: avd, Command: "adb shell am start -W -f 0x10008000 -a android.settings.DISPLAY_SETTINGS"})
	if err != nil {
		t.Fatal(err)
	}
	s := st.(*android)
	defer s.Close()
	w, h := s.Size()
	// look returns the picture, and how light it is.
	look := func(name string, w, h int) (light int) {
		t.Helper()
		start := time.Now()
		f, settled, err := s.Look()
		if err != nil || f.W != w || f.H != h {
			t.Fatalf("%s: %dx%d, want %dx%d (%v)", name, f.W, f.H, w, h, err)
		}
		if gw, gh := s.Size(); gw != w || gh != h {
			t.Errorf("%s: Size is %dx%d", name, gw, gh)
		}
		if dir := os.Getenv("TIRAMISU_TEST_OUT"); dir != "" {
			b, _ := Screenshot(s)
			_ = os.WriteFile(filepath.Join(dir, name+".png"), b, 0o644)
		}
		for _, c := range f.pix {
			light += int(c)
		}
		t.Logf("%s: settled %v in %v", name, settled, time.Since(start).Round(time.Millisecond))
		return light / len(f.pix)
	}
	tap := func(what string) {
		t.Helper()
		list, err := s.Elements()
		if err != nil {
			t.Fatal(err)
		}
		for _, l := range strings.Split(list, "\n") {
			if x, y := 0, 0; strings.Contains(l, what) {
				_, _ = fmt.Sscanf(l[strings.LastIndex(l, "("):], "(%d,%d)", &x, &y)
				if i := strings.LastIndex(l, ")"); i > 0 {
					_, _ = fmt.Sscanf(l[strings.LastIndex(l[:i], "("):], "(%d,%d)", &x, &y)
				}
				if err := s.Act(ctx, []Step{{Action: "click", X: x, Y: y}}); err != nil {
					t.Fatal(err)
				}
				return
			}
		}
		t.Fatalf("no %q in:\n%s", what, list)
	}
	was := look("light", w, h)
	tap(`Switch desc "Dark theme"`)
	// The first look has to show it, not just the mark of the finger.
	if now := look("dark", w, h); now > was-50 {
		t.Errorf("the look after the tap was too early: %d, then %d", was, now)
	}

	if err := s.Act(ctx, []Step{{Action: "key", Keys: "rotate"}}); err != nil {
		t.Fatal(err)
	}
	look("on-its-side", h, w)
	tap(`"Brightness level"`)
	look("tapped", h, w)
	if list, _ := s.Elements(); !strings.Contains(list, "brightness") && !strings.Contains(list, "SeekBar") {
		t.Errorf("the tap missed:\n%s", list)
	}
	if err := s.Input(Input{Kind: InputKey, Keys: "back"}); err != nil {
		t.Error(err)
	}
	if err := s.Input(Input{Kind: InputKey, Keys: "rotate"}); err != nil {
		t.Error(err)
	}
	time.Sleep(1500 * time.Millisecond) // the live view finds out by itself
	if gw, gh := s.Size(); gw != w || gh != h {
		t.Errorf("turned back, Size is %dx%d", gw, gh)
	}

	// The emulator's own way of turning also turns the picture it hands out.
	_, _ = s.shell(ctx, "settings put system accelerometer_rotation 1")
	for i, d := range [][2]int{{h, w}, {w, h}} {
		if i == 1 {
			_, _ = s.shell(ctx, "settings put system accelerometer_rotation 0; settings put system user_rotation 0")
		} else {
			cmd := exec.Command(s.sdk.adb(), "-s", s.serial, "emu", "rotate")
			cmd.Env = s.sdk.env()
			if out, err := cmd.CombinedOutput(); err != nil {
				t.Fatalf("%v %s", err, out)
			}
		}
		time.Sleep(2 * time.Second)
		look(fmt.Sprintf("held-on-its-side-%d", i), d[0], d[1])
	}

	if err := s.Input(Input{Kind: InputKey, Keys: "power"}); err != nil {
		t.Error(err)
	}
	time.Sleep(1500 * time.Millisecond)
	if f, _ := s.Capture(); !f.black() {
		t.Error("the power button left the screen on")
	}
	s.LetGo()
	time.Sleep(1500 * time.Millisecond)
	if f, _ := s.Capture(); f.black() {
		t.Error("the screen is still off for Claude")
	}
}
