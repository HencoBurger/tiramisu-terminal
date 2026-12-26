package stage

import (
	"bufio"
	"cmp"
	"context"
	"errors"
	"fmt"
	"image"
	"net"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

const (
	androidMaxSide = 1280                    // longer screens are shown scaled down by a whole number
	androidMinFree = 3 * 1024 * 1024         // kB of memory an emulator needs to start
	androidQuiet   = 450 * time.Millisecond  // phones pause between a tap and what follows
	androidReact   = 400 * time.Millisecond  // before a look after input
	androidLate    = 1500 * time.Millisecond // for a tap to show more than the mark of the finger
	adbTimeout     = 30 * time.Second
	maxDigits      = 8                      // longer numbers are pasted, like text
	clipboardSync  = 600 * time.Millisecond // for the phone to notice a new clipboard
	typeLanding    = 1000 * time.Millisecond
	homeSteady     = 3 * time.Second  // the phone is ready once it has been calm this long,
	homeMax        = 25 * time.Second // or the home screen has been up this long
	launchGrace    = 4 * time.Second  // for an app to come up once its launch command has ended
	launchMax      = 20 * time.Second // the same, while a screen is visibly on its way
)

// androidSDK is where the tools and the user's emulators are.
type androidSDK struct {
	root string
	home string // the home folder whose .android holds the emulators and adb's keys
	avds string // directory with the emulators
}

// findSDK looks in the caller's environment first. The caller's HOME may not
// be the user's real one (a Claude account can have its own), so both count.
func findSDK(env []string) (androidSDK, error) {
	get := func(name string) string {
		for i := len(env) - 1; i >= 0; i-- {
			if v, ok := strings.CutPrefix(env[i], name+"="); ok {
				return v
			}
		}
		return ""
	}
	homes := []string{get("HOME")}
	if u, err := user.Current(); err == nil {
		homes = append(homes, u.HomeDir)
	}
	sdk := androidSDK{}
	roots := []string{get("ANDROID_HOME"), get("ANDROID_SDK_ROOT")}
	avds := []string{get("ANDROID_AVD_HOME")}
	if d := get("ANDROID_USER_HOME"); d != "" {
		avds = append(avds, filepath.Join(d, "avd"))
	}
	for _, h := range homes {
		if h != "" {
			roots = append(roots, filepath.Join(h, "Android", "Sdk"))
			avds = append(avds, filepath.Join(h, ".android", "avd"))
		}
	}
	for _, r := range roots {
		if r == "" {
			continue
		}
		if _, err := os.Stat(filepath.Join(r, "emulator", "emulator")); err == nil {
			sdk.root = r
			break
		}
	}
	if sdk.root == "" {
		return sdk, errors.New("no Android SDK with an emulator found; set ANDROID_HOME")
	}
	for _, d := range avds {
		if d != "" && len(listAVDs(d)) > 0 {
			sdk.avds = d
			break
		}
	}
	if sdk.avds == "" {
		return sdk, errors.New("no Android emulators exist; create one in Android Studio's Device Manager")
	}
	sdk.home = homes[len(homes)-1]
	if filepath.Base(filepath.Dir(sdk.avds)) == ".android" {
		sdk.home = filepath.Dir(filepath.Dir(sdk.avds))
	}
	return sdk, nil
}

func listAVDs(dir string) []string {
	files, _ := filepath.Glob(filepath.Join(dir, "*.ini"))
	var names []string
	for _, f := range files {
		names = append(names, strings.TrimSuffix(filepath.Base(f), ".ini"))
	}
	sort.Strings(names)
	return names
}

// boost gives an emulator set up with little memory or few cores more of them,
// for this run, if the computer can spare it. Recent Android versions don't
// hold up with 3 GB: they keep killing apps, the one under test included. With
// 4 GB that still happens now and then, right after starting.
func (sdk androidSDK) boost(avd string, freeKB, cpus int) (args []string, ramMB int) {
	const cores = 4
	conf := map[string]int{}
	data, _ := os.ReadFile(filepath.Join(sdk.avds, avd+".avd", "config.ini"))
	for _, line := range strings.Split(string(data), "\n") {
		k, v, _ := strings.Cut(line, "=")
		// The size is in MB, sometimes written with the unit.
		n, err := strconv.Atoi(strings.TrimRight(strings.TrimSpace(v), "MmBb"))
		if err == nil {
			conf[strings.TrimSpace(k)] = n
		}
	}
	ramMB = conf["hw.ramSize"]
	for _, more := range []int{6144, 4096} {
		if ramMB > 0 && ramMB < more && freeKB/1024 > more+2048 {
			args = append(args, "-memory", strconv.Itoa(more))
			ramMB = more
			break
		}
	}
	if n := conf["hw.cpu.ncore"]; n > 0 && n < cores && cpus >= 2*cores {
		args = append(args, "-cores", strconv.Itoa(cores))
	}
	return args, ramMB
}

func (sdk androidSDK) check(avd string) error {
	names := listAVDs(sdk.avds)
	for _, n := range names {
		if n == avd {
			return nil
		}
	}
	return fmt.Errorf("no emulator is called %q; there are: %s", avd, strings.Join(names, ", "))
}

// env is an environment for the SDK's own tools.
func (sdk androidSDK) env() []string {
	return append(without(os.Environ(), "HOME", "ANDROID_SERIAL", "ANDROID_AVD_HOME", "ANDROID_HOME", "ANDROID_SDK_ROOT"),
		"HOME="+sdk.home, "ANDROID_AVD_HOME="+sdk.avds, "ANDROID_HOME="+sdk.root, "ANDROID_SDK_ROOT="+sdk.root)
}

func (sdk androidSDK) adb() string { return filepath.Join(sdk.root, "platform-tools", "adb") }

// android is a stage on an emulator of its own, without a window.
type android struct {
	avd  string
	keep bool
	sdk  androidSDK
	dir  string

	port   int
	serial string
	emu    *proc
	emuLog logBuffer
	grpc   *emuClient
	w, h   int          // stage size, with the phone held upright
	scale  int          // device pixels per stage pixel
	turned atomic.Int32 // the rotation, as of the last time it was read

	restore string // device command that undoes prepare

	ctx    context.Context
	cancel context.CancelFunc
	actMu  sync.Mutex

	mu      sync.Mutex
	command string
	app     *proc // the command last run on the host
	logs    *logBuffer
	// Guarded by actMu:
	turn             context.Context // of the Act or Input under way
	finger           bool            // the user's, on the screen
	fingerX, fingerY int
	pasted           bool
	slept            bool // the user pressed the power button

	before atomic.Pointer[Frame] // the screen before the last Act, until looked at

	lastFront  string // the window in front at the last look
	crashSince string // device time up to which crashes have been reported
	runs       int

	closeOnce sync.Once
	done      chan struct{}
}

// openAndroid starts the emulator, waits for Android and runs the command.
func openAndroid(ctx context.Context, o Options) (*android, error) {
	sdk, err := findSDK(o.Env)
	if err != nil {
		return nil, err
	}
	if err := sdk.check(o.AVD); err != nil {
		return nil, err
	}
	if err := emulators.room(); err != nil {
		return nil, err
	}
	dir, err := stageDir()
	if err != nil {
		return nil, err
	}
	s := &android{avd: o.AVD, keep: o.Keep, sdk: sdk, dir: dir, done: make(chan struct{}), logs: &logBuffer{}}
	s.ctx, s.cancel = context.WithCancel(context.Background())
	stop := context.AfterFunc(ctx, s.cancel) // giving up on the open closes the stage
	bootCtx, cancel := context.WithTimeout(s.ctx, o.Timeout)
	defer cancel()
	started := time.Now()
	if err := s.boot(bootCtx, o); err != nil {
		stop()
		s.Close()
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, err
	}
	if !stop() {
		s.Close()
		return nil, ctx.Err()
	}
	go s.watchRotation()
	go func() {
		<-s.emu.done
		s.Close()
	}()
	o.Timeout = max(o.Timeout-time.Since(started), 10*time.Second)
	if err := s.run(ctx, o); err != nil {
		s.Close()
		return nil, err
	}
	return s, nil
}

func (s *android) boot(ctx context.Context, o Options) error {
	// The adb server is shared and outlives the stage, so it is started without
	// the stage's mark.
	start := exec.CommandContext(ctx, s.sdk.adb(), "start-server")
	start.Env = without(s.sdk.env(), markEnv)
	if out, err := start.CombinedOutput(); err != nil {
		return fmt.Errorf("start adb: %v\n%s", err, lastLines(string(out), 5))
	}
	// On Linux the emulator often refuses a GPU that works, and is slow without
	// it. So the GPU is asked for, with software rendering to fall back on.
	var err error
	for _, gpu := range []string{"host", "swiftshader"} {
		if err = s.startEmulator(gpu, o.OnProcess); err != nil {
			return err
		}
		if err = s.awaitBoot(ctx); err == nil {
			break
		}
		if !s.emu.exited() || ctx.Err() != nil {
			return err
		}
	}
	if err != nil {
		return err
	}
	s.readRotation(ctx)
	full, err := s.capture(ctx, 0)
	if err != nil {
		return err
	}
	full.W, full.H = s.rotation().size(full.W, full.H)
	s.scale = (max(full.W, full.H) + androidMaxSide - 1) / androidMaxSide
	s.w, s.h = full.W/s.scale, full.H/s.scale
	out, _ := s.shell(ctx, "date +%s.000")
	s.crashSince = strings.TrimSpace(out)
	return nil
}

func (s *android) startEmulator(gpu string, onProcess func(int)) error {
	port, release, err := freeEmulatorPort()
	if err != nil {
		return err
	}
	defer release()
	grpcPort, err := freePort()
	if err != nil {
		return err
	}
	s.port, s.serial = port, fmt.Sprintf("emulator-%d", port)
	args := []string{"-avd", s.avd, "-port", strconv.Itoa(port), "-grpc", strconv.Itoa(grpcPort), "-grpc-use-token",
		"-gpu", gpu, "-no-window", "-no-audio", "-no-boot-anim", "-no-snapshot", "-no-metrics"}
	if !s.keep {
		args = append(args, "-read-only")
	}
	if err := s.launch(args); err != nil {
		return err
	}
	if onProcess != nil {
		onProcess(s.emu.pid())
	}
	// The emulator announces its access token in the runtime directory. The port
	// stays reserved until then, as the emulator has taken it by that time.
	for deadline := time.Now().Add(30 * time.Second); time.Now().Before(deadline) && !s.emu.exited(); {
		if token := readToken(s.dir, s.emu.pid()); token != "" {
			s.grpc = newEmuClient(grpcPort, token)
			return nil
		}
		if !sleep(s.ctx, 100*time.Millisecond) {
			return ErrClosed
		}
	}
	if s.emu.exited() {
		return nil // awaitBoot reports it, or another rendering mode is tried
	}
	return errors.New("the emulator did not start:\n" + s.emuLog.tail(10))
}

// launch runs the emulator with as much memory as can be spared.
func (s *android) launch(args []string) error {
	// One at a time, so that each sees what the others are going to use.
	emulators.mu.Lock()
	defer emulators.mu.Unlock()
	if err := emulators.roomLocked(); err != nil {
		return err
	}
	more, ramMB := s.sdk.boost(s.avd, emulators.free(), runtime.NumCPU())
	cmd := exec.Command(filepath.Join(s.sdk.root, "emulator", "emulator"), append(args, more...)...)
	// Emulators share a network helper found through the runtime directory, and
	// it ends with the emulator that started it. With a directory of its own,
	// the stage can't take the network from the user's emulators.
	cmd.Env = append(without(s.sdk.env(), "XDG_RUNTIME_DIR"), "XDG_RUNTIME_DIR="+s.dir)
	var err error
	if s.emu, err = startProc(cmd, s.dir+"/emulator", &s.emuLog, true); err != nil {
		return fmt.Errorf("start the emulator: %w", err)
	}
	emulators.add(s.emu, ramMB*1024)
	return nil
}

func readToken(dir string, pid int) string {
	data, err := os.ReadFile(filepath.Join(dir, "avd", "running", fmt.Sprintf("pid_%d.ini", pid)))
	if err != nil {
		return ""
	}
	for _, line := range strings.Split(string(data), "\n") {
		if v, ok := strings.CutPrefix(line, "grpc.token="); ok {
			return strings.TrimSpace(v)
		}
	}
	return ""
}

// awaitBoot waits until the home screen is up to stay. Android says it has
// booted before that. It then starts so much at once that it runs out of memory
// and kills apps for a while; when that hits the home screen, it comes back over
// an app started meanwhile. So the phone is ready once processes stop dying.
func (s *android) awaitBoot(ctx context.Context) error {
	prepared := false
	var up, since time.Time
	last := ""
	for {
		if s.emu.exited() {
			return errors.New("the emulator ended while starting:\n" + s.emuLog.tail(15))
		}
		out, err := s.shell(ctx, "getprop sys.boot_completed")
		if err == nil && strings.TrimSpace(out) == "1" {
			if !prepared {
				prepared = s.prepare(ctx)
			}
			now := s.focus(ctx)
			// Only activities have a slash; the lock screen, say, does not.
			// FallbackHome stands in until the real home screen can start.
			if !strings.Contains(now, "/") || strings.Contains(now, "FallbackHome") {
				now = ""
			}
			if now != "" {
				if up.IsZero() {
					up = time.Now()
				}
				deaths, _ := s.shell(ctx, "logcat -d -b events -s am_proc_died | wc -l")
				now += " " + strings.TrimSpace(deaths)
			}
			if now != last {
				last, since = now, time.Now()
			}
			if now != "" && (time.Since(since) >= homeSteady || time.Since(up) >= homeMax) {
				return nil
			}
		}
		if strings.Contains(out, "unauthorized") {
			return fmt.Errorf("the emulator %s hasn't approved this computer for debugging. Ask the user to start it once themselves, "+
				"from Android Studio, and to answer \"Allow USB debugging?\" with Always allow. If it did work before, "+
				"adb was started from another home folder: run `adb kill-server` and try again", s.avd)
		}
		if !sleep(ctx, 500*time.Millisecond) {
			if s.ctx.Err() != nil {
				return ErrClosed
			}
			return errors.New("Android did not finish starting in time; try a longer timeout_seconds")
		}
	}
}

// stageSettings are what a phone on a stage needs set.
var stageSettings = []struct{ name, value string }{
	// The screen must not turn off while nobody touches it.
	{"global stay_on_while_plugged_in", "15"},
	// The emulator's touches look like a pen's. Android then covers the first
	// text field with a handwriting tutorial, which swallows the text.
	{"secure stylus_handwriting_enabled", "0"},
	// Only to be put back: turning the phone changes them.
	{"system accelerometer_rotation", ""},
	{"system user_rotation", ""},
}

// prepare applies stageSettings and unlocks the screen.
func (s *android) prepare(ctx context.Context) bool {
	var get, set, restore []string
	for _, st := range stageSettings {
		get = append(get, "settings get "+st.name)
		if st.value != "" {
			set = append(set, "settings put "+st.name+" "+st.value)
		}
	}
	out, err := s.shell(ctx, strings.Join(append(append(get, set...), "input keyevent KEYCODE_WAKEUP", "wm dismiss-keyguard"), "; "))
	if err != nil {
		return false
	}
	// Put back on closing, for an emulator whose changes are kept.
	old := strings.Split(out, "\n")
	for i, st := range stageSettings {
		undo := "settings delete " + st.name
		if i < len(old) {
			if n, err := strconv.Atoi(strings.TrimSpace(old[i])); err == nil {
				undo = fmt.Sprintf("settings put %s %d", st.name, n)
			}
		}
		restore = append(restore, undo)
	}
	s.restore = strings.Join(restore, "; ")
	return true
}

// run replaces the command running on the host, typically one that installs
// and starts the app, and waits for it to end or for the app to show.
func (s *android) run(ctx context.Context, o Options) error {
	s.mu.Lock()
	old := s.app
	s.app = nil
	s.command = strings.TrimSpace(o.Command)
	s.logs = &logBuffer{}
	s.runs++
	mark := fmt.Sprintf("%s/app%d", s.dir, s.runs)
	logs := s.logs
	s.mu.Unlock()
	if old != nil {
		old.stop()
	}
	if s.Closed() {
		return ErrClosed
	}
	if strings.TrimSpace(o.Command) == "" {
		return nil
	}
	before := s.focus(s.ctx)
	cmd := exec.Command("/bin/sh", "-c", o.Command)
	cmd.Dir = o.WorkDir
	cmd.Env = s.commandEnv(o.Env)
	app, err := startProc(cmd, mark, logs, false)
	if err != nil {
		return fmt.Errorf("start the command: %w", err)
	}
	s.mu.Lock()
	s.app = app
	closed := s.Closed() // Close may have missed it
	s.mu.Unlock()
	if closed {
		app.stop()
		return ErrClosed
	}
	if o.OnProcess != nil {
		o.OnProcess(app.pid())
	}
	ctx, cancel := context.WithTimeout(ctx, o.Timeout)
	defer cancel()
	ended := time.Time{}
	for {
		now := s.focus(s.ctx)
		if app.exited() {
			if ended.IsZero() {
				ended = time.Now()
			}
			waited := time.Since(ended)
			if !app.cmd.ProcessState.Success() || waited > launchMax || waited > launchGrace && now != "" {
				return nil
			}
		}
		if strings.Contains(now, "/") && now != before {
			return nil
		}
		select {
		case <-ctx.Done():
			return nil
		case <-s.ctx.Done():
			return ErrClosed
		case <-time.After(300 * time.Millisecond):
		}
	}
}

// commandEnv points adb, Gradle and the like at this emulator only.
func (s *android) commandEnv(base []string) []string {
	path, gradle := "", ""
	for _, kv := range base {
		if v, ok := strings.CutPrefix(kv, "PATH="); ok {
			path = v
		}
		if v, ok := strings.CutPrefix(kv, "GRADLE_OPTS="); ok {
			gradle = v + " "
		}
	}
	return append(without(base, "PATH", "GRADLE_OPTS", "ANDROID_SERIAL", "ANDROID_HOME"),
		"PATH="+filepath.Join(s.sdk.root, "platform-tools")+":"+path,
		"ANDROID_HOME="+s.sdk.root, "ANDROID_SERIAL="+s.serial,
		// A Gradle daemon started here would end with the stage, and with it any
		// other build that had come to use it.
		"GRADLE_OPTS="+gradle+"-Dorg.gradle.daemon=false")
}

// shell runs a script on the device.
func (s *android) shell(ctx context.Context, script string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, adbTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, s.sdk.adb(), "-s", s.serial, "shell", script)
	cmd.Env = without(s.sdk.env(), markEnv)
	out, err := cmd.CombinedOutput()
	return string(out), err
}

