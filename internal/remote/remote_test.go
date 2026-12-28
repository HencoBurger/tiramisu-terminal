package remote

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"tiramisu/internal/app"
)

// fakeHost has terminals that are started on request.
type fakeHost struct {
	a  *app.App
	mu sync.Mutex
	st State
}

func (h *fakeHost) State() State { h.mu.Lock(); defer h.mu.Unlock(); return h.st }
func (h *fakeHost) Seen(string)  {}

func (h *fakeHost) OpenTerminal(tab string) (bool, error) {
	if tab == "gone" {
		return false, errors.New("no such tab")
	}
	err := h.a.TerminalStartCmd(tab, 80, 24, "", []string{"sh", "-c", "stty -echo; echo ready; exec sh"}, nil)
	return err == nil, nil
}

func (h *fakeHost) CreateSession(name, dir string) (string, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.st.Sessions = append(h.st.Sessions, Session{ID: "new", Name: name + "@" + dir, Tabs: []Tab{}})
	return "new", nil
}
func (h *fakeHost) NewTab(_, typ string) (string, error) { return "added " + typ, nil }

// Open echoes what it gets.
func (h *fakeHost) Open(tab string) (func(*Channel), error) {
	if tab == "gone" {
		return nil, errors.New("no such tab")
	}
	return func(c *Channel) {
		for {
			kind, data, err := c.Receive()
			if err != nil || c.Send(kind, data) != nil {
				return
			}
		}
	}, nil
}

type pairOf struct {
	host   *fakeHost
	server *Server
	home   *Store // of the main computer
	laptop *Store
	proxy  *proxy
}

// proxy stands between the two, to break the connection.
type proxy struct {
	addr string
	to   string
	mu   sync.Mutex
	cut  bool
	open []net.Conn
}

func newProxy(t *testing.T, to string) *proxy {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { l.Close() })
	p := &proxy{addr: l.Addr().String(), to: to}
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			p.mu.Lock()
			d, err := net.Dial("tcp", p.to)
			if err != nil || p.cut {
				c.Close()
			} else {
				p.open = append(p.open, c, d)
				go join(c, d)
			}
			p.mu.Unlock()
		}
	}()
	return p
}

func (p *proxy) setCut(cut bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.cut = cut
	if cut {
		for _, c := range p.open {
			c.Close()
		}
		p.open = nil
	}
}

func setup(t *testing.T) *pairOf {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	a := app.NewApp()
	h := &fakeHost{a: a, st: State{Sessions: []Session{{ID: "s", Name: "api", Tabs: []Tab{{ID: "t", Type: "terminal"}}}}}}
	x := &pairOf{host: h, home: NewStore(t.TempDir()), laptop: NewStore(t.TempDir())}
	x.server = NewServer(a, h, x.home, func() {})
	if err := x.server.Start(func() string { return "127.0.0.1:0" }); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		x.server.Stop()
		app.Shutdown(a)
	})
	eventually(t, "listening", func() bool { a, _ := x.server.Status(); return a != "" })
	addr, _ := x.server.Status()
	x.proxy = newProxy(t, addr)
	return x
}

func eventually(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for end := time.Now().Add(10 * time.Second); time.Now().Before(end); time.Sleep(10 * time.Millisecond) {
		if ok() {
			return
		}
	}
	t.Fatalf("timed out: %s", what)
}

