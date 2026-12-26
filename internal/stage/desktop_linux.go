package stage

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"image"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
)

// desktop is a stage with a virtual X display and an app on it.
type desktop struct {
	command string
	w, h    int // to start with; Size tells what it is now

	dir     string // private directory holding the auth file
	auth    string
	display int
	screen  *screen
	server  *proc
	app     *proc
	service *proc // what a browser on the display is looking at, if ours
	logs    logBuffer

	ctx    context.Context
	cancel context.CancelFunc
	actMu  sync.Mutex // one batch of input at a time

	closeOnce sync.Once
	done      chan struct{}
}

func openDesktop(ctx context.Context, o Options) (*desktop, error) {
	s, err := newDesktop(o)
	if err != nil {
		return nil, err
	}
	if err = s.startDisplay(o); err == nil {
		err = s.startApp(o, &s.logs)
	}
	if err != nil {
		s.Close()
		return nil, err
	}
	s.awaitWindow(ctx, o.Timeout)
	return s, nil
}

// newDesktop prepares a stage that has nothing running yet.
func newDesktop(o Options) (*desktop, error) {
	if _, err := exec.LookPath("Xvfb"); err != nil {
		return nil, errors.New("Xvfb is not installed (Debian/Ubuntu: sudo apt install xvfb)")
	}
	dir, err := stageDir()
	if err != nil {
		return nil, err
	}
	s := &desktop{
		command: o.Command, w: o.Width, h: o.Height,
		dir: dir, auth: filepath.Join(dir, "Xauthority"), done: make(chan struct{}),
	}
	s.ctx, s.cancel = context.WithCancel(context.Background())
	return s, nil
}