var crashedRe = regexp.MustCompile(`Process: ([^\s,]+)`)

var focusRe = regexp.MustCompile(`mCurrentFocus=Window\{\S+ \S+ ([^}]+)\}`)

// focus is the window in front, such as "com.example/com.example.MainActivity".
func (s *android) focus(ctx context.Context) string {
	out, err := s.shell(ctx, "dumpsys window | grep mCurrentFocus")
	if err != nil {
		return ""
	}
	if m := focusRe.FindStringSubmatch(out); m != nil {
		return m[1]
	}
	return ""
}

func (s *android) Title() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.command == "" {
		return s.avd
	}
	return s.avd + "  ·  " + s.command
}

func (s *android) Size() (w, h int)      { return s.rotation().size(s.w, s.h) }
func (s *android) Done() <-chan struct{} { return s.done }
func (s *android) Closed() bool          { return s.ctx.Err() != nil }

func (s *android) Capture() (*Frame, error) {
	if s.Closed() {
		return nil, ErrClosed
	}
	return s.capture(s.ctx, max(s.w, s.h))
}

// capture returns the screen the right way up, with no side longer than side
// unless that is 0.
func (s *android) capture(ctx context.Context, side int) (*Frame, error) {
	f, held, err := s.grpc.screenshot(ctx, side, side)
	if err != nil {
		return nil, err
	}
	return f.upright(s.rotation() - held), nil
}

