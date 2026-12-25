package stage

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

// Stage is a running virtual display and the app on it.
type Stage struct {
	Command string
	Width   int
	Height  int

	dir    string // private directory holding the auth file
	auth   string
	screen *screen
	server *exec.Cmd
	srvEnd chan struct{} // closed when the X server has exited
	app    *exec.Cmd
	logs   logBuffer

	ctx    context.Context
	cancel context.CancelFunc
	actMu  sync.Mutex // one batch of input at a time

	mu      sync.Mutex
	exited  bool
	exitMsg string

	closeOnce sync.Once
	done      chan struct{}
}

// Open starts a display and the app on it, and waits for the app's first
// window. An app that is slow or has already exited is not an error: the stage
// is returned and Status tells.
func Open(ctx context.Context, o Options) (*Stage, error) {
	if err := o.normalize(); err != nil {
		return nil, err
	}
	if _, err := exec.LookPath("Xvfb"); err != nil {
		return nil, errors.New("Xvfb is not installed (Debian/Ubuntu: sudo apt install xvfb)")
	}
	dir, err := os.MkdirTemp(os.Getenv("XDG_RUNTIME_DIR"), "tiramisu-stage-")
	if err != nil {
		if dir, err = os.MkdirTemp("", "tiramisu-stage-"); err != nil {
			return nil, err
		}
	}
	s := &Stage{
		Command: o.Command, Width: o.Width, Height: o.Height,
		dir: dir, auth: filepath.Join(dir, "Xauthority"),
		srvEnd: make(chan struct{}), done: make(chan struct{}),
	}
	s.ctx, s.cancel = context.WithCancel(context.Background())
	if err := s.start(o); err != nil {
		s.Close()
		return nil, err
	}
	go func() { // the display is gone: end the app too
		<-s.srvEnd
		s.Close()
	}()
	s.awaitWindow(ctx, o.Timeout)
	return s, nil
}

func (s *Stage) start(o Options) error {
	cookie := make([]byte, 16)
	if _, err := rand.Read(cookie); err != nil {
		return err
	}
	if err := os.WriteFile(s.auth, xauthEntry(cookie), 0o600); err != nil {
		return err
	}
	display, err := s.startServer()
	if err != nil {
		return err
	}
	if o.OnProcess != nil {
		o.OnProcess(s.server.Process.Pid)
	}
	if s.screen, err = dialScreen(display, hex.EncodeToString(cookie)); err != nil {
		return fmt.Errorf("connect to the virtual display: %w", err)
	}
	if err := s.startApp(o, display); err != nil {
		return err
	}
	if o.OnProcess != nil {
		o.OnProcess(s.app.Process.Pid)
	}
	return nil
}

// xauthEntry is an Xauthority record matching any host and display number: the
// number isn't known until the server has picked one.
func xauthEntry(cookie []byte) []byte {
	var b bytes.Buffer
	field := func(p []byte) {
		_ = binary.Write(&b, binary.BigEndian, uint16(len(p)))
		b.Write(p)
	}
	_ = binary.Write(&b, binary.BigEndian, uint16(0xffff)) // FamilyWild
	field(nil)
	field(nil)
	field([]byte("MIT-MAGIC-COOKIE-1"))
	field(cookie)
	return b.Bytes()
}

// startServer runs Xvfb on a display number of its own choosing.
func (s *Stage) startServer() (display int, err error) {
	r, w, err := os.Pipe()
	if err != nil {
		return 0, err
	}
	defer r.Close()
	var stderr logBuffer
	cmd := exec.Command("Xvfb", "-displayfd", "3", "-auth", s.auth, "-nolisten", "tcp", "-noreset",
		"-screen", "0", fmt.Sprintf("%dx%dx24", s.Width, s.Height), "+extension", "GLX")
	cmd.ExtraFiles = []*os.File{w}
	cmd.Stderr = &stderr
	// When Tiramisu itself runs on a stage, that stage must not find this
	// server by its mark (see processes) and end it before the app on it.
	for _, kv := range os.Environ() {
		if !strings.HasPrefix(kv, "XAUTHORITY=") {
			cmd.Env = append(cmd.Env, kv)
		}
	}
	// If Tiramisu dies without cleaning up, the server goes too, and the app
	// with it. The kernel ties that to the thread that started the process, so
	// the goroutine keeps its thread until the server is gone.
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true, Pdeathsig: syscall.SIGTERM}
	started := make(chan error, 1)
	go func() {
		runtime.LockOSThread()
		defer runtime.UnlockOSThread()
		err := cmd.Start()
		started <- err
		if err == nil {
			_ = cmd.Wait()
		}
		close(s.srvEnd)
	}()
	err = <-started
	w.Close()
	if err != nil {
		return 0, fmt.Errorf("start Xvfb: %w", err)
	}
	s.server = cmd

	_ = r.SetReadDeadline(time.Now().Add(10 * time.Second))
	line := make([]byte, 0, 8)
	buf := make([]byte, 8)
	for !bytes.Contains(line, []byte("\n")) {
		n, err := r.Read(buf)
		line = append(line, buf[:n]...)
		if err != nil {
			return 0, fmt.Errorf("Xvfb did not start: %v\n%s", err, stderr.tail(10))
		}
	}
	return strconv.Atoi(strings.TrimSpace(string(line)))
}