func (x *pairOf) pair(t *testing.T) Computer {
	t.Helper()
	code, err := x.server.PairingCode()
	if err != nil {
		t.Fatal(err)
	}
	c, err := Pair(context.Background(), x.laptop, x.proxy.addr, strings.ToLower(code))
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func (x *pairOf) link(t *testing.T, c Computer) *Link {
	t.Helper()
	l := NewLink(x.laptop, c, func() {})
	t.Cleanup(l.Close)
	eventually(t, "connected", func() bool { _, on, _ := l.State(); return on })
	return l
}

// screen collects what a Terminal shows.
type screen struct {
	mu        sync.Mutex
	text      string
	resets    int
	mine      bool
	cols      int
	connected bool
	ended     bool
	problem   string
}

func (s *screen) sink() TermSink {
	return TermSink{
		Output: func(b []byte, reset bool) {
			s.mu.Lock()
			defer s.mu.Unlock()
			if reset {
				s.text = ""
				s.resets++
			}
			s.text += string(b)
		},
		Sized: func(cols, _ int, mine bool) { s.mu.Lock(); s.cols, s.mine = cols, mine; s.mu.Unlock() },
		Status: func(on, ended bool, why string) {
			s.mu.Lock()
			s.connected, s.ended, s.problem = on, ended, why
			s.mu.Unlock()
		},
	}
}

func (s *screen) is(f func(*screen) bool) func() bool {
	return func() bool { s.mu.Lock(); defer s.mu.Unlock(); return f(s) }
}
func (s *screen) has(text string) func() bool {
	return s.is(func(s *screen) bool { return strings.Contains(s.text, text) })
}

func TestPairing(t *testing.T) {
	x := setup(t)
	ctx := context.Background()
	code, _ := x.server.PairingCode()
	wrong := func(code string, i int) string {
		b := []byte(strings.ReplaceAll(code, "-", ""))
		if b[i] == 'A' {
			b[i] = 'B'
		} else {
			b[i] = 'A'
		}
		return string(b)
	}
	if _, err := Pair(ctx, x.laptop, x.proxy.addr, wrong(code, 0)); err == nil || !strings.Contains(err.Error(), "another computer") {
		t.Errorf("a code of another computer: %v", err)
	}
	// Using it up by guessing.
	for i := 0; i < pairTries; i++ {
		if _, err := Pair(ctx, x.laptop, x.proxy.addr, wrong(code, keyCodeLen+i)); err == nil {
			t.Fatal("a wrong code was accepted")
		}
	}
	if _, err := Pair(ctx, x.laptop, x.proxy.addr, code); err == nil {
		t.Error("the code still works after too many tries")
	}
	c := x.pair(t)
	if conf, _ := x.home.Load(); len(conf.Devices) != 1 {
		t.Errorf("devices: %+v", conf.Devices)
	}
	// Each code works once.
	code, _ = x.server.PairingCode()
	if _, err := Pair(ctx, NewStore(t.TempDir()), x.proxy.addr, code); err != nil {
		t.Fatal(err)
	}
	if _, err := Pair(ctx, NewStore(t.TempDir()), x.proxy.addr, code); err == nil {
		t.Error("the code worked twice")
	}
	x.link(t, c)
	for _, s := range []*Store{x.home, x.laptop} {
		for _, name := range []string{"remote.json", "remote-key.pem"} {
			if info, err := os.Stat(filepath.Join(s.dir, name)); err != nil || info.Mode().Perm() != 0o600 {
				t.Errorf("%s: %v %v", name, info, err)
			}
		}
	}
}

func TestStrangersStayOut(t *testing.T) {
	x := setup(t)
	c := x.pair(t)
	for _, op := range []string{"watch", "attach", "dial", "create", "newtab", "folders", "seen"} {
		_, _, _, err := dial(context.Background(), NewStore(t.TempDir()), c.Addr, func(string) bool { return true }, request{Op: op, Tab: "t", Port: 1})
		if !IsFinal(err) || !strings.Contains(err.Error(), "paired") {
			t.Errorf("%s by a stranger: %v", op, err)
		}
	}
	// And a laptop doesn't talk to a computer with another key.
	c.Key = strings.Repeat("A", len(c.Key))
	l := NewLink(x.laptop, c, func() {})
	defer l.Close()
	eventually(t, "wrong key", func() bool { _, on, why := l.State(); return !on && strings.Contains(why, "Another computer") })
}

func TestTerminalSurvivesALostConnection(t *testing.T) {
	x := setup(t)
	l := x.link(t, x.pair(t))
	s := &screen{}
	term := l.Attach("t", s.sink())
	term.Start(100, 30)
	eventually(t, "output", s.has("ready"))
	// It was started for this view, so its size is this view's.
	eventually(t, "control", s.is(func(s *screen) bool { return s.mine && s.cols == 100 }))
	term.Input([]byte("echo uno; (sleep 1; echo wor''ked) &\n"))
	eventually(t, "uno", s.has("uno"))

	x.proxy.setCut(true)
	eventually(t, "noticed", s.is(func(s *screen) bool { return !s.connected && !s.ended }))
	term.Input([]byte("echo bli''nd\n"))
	time.Sleep(1200 * time.Millisecond)
	x.proxy.setCut(false)
	eventually(t, "caught up", s.has("worked"))
	if _, _, mine, _ := x.host.a.TerminalSize("t"); mine {
		t.Error("it lost control while it was away")
	}
	term.Input([]byte("echo tw''o\n"))
	eventually(t, "two", s.has("two"))
	s.mu.Lock()
	if strings.Count(s.text, "uno") != 1 || strings.Contains(s.text, "blind") || s.resets != 1 {
		t.Errorf("resets=%d %q", s.resets, s.text)
	}
	s.mu.Unlock()

	// Closing the view leaves the shell running and gives control back.
	term.Close()
	eventually(t, "control back", func() bool { _, _, mine, ok := x.host.a.TerminalSize("t"); return ok && mine })
	again := &screen{}
	l.Attach("t", again.sink()).Start(90, 20)
	eventually(t, "replay", again.has("two"))
	if again.is(func(s *screen) bool { return s.mine })() {
		t.Error("looking took control")
	}
	_ = x.host.a.TerminalStop("t")
	eventually(t, "end", again.is(func(s *screen) bool { return s.ended }))
	gone := &screen{}
	l.Attach("gone", gone.sink()).Start(80, 24)
	eventually(t, "refusal", gone.is(func(s *screen) bool { return s.ended && s.problem == "no such tab" }))
}

func TestRevokeAndDisconnect(t *testing.T) {
	x := setup(t)
	c := x.pair(t)
	l := x.link(t, c)
	s := &screen{}
	l.Attach("t", s.sink()).Start(80, 24)
	eventually(t, "output", s.has("ready"))
	devices, _ := x.home.Load()
	key := devices.Devices[0].Key
	if on := x.server.Connected(); len(on) != 1 || on[0].Blocked {
		t.Fatalf("connected: %+v", on)
	}
	x.server.Disconnect(key)
	eventually(t, "out", s.is(func(s *screen) bool { return s.ended && strings.Contains(s.problem, "Disconnected") }))
	x.server.Allow(key)
	if _, err := l.Folders(""); err != nil {
		t.Errorf("let back in: %v", err)
	}
	if err := x.server.Revoke(key); err != nil {
		t.Fatal(err)
	}
	if _, err := l.Folders(""); err == nil || !strings.Contains(err.Error(), "paired") {
		t.Errorf("revoked: %v", err)
	}
	if x.host.a.TerminalOutput("t") == nil {
		t.Error("the shell ended with the connection")
	}
}

// One viewer that doesn't read must hold up neither the terminal nor others.
func TestSlowViewer(t *testing.T) {
	x := setup(t)
	l := x.link(t, x.pair(t))
	stuck := make(chan struct{})
	slow := &screen{}
	sink := slow.sink()
	output := sink.Output
	sink.Output = func(b []byte, reset bool) { <-stuck; output(b, reset) }
	l.Attach("t", sink).Start(80, 24)
	fast := &screen{}
	term := l.Attach("t", fast.sink())
	eventually(t, "started", func() bool { return x.host.a.TerminalOutput("t") != nil })
	term.Start(80, 24)
	eventually(t, "ready", fast.has("ready"))
	term.Input([]byte("head -c 12000000 /dev/zero | tr '\\0' x; echo do''ne\n"))
	eventually(t, "done", fast.has("done"))
	close(stuck)
	eventually(t, "the slow one", slow.has("done"))
	if slow.resets < 2 {
		t.Error("the slow one was sent everything")
	}
}

func TestForward(t *testing.T) {
	x := setup(t)
	l := x.link(t, x.pair(t))
	site := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		fmt.Fprintf(w, "%s %d", r.URL.Path, len(b))
	}))
	defer site.Close()
	port := site.Listener.Addr().(*net.TCPAddr).Port
	if err := l.Forward(port); err != nil {
		t.Fatal(err)
	}
	f := l.Forwards()[0]
	if f.Local == port || f.Local == 0 { // both are this computer, so the port is taken
		t.Fatalf("%+v", f)
	}
	var wg sync.WaitGroup
	for i := 0; i < 5; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			resp, err := http.Post("http://127.0.0.1:"+strconv.Itoa(f.Local)+"/p", "text/plain", strings.NewReader(strings.Repeat("x", 300_000)))
			if err != nil {
				t.Error(err)
				return
			}
			defer resp.Body.Close()
			if b, _ := io.ReadAll(resp.Body); string(b) != "/p 300000" {
				t.Errorf("got %q", b)
			}
		}()
	}
	wg.Wait()
	// Remembered, and gone once removed.
	conf, _ := x.laptop.Load()
	if len(conf.Computers) != 1 || len(conf.Computers[0].Forwards) != 1 {
		t.Fatalf("%+v", conf)
	}
	again := NewLink(x.laptop, conf.Computers[0], func() {})
	defer again.Close()
	if len(again.Forwards()) != 1 {
		t.Error("not restored")
	}
	_ = l.Unforward(port)
	if _, err := net.Dial("tcp", "127.0.0.1:"+strconv.Itoa(f.Local)); err == nil {
		t.Error("still listening")
	}
}