func (s *android) rotation() rotation { return rotation(s.turned.Load()) }

const rotationCmd = "dumpsys display 2>/dev/null | grep -m1 -oE 'mCurrentOrientation=[0-3]'"

func (s *android) noteRotation(line string) (changed bool) {
	_, n, ok := strings.Cut(strings.TrimSpace(line), "mCurrentOrientation=")
	r, err := strconv.Atoi(n)
	return ok && err == nil && s.turned.Swap(int32(r)) != int32(r)
}

// readRotation asks Android which way up it draws. Apps can change that too.
func (s *android) readRotation(ctx context.Context) (changed bool) {
	out, _ := s.shell(ctx, rotationCmd)
	return s.noteRotation(out)
}

// watchRotation keeps up with it for the live view.
func (s *android) watchRotation() {
	for {
		cmd := exec.CommandContext(s.ctx, s.sdk.adb(), "-s", s.serial, "shell",
			"while :; do r=$("+rotationCmd+"); [ \"$r\" != \"$was\" ] && echo \"$r\"; was=$r; sleep 0.3; done")
		cmd.Env = without(s.sdk.env(), markEnv)
		if out, err := cmd.StdoutPipe(); err == nil && cmd.Start() == nil {
			for sc := bufio.NewScanner(out); sc.Scan(); {
				s.noteRotation(sc.Text())
			}
			_ = cmd.Wait()
		}
		if !sleep(s.ctx, 2*time.Second) {
			return
		}
	}
}