// stageEnv is base with the display variables pointing at the stage.
func stageEnv(base []string, display int, auth string) []string {
	drop := map[string]bool{
		"DISPLAY": true, "XAUTHORITY": true, "WAYLAND_DISPLAY": true, "WAYLAND_SOCKET": true,
		"DESKTOP_STARTUP_ID": true, "XDG_ACTIVATION_TOKEN": true, "XDG_SESSION_TYPE": true,
		"GDK_BACKEND": true, "QT_QPA_PLATFORM": true, "SDL_VIDEODRIVER": true,
		"ELECTRON_OZONE_PLATFORM_HINT": true, "LIBGL_ALWAYS_SOFTWARE": true,
		SockEnv: true, OwnerEnv: true,
	}
	var env []string
	for _, kv := range base {
		if name, _, _ := strings.Cut(kv, "="); !drop[name] {
			env = append(env, kv)
		}
	}
	return append(env,
		fmt.Sprintf("DISPLAY=:%d", display), "XAUTHORITY="+auth,
		"XDG_SESSION_TYPE=x11", "GDK_BACKEND=x11", "QT_QPA_PLATFORM=xcb", "SDL_VIDEODRIVER=x11",
		"ELECTRON_OZONE_PLATFORM_HINT=x11", "LIBGL_ALWAYS_SOFTWARE=1")
}

func (s *Stage) startApp(o Options, display int) error {
	argv := []string{"/bin/sh", "-c", o.Command}
	// On the user's own bus, a single-instance app would hand over to the copy
	// already open on their desktop instead of starting here.
	if p, err := exec.LookPath("dbus-run-session"); err == nil {
		argv = append([]string{p, "--"}, argv...)
	}
	// The pipe is ours rather than exec's, so that Wait returns when the app
	// exits even if something it started still holds the output open.
	r, w, err := os.Pipe()
	if err != nil {
		return err
	}
	cmd := exec.Command(argv[0], argv[1:]...)
	cmd.Dir = o.WorkDir
	base := o.Env
	if base == nil {
		base = os.Environ()
	}
	cmd.Env = stageEnv(base, display, s.auth)
	cmd.Stdout, cmd.Stderr = w, w
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	err = cmd.Start()
	w.Close()
	if err != nil {
		r.Close()
		return fmt.Errorf("start the app: %w", err)
	}
	s.app = cmd
	go func() {
		defer r.Close()
		_, _ = io.Copy(&s.logs, r)
	}()
	go func() {
		_ = cmd.Wait()
		s.mu.Lock()
		s.exited, s.exitMsg = true, cmd.ProcessState.String()
		s.mu.Unlock()
	}()
	return nil
}

func (s *Stage) awaitWindow(ctx context.Context, limit time.Duration) {
	ctx, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	tick := time.NewTicker(50 * time.Millisecond)
	defer tick.Stop()
	drawBy := time.Time{} // set once there is a window
	for {
		if len(s.screen.windows()) > 0 {
			// Give it a moment to draw: until then it is black.
			if drawBy.IsZero() {
				drawBy = time.Now().Add(drawMax)
			}
			f, err := s.screen.capture()
			if err != nil || !f.black() || time.Now().After(drawBy) {
				return
			}
		}
		if exited, _ := s.appExit(); exited {
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-s.done:
			return
		case <-tick.C:
		}
	}
}

func (s *Stage) appExit() (bool, string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.exited, s.exitMsg
}

// Done is closed once the stage is gone and everything on it has ended.
func (s *Stage) Done() <-chan struct{} { return s.done }

// Closed reports whether the stage is closed or closing.
func (s *Stage) Closed() bool { return s.ctx.Err() != nil }