func TestCreateAndFolders(t *testing.T) {
	x := setup(t)
	l := x.link(t, x.pair(t))
	home, _ := os.UserHomeDir()
	for _, d := range []string{"code/b", "code/A", "code/.hidden"} {
		_ = os.MkdirAll(filepath.Join(home, d), 0o755)
	}
	_ = os.WriteFile(filepath.Join(home, "code/file"), nil, 0o644)
	f, err := l.Folders("~/code")
	if err != nil || f.Path != filepath.Join(home, "code") || f.Parent != home || strings.Join(f.Names, " ") != "A b" {
		t.Errorf("%+v %v", f, err)
	}
	if _, err := l.CreateSession("web", "~/nope"); err == nil {
		t.Error("made a session in a folder that doesn't exist")
	}
	if id, err := l.CreateSession("web", "~/code/b"); err != nil || id != "new" {
		t.Fatal(id, err)
	}
	eventually(t, "listed", func() bool {
		st, _, _ := l.State()
		return len(st.Sessions) == 2 && st.Sessions[1].Name == "web@"+filepath.Join(home, "code/b")
	})
}

// A channel to a tab comes back after a lost connection, and gives up when it is
// refused.
func TestChannel(t *testing.T) {
	x := setup(t)
	l := x.link(t, x.pair(t))
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	news := make(chan string, 100)
	status := func(connected, ended bool, problem string) {
		if ended {
			news <- "ended: " + problem
		}
	}
	big := bytes.Repeat([]byte("0123456789"), 1<<19) // more than a terminal's frame may have
	go l.Follow(ctx, "x", status, func(c *Channel) {
		_ = c.Send('b', big)
		if kind, data, err := c.Receive(); err == nil && kind == 'b' && bytes.Equal(data, big) {
			news <- "echo"
		}
		_, _, _ = c.Receive() // until it ends
	})
	expect := func(want string) {
		t.Helper()
		select {
		case got := <-news:
			if got != want {
				t.Fatalf("got %q, want %q", got, want)
			}
		case <-time.After(8 * time.Second):
			t.Fatalf("timed out waiting for %q", want)
		}
	}
	expect("echo")
	x.proxy.setCut(true)
	x.proxy.setCut(false)
	expect("echo")
	go l.Follow(ctx, "gone", status, func(*Channel) {})
	expect("ended: no such tab")
}