func (s *android) Look() (*Frame, bool, error) {
	if s.Closed() {
		return nil, false, ErrClosed
	}
	settle := func() (*Frame, bool, error) {
		for {
			s.readRotation(s.ctx)
			f, settled, err := settleFrames(s.ctx, androidQuiet, settleMax, s.Capture)
			if err != nil || !settled || !s.readRotation(s.ctx) {
				return f, settled, err
			}
		}
	}
	f, settled, err := settle()
	// If next to nothing has come of an Act, more may be on its way.
	if before := s.before.Swap(nil); err == nil && settled && before != nil && f.nearly(before) {
		for late := time.Now().Add(androidLate); time.Now().Before(late); sleep(s.ctx, settlePoll) {
			now, err := s.Capture()
			if err != nil {
				return nil, false, err
			}
			if !now.Same(f) {
				f, settled, err = settle()
				if err != nil {
					return nil, false, err
				}
				if !f.nearly(before) {
					break
				}
			}
		}
	}
	// While one screen makes way for another, the picture can hold still with
	// no window in front, or with a new one there that has yet to draw.
	for deadline := time.Now().Add(settleMax); err == nil; {
		front := s.focus(s.ctx)
		s.mu.Lock()
		same := front != "" && front == s.lastFront
		if front != "" {
			s.lastFront = front
		}
		s.mu.Unlock()
		if same {
			break
		}
		if time.Now().After(deadline) {
			return f, false, nil
		}
		sleep(s.ctx, 400*time.Millisecond)
		f, settled, err = settle()
	}
	return f, settled, err
}