func (s *desktop) startDisplay(o Options) error {
	cookie := make([]byte, 16)
	if _, err := rand.Read(cookie); err != nil {
		return err
	}
	if err := os.WriteFile(s.auth, xauthEntry(cookie), 0o600); err != nil {
		return err
	}
	var err error
	if s.display, err = s.startServer(); err != nil {
		return err
	}
	go func() { // the display is gone: end the app too
		<-s.server.done
		s.Close()
	}()
	if o.OnProcess != nil {
		o.OnProcess(s.server.pid())
	}
	if s.screen, err = dialScreen(s.display, hex.EncodeToString(cookie)); err != nil {
		return fmt.Errorf("connect to the virtual display: %w", err)
	}
	return s.screen.resize(s.w, s.h)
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
func (s *desktop) startServer() (display int, err error) {
	r, w, err := os.Pipe()
	if err != nil {
		return 0, err
	}
	defer r.Close()
	var stderr logBuffer
	cmd := exec.Command("Xvfb", "-displayfd", "3", "-auth", s.auth, "-nolisten", "tcp", "-noreset",
		"-screen", "0", fmt.Sprintf("%dx%dx24", maxWidth, maxHeight), "+extension", "GLX")
	cmd.Env = os.Environ()
	cmd.ExtraFiles = []*os.File{w}
	s.server, err = startProc(cmd, s.dir+"/display", &stderr, true)
	w.Close()
	if err != nil {
		return 0, fmt.Errorf("start Xvfb: %w", err)
	}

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

// startApp runs the command on the display. It gets files as descriptors 3 on.
func (s *desktop) startApp(o Options, out io.Writer, files ...*os.File) error {
	argv := []string{"/bin/sh", "-c", o.Command}
	// On the user's own bus, a single-instance app would hand over to the copy
	// already open on their desktop instead of starting here.
	if p, err := exec.LookPath("dbus-run-session"); err == nil {
		argv = append([]string{p, "--"}, argv...)
	}
	cmd := exec.Command(argv[0], argv[1:]...)
	cmd.Dir = o.WorkDir
	cmd.Env = stageEnv(o.Env, s.display, s.auth)
	cmd.ExtraFiles = files
	var err error
	if s.app, err = startProc(cmd, s.dir+"/app", out, false); err != nil {
		return fmt.Errorf("start the app: %w", err)
	}
	if o.OnProcess != nil {
		o.OnProcess(s.app.pid())
	}
	return nil
}

func (s *desktop) awaitWindow(ctx context.Context, limit time.Duration) {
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
		if s.app.exited() {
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

func (s *desktop) Title() string         { return s.command }
func (s *desktop) Size() (w, h int)      { return s.screen.size() }
func (s *desktop) Done() <-chan struct{} { return s.done }
func (s *desktop) Closed() bool          { return s.ctx.Err() != nil }

func (s *desktop) Capture() (*Frame, error) {
	if s.Closed() {
		return nil, ErrClosed
	}
	return s.screen.capture()
}

func (s *desktop) Look() (f *Frame, settled bool, err error) {
	if s.Closed() {
		return nil, false, ErrClosed
	}
	return settleFrames(s.ctx, settleQuiet, settleMax, s.screen.capture)
}

func (s *desktop) Zoom(f *Frame, r image.Rectangle) ([]byte, error) { return f.PNG(r) }

func (s *desktop) Elements() (string, error) {
	return "", errors.New("elements are only available for web pages and Android; use the screenshot")
}

func (s *desktop) Act(ctx context.Context, steps []Step) error {
	s.actMu.Lock()
	defer s.actMu.Unlock()
	ctx, end := turn(s.ctx, ctx)
	defer end()
	return runSteps(ctx, steps, s.checker(), func(st Step) error {
		if st.Action == "resize" {
			return s.resize(st.Width, st.Height)
		}
		return s.screen.do(st, ctx.Done())
	})
}

// checker returns a check for the steps of one Act, in order: those after a
// resize are for the new size.
func (s *desktop) checker() func(Step) error {
	w, h := s.Size()
	return func(st Step) error {
		if st.Action != "resize" {
			return st.check(w, h)
		}
		newW, newH := st.Width, st.Height
		if newH == 0 {
			newH = h
		}
		if newW == 0 {
			newW = w
		}
		if err := checkSize(newW, newH); err != nil {
			return err
		}
		w, h = newW, newH
		return nil
	}
}

// resize is called with actMu held. 0 leaves a side as it is.
func (s *desktop) resize(w, h int) error {
	oldW, oldH := s.Size()
	if w == 0 {
		w = oldW
	}
	if h == 0 {
		h = oldH
	}
	return s.screen.resize(w, h)
}

// Resize gives the stage another size for the user, while everything on it
// keeps running.
func (s *desktop) Resize(w, h int) error {
	if err := checkSize(w, h); err != nil {
		return err
	}
	s.actMu.Lock()
	defer s.actMu.Unlock()
	if s.Closed() {
		return ErrClosed
	}
	return s.resize(w, h)
}

func (s *desktop) Input(in Input) error {
	s.actMu.Lock()
	defer s.actMu.Unlock()
	if s.Closed() {
		return ErrClosed
	}
	if err := in.check(s.Size()); err != nil {
		return err
	}
	return s.screen.input(in)
}

func (s *desktop) LetGo() {
	s.actMu.Lock()
	defer s.actMu.Unlock()
	if !s.Closed() {
		_ = s.screen.letGo()
		s.screen.clearClipboard()
	}
}

func (s *desktop) Logs(lines int) string { return s.logs.tail(lines) }

func (s *desktop) NewLogs(lines int) string { return s.logs.takeNew(lines) }

func (s *desktop) Status() string {
	var b strings.Builder
	if s.app.exited() {
		fmt.Fprintf(&b, "The command has ended (%s).\n", s.app.ending())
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

// Blank reports whether there is nothing to see, as when the app crashed.
func (s *desktop) Blank() bool { return len(s.screen.windows()) == 0 }

func (s *desktop) Close() {
	s.closeOnce.Do(func() {
		go func() {
			defer close(s.done)
			s.cancel()
			var stops sync.WaitGroup
			for _, p := range []*proc{s.app, s.service} {
				if p != nil {
					stops.Add(1)
					go func() {
						defer stops.Done()
						p.stop()
					}()
				}
			}
			stops.Wait()
			if s.screen != nil {
				s.screen.conn.Close()
			}
			if s.server != nil {
				s.server.stop()
			}
			_ = os.RemoveAll(s.dir)
		}()
	})
	<-s.done
}