// Capture takes a picture of the screen as it is now.
func (s *Stage) Capture() (*Frame, error) {
	if s.Closed() {
		return nil, ErrClosed
	}
	return s.screen.capture()
}

// Look waits for the picture to hold still, up to a limit, and returns it.
func (s *Stage) Look() (f *Frame, settled bool, err error) {
	if s.Closed() {
		return nil, false, ErrClosed
	}
	return settleFrames(s.ctx, settleMax, s.screen.capture)
}

// Act performs the steps in order. Nothing runs unless every step is valid.
func (s *Stage) Act(steps []Step) error {
	if len(steps) == 0 || len(steps) > maxSteps {
		return fmt.Errorf("give between 1 and %d steps", maxSteps)
	}
	for i, st := range steps {
		if err := st.check(s.Width, s.Height); err != nil {
			return fmt.Errorf("step %d: %w (nothing was done)", i+1, err)
		}
	}
	s.actMu.Lock()
	defer s.actMu.Unlock()
	for i, st := range steps {
		if s.Closed() {
			return ErrClosed
		}
		pause := stepGap
		if st.Action == "wait" {
			pause = time.Duration(st.MS) * time.Millisecond
		} else if err := s.screen.do(st); err != nil {
			return fmt.Errorf("step %d: %w", i+1, err)
		}
		select {
		case <-time.After(pause):
		case <-s.ctx.Done():
			return ErrClosed
		}
	}
	return nil
}

// Logs returns the last lines the app printed.
func (s *Stage) Logs(lines int) string { return s.logs.tail(lines) }

// NewLogs returns the end of what the app printed since the last call.
func (s *Stage) NewLogs(lines int) string { return s.logs.takeNew(lines) }

// Status describes the app and its windows in a few lines.
func (s *Stage) Status() string {
	var b strings.Builder
	if exited, how := s.appExit(); exited {
		fmt.Fprintf(&b, "The command has ended (%s).\n", how)
	} else {
		b.WriteString("The app is running.\n")
	}
	if s.Closed() {
		return "The stage is closed."
	}
	ws := s.screen.windows()
	if len(ws) == 0 {
		b.WriteString("No window is open.")
		return b.String()
	}
	b.WriteString("Windows, topmost first:")
	for _, w := range ws {
		fmt.Fprintf(&b, "\n- %q %dx%d at (%d,%d)", w.title, w.w, w.h, w.x, w.y)
	}
	return b.String()
}

// Close ends the app and the display. It returns when both are gone.
func (s *Stage) Close() {
	s.closeOnce.Do(func() {
		go func() {
			defer close(s.done)
			s.cancel()
			s.stopApp()
			if s.screen != nil {
				s.screen.conn.Close()
			}
			if s.server != nil {
				_ = s.server.Process.Signal(syscall.SIGTERM)
				select {
				case <-s.srvEnd:
				case <-time.After(2 * time.Second):
					_ = s.server.Process.Kill()
					<-s.srvEnd
				}
			}
			_ = os.RemoveAll(s.dir)
		}()
	})
	<-s.done
}

// stopApp ends everything the app started: politely first, then by force.
func (s *Stage) stopApp() {
	if s.app == nil {
		return
	}
	for _, sig := range []syscall.Signal{syscall.SIGTERM, syscall.SIGKILL} {
		// Once each: many programs take a second SIGTERM as "quit now", and
		// would skip the cleanup the first one started.
		sent := map[int]bool{}
		if sig == syscall.SIGKILL {
			_ = syscall.Kill(-s.app.Process.Pid, sig)
		}
		for deadline := time.Now().Add(3 * time.Second); time.Now().Before(deadline); {
			pids := s.processes()
			exited, _ := s.appExit()
			if len(pids) == 0 && exited {
				return
			}
			for _, pid := range pids {
				if !sent[pid] {
					sent[pid] = true
					_ = syscall.Kill(pid, sig)
				}
			}
			time.Sleep(50 * time.Millisecond)
		}
	}
}

// processes finds everything running on the stage, however it detached itself,
// by the auth file in its environment: its path is unique to this stage.
func (s *Stage) processes() []int {
	entries, err := os.ReadDir("/proc")
	if err != nil {
		return nil
	}
	mark := []byte("XAUTHORITY=" + s.auth + "\x00")
	var pids []int
	for _, e := range entries {
		pid, err := strconv.Atoi(e.Name())
		if err != nil {
			continue
		}
		if env, err := os.ReadFile("/proc/" + e.Name() + "/environ"); err == nil && bytes.Contains(env, mark) {
			pids = append(pids, pid)
		}
	}
	return pids
}