func (s *android) Zoom(f *Frame, r image.Rectangle) ([]byte, error) {
	if r.Empty() {
		return f.PNG(r)
	}
	full, err := s.capture(s.ctx, 0)
	if err != nil {
		return nil, err
	}
	return full.PNG(image.Rectangle{Min: r.Min.Mul(s.scale), Max: r.Max.Mul(s.scale)})
}

func (s *android) Elements() (string, error) {
	out, err := s.shell(s.ctx, "f=/data/local/tmp/tiramisu-ui.xml; uiautomator dump $f && cat $f; r=$?; rm -f $f; exit $r")
	if err != nil {
		return "", fmt.Errorf("read the screen's elements: %v\n%s", err, lastLines(out, 3))
	}
	return describeUI([]byte(out), s.scale)
}

func (s *android) Act(ctx context.Context, steps []Step) error {
	s.actMu.Lock()
	defer s.actMu.Unlock()
	ctx, end := turn(s.ctx, ctx)
	defer end()
	s.turn = ctx
	s.readRotation(ctx)
	if f, err := s.Capture(); err == nil {
		s.before.Store(f)
	}
	w, h := s.Size()
	check := func(st Step) error { return st.checkAndroid(w, h) }
	err := runSteps(s.turn, steps, check, s.do)
	sleep(s.turn, androidReact)
	return err
}

// Input is quicker than Act but less sure: the user sees what arrives.
func (s *android) Input(in Input) error {
	if err := in.check(s.Size()); err != nil {
		return err
	}
	s.actMu.Lock()
	defer s.actMu.Unlock()
	if s.Closed() {
		return ErrClosed
	}
	s.turn = s.ctx
	finger := func(down bool) error {
		s.finger = down
		s.fingerX, s.fingerY = in.X, in.Y
		return s.touch(s.ctx, in.X, in.Y, down)
	}
	switch in.Kind {
	case InputDown:
		if in.Button == "right" {
			return s.grpc.key(s.ctx, "GoBack")
		}
		return finger(true)
	case InputMove:
		if s.finger {
			return finger(true)
		}
		return nil
	case InputUp:
		if s.finger {
			return finger(false)
		}
		return nil
	case InputScroll:
		return errors.Join(s.scroll(in.X, in.Y, in.DY, true), s.scroll(in.X, in.Y, in.DX, false))
	case InputKey:
		if key, ok := emulatorKeys[strings.ToLower(in.Keys)]; ok {
			return s.grpc.key(s.ctx, key)
		}
		if strings.EqualFold(in.Keys, "power") {
			s.slept = true
		}
		return s.do(Step{Action: "key", Keys: in.Keys})
	case InputText:
		if strings.IndexFunc(in.Text, func(r rune) bool { return r < ' ' || r > '~' }) < 0 {
			return s.grpc.text(s.ctx, in.Text)
		}
		return s.paste(in.Text) // the emulator types nothing else
	case InputPaste:
		return s.paste(in.Text)
	}
	return errors.New("unknown input")
}

// emulatorKeys are the keys it takes without adb, which is slow.
var emulatorKeys = map[string]string{
	"escape": "GoBack", "back": "GoBack", "home": "GoHome", "return": "Enter", "backspace": "Backspace", "tab": "Tab", "delete": "Delete",
	"left": "ArrowLeft", "right": "ArrowRight", "up": "ArrowUp", "down": "ArrowDown", "end": "End",
}

func (s *android) LetGo() {
	s.actMu.Lock()
	defer s.actMu.Unlock()
	if s.Closed() {
		return
	}
	if s.finger {
		s.finger = false
		_ = s.touch(s.ctx, s.fingerX, s.fingerY, false)
	}
	if s.slept { // Claude would find a dark screen
		s.slept = false
		_, _ = s.shell(s.ctx, "input keyevent KEYCODE_WAKEUP; wm dismiss-keyguard")
	}
	if s.pasted {
		s.pasted = false
		_ = s.grpc.setClipboard(s.ctx, "")
	}
}

// touch puts a finger on a point of the stage, or lifts it.
func (s *android) touch(ctx context.Context, x, y int, down bool) error {
	x, y = s.rotation().panel(x, y, s.w, s.h)
	return s.grpc.touch(ctx, x*s.scale+s.scale/2, y*s.scale+s.scale/2, down)
}

// Phone tells the user interface that Escape is Back here, and Home is Home.
func (s *android) Phone() bool { return true }

func (s *android) do(st Step) error {
	count := max(st.Count, 1)
	switch st.Action {
	case "click":
		hold := max(time.Duration(st.MS)*time.Millisecond, 50*time.Millisecond)
		for i := 0; i < count; i++ {
			if err := s.swipe(st.X, st.Y, st.X, st.Y, hold, 0); err != nil {
				return err
			}
			sleep(s.turn, 80*time.Millisecond)
		}
		return nil
	case "drag":
		return s.swipe(st.X, st.Y, st.ToX, st.ToY, 300*time.Millisecond, 0)
	case "scroll":
		return errors.Join(s.scroll(st.X, st.Y, st.DY, true), s.scroll(st.X, st.Y, st.DX, false))
	case "type":
		return s.typeText(st.Text)
	case "key":
		cmd, err := androidKeyCommand(st.Keys)
		if err != nil {
			return err
		}
		return s.input(strings.TrimSuffix(strings.Repeat(cmd+" && ", count), " && "))
	}
	return fmt.Errorf("unknown action %q", st.Action)
}

func (s *android) input(cmd string) error {
	if out, err := s.shell(s.turn, cmd); err != nil {
		return fmt.Errorf("%v: %s", err, lastLines(out, 3))
	}
	return nil
}

// swipe moves a finger from one point to another, rests there and lifts it. The
// finger is lifted whatever goes wrong, or the device would think it still down.
func (s *android) swipe(x1, y1, x2, y2 int, took, rest time.Duration) (err error) {
	at := func(x, y int, down bool) error {
		return s.touch(context.WithoutCancel(s.turn), x, y, down)
	}
	if err := at(x1, y1, true); err != nil {
		return err
	}
	defer func() { err = errors.Join(err, at(x2, y2, false)) }()
	if x1 == x2 && y1 == y2 {
		sleep(s.turn, took)
		return nil
	}
	const hops = 20
	for i := 1; i <= hops; i++ {
		if !sleep(s.turn, took/hops) {
			return ErrClosed
		}
		if err := at(x1+(x2-x1)*i/hops, y1+(y2-y1)*i/hops, true); err != nil {
			return err
		}
	}
	sleep(s.turn, rest)
	return nil
}

// scroll drags the content by a number of notches, an eighth of the screen
// each. It rests before lifting the finger so that the content doesn't fly on.
func (s *android) scroll(x, y, notches int, vertical bool) error {
	size, h := s.Size()
	from := x
	if vertical {
		size, from = h, y
	}
	for left := notches * size / 8; left != 0; {
		// Keep off the edges, where a swipe means something to the system.
		lo, hi := size/10, size-size/10
		start := min(max(from, lo), hi)
		end := min(max(start-left, lo), hi)
		if max(start-end, end-start) < min(size/8, max(left, -left)) { // no room from here
			start = hi
			if left < 0 {
				start = lo
			}
			end = min(max(start-left, lo), hi)
		}
		x1, y1, x2, y2 := start, y, end, y
		if vertical {
			x1, y1, x2, y2 = x, start, x, end
		}
		if err := s.swipe(x1, y1, x2, y2, 250*time.Millisecond, 150*time.Millisecond); err != nil {
			return err
		}
		left -= start - end
	}
	return nil
}

// typeText enters text into the focused field. It is pasted: the on-screen
// keyboard drops and corrects keys sent to it, above all while it is starting.
// Short numbers are typed, as code fields with a box per digit expect.
func (s *android) typeText(text string) error {
	// The keyboard shows that a field tapped just before is ready. Some never
	// bring one up, so the wait is short.
	_, _ = s.shell(s.turn, "timeout 3 sh -c 'until dumpsys input_method | grep mInputShown=true >/dev/null; do sleep 0.2; done'")
	// Reading the screen's elements before the text has landed can cut it short.
	defer sleep(s.turn, typeLanding)
	for i, line := range strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n") {
		if i > 0 {
			if err := s.input("input keyevent KEYCODE_ENTER"); err != nil {
				return err
			}
		}
		if line == "" {
			continue
		}
		if len(line) <= maxDigits && strings.Trim(line, "0123456789") == "" {
			if err := s.input("input text " + line); err != nil {
				return err
			}
			continue
		}
		if err := s.paste(line); err != nil {
			return err
		}
		sleep(s.turn, clipboardSync) // before the next line replaces it
	}
	return nil
}

func (s *android) paste(text string) error {
	s.pasted = true
	if err := s.grpc.setClipboard(s.turn, text); err != nil {
		return err
	}
	sleep(s.turn, clipboardSync)
	return s.input("input keyevent KEYCODE_PASTE")
}

func (s *android) Logs(lines int) string {
	s.mu.Lock()
	logs := s.logs
	s.mu.Unlock()
	pkg, _, _ := strings.Cut(s.focus(s.ctx), "/")
	device, _ := s.shell(s.ctx, fmt.Sprintf(
		"p=$(pidof %s | cut -d' ' -f1); [ -n \"$p\" ] && logcat -d -v time -t %d --pid=$p; echo '--- last crashes'; logcat -b crash -d -v time -t 40",
		shellQuote(pkg), lines))
	return "--- command output\n" + logs.tail(lines) + "\n--- device log of " + pkg + "\n" + strings.TrimSpace(device)
}

func (s *android) NewLogs(lines int) string {
	s.mu.Lock()
	since, logs := s.crashSince, s.logs
	s.mu.Unlock()
	out := logs.takeNew(lines)
	if since == "" {
		return out
	}
	// The first line is the device's time before reading, for the next call.
	res, err := s.shell(s.ctx, "date +%s.%3N; logcat -b crash -d -v brief -T "+shellQuote(since))
	if err != nil {
		return out
	}
	now, crashes, _ := strings.Cut(res, "\n")
	s.mu.Lock()
	s.crashSince = strings.TrimSpace(now)
	s.mu.Unlock()
	var keep []string
	who := "an unknown process"
	for _, l := range strings.Split(strings.TrimSpace(crashes), "\n") {
		if l != "" && !strings.HasPrefix(l, "---------") {
			keep = append(keep, l)
		}
		// Often some app of the system's, not the one under test.
		if m := crashedRe.FindStringSubmatch(l); m != nil {
			who = m[1]
		}
	}
	if len(keep) > 0 {
		out = strings.TrimSpace(out + "\nCrash on the phone, in " + who + ":\n" + strings.Join(keep[:min(len(keep), 30)], "\n"))
	}
	return out
}

func (s *android) Status() string {
	if s.Closed() {
		return "The stage is closed."
	}
	s.mu.Lock()
	app := s.app
	s.mu.Unlock()
	var b strings.Builder
	w, h := s.Size()
	fmt.Fprintf(&b, "Android emulator %s (%s), %dx%d.", s.avd, s.serial, w, h)
	if s.keep {
		b.WriteString(" Changes to it are kept.\n")
	} else {
		b.WriteString(" Changes to it are thrown away when the stage closes.\n")
	}
	// A command that did its job isn't worth a mention: that it has ended reads
	// as if the app had.
	if app != nil && app.exited() {
		if !app.cmd.ProcessState.Success() {
			fmt.Fprintf(&b, "The start command failed (%s); see stage_logs.\n", app.ending())
		}
	} else if app != nil {
		b.WriteString("The start command is still running.\n")
	}
	fmt.Fprintf(&b, "In front: %s", cmp.Or(s.focus(s.ctx), "nothing yet, a screen is still opening"))
	return b.String()
}

func (s *android) Close() {
	s.closeOnce.Do(func() {
		go func() {
			defer close(s.done)
			s.mu.Lock()
			s.cancel()
			app := s.app
			s.mu.Unlock()
			if app != nil {
				app.stop()
			}
			if s.emu != nil {
				if s.keep && !s.emu.exited() {
					// It must get to write its disks.
					if out, err := s.shell(context.Background(), cmp.Or(s.restore, "true")+"; sync"); err != nil {
						s.emuLog.Write([]byte(out))
					}
					kill := exec.Command(s.sdk.adb(), "-s", s.serial, "emu", "kill")
					kill.Env = without(s.sdk.env(), markEnv)
					_ = kill.Run()
					s.emu.wait(30 * time.Second)
				}
				s.emu.stop()
			}
			if s.grpc != nil {
				s.grpc.close()
			}
			_ = os.RemoveAll(s.dir)
		}()
	})
	<-s.done
}

// --- host resources ---

var emuPorts struct {
	sync.Mutex
	taken map[int]bool
}

// freeEmulatorPort picks a console port (the next one up is adb's), from the
// top of the range so as to stay clear of emulators the user starts. release
// ends the reservation, once the emulator holds the port itself.
func freeEmulatorPort() (port int, release func(), err error) {
	emuPorts.Lock()
	defer emuPorts.Unlock()
	for p := 5584; p >= 5554; p -= 2 {
		if emuPorts.taken[p] || !portFree(p) || !portFree(p+1) {
			continue
		}
		if emuPorts.taken == nil {
			emuPorts.taken = map[int]bool{}
		}
		emuPorts.taken[p] = true
		return p, func() {
			emuPorts.Lock()
			delete(emuPorts.taken, p)
			emuPorts.Unlock()
		}, nil
	}
	return 0, nil, errors.New("too many emulators are running")
}

func portFree(p int) bool {
	l, err := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", p))
	if err != nil {
		return false
	}
	l.Close()
	return true
}

func freePort() (int, error) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return 0, err
	}
	defer l.Close()
	return l.Addr().(*net.TCPAddr).Port, nil
}

// availableMemory is in kB, or 0 if unknown.
func availableMemory() int {
	f, err := os.Open("/proc/meminfo")
	if err != nil {
		return 0
	}
	defer f.Close()
	for sc := bufio.NewScanner(f); sc.Scan(); {
		if v, ok := strings.CutPrefix(sc.Text(), "MemAvailable:"); ok {
			n, _ := strconv.Atoi(strings.TrimSuffix(strings.TrimSpace(v), " kB"))
			return n
		}
	}
	return 0
}
