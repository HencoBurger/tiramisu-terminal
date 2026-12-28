package remote

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/subtle"
	"crypto/tls"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"tiramisu/internal/app"
)

// Host is the window whose sessions a Server shares. Its methods are called
// from any goroutine.
type Host interface {
	State() State
	// OpenTerminal starts a terminal tab, and its session, if it isn't running.
	OpenTerminal(tab string) (started bool, err error)
	// CreateSession makes a session with one terminal, without showing it.
	CreateSession(name, dir string) (id string, err error)
	// NewTab adds a tab to a session: a "terminal" or an "ide".
	NewTab(session, typ string) (tab string, err error)
	// Open prepares a tab that isn't a terminal, starting it if need be. serve
	// then talks to the viewer until the channel is closed.
	Open(tab string) (serve func(*Channel), err error)
	// Seen tells that the user has looked at a tab.
	Seen(tab string)
}

const (
	pairFor      = 5 * time.Minute
	pairTries    = 5
	keyCodeLen   = 12 // of the pairing code: 60 bits of the server's key…
	secretLen    = 8  // …and a secret of 40
	graceControl = 2 * time.Minute
	maxStrangers = 16
)

// Connected is a device that is connected now, or that was disconnected by the
// user and is kept out until they allow it again.
type Connected struct {
	Device
	Blocked bool
}

// Server gives paired devices access to this computer.
type Server struct {
	app      *app.App
	host     Host
	store    *Store
	onChange func()

	mu       sync.Mutex
	cert     tls.Certificate
	listener net.Listener
	addr     string // where it listens; "" while it doesn't
	problem  string
	stop     context.CancelFunc
	conns    map[net.Conn]string // by connection: the device's key
	blocked  map[string]bool
	secret   string
	until    time.Time
	tries    int
	strange  chan struct{}
}

// NewServer returns a Server that is off. onChange is called, from any
// goroutine, when Status or Connected may have changed.
func NewServer(a *app.App, host Host, store *Store, onChange func()) *Server {
	return &Server{app: a, host: host, store: store, onChange: onChange,
		conns: map[net.Conn]string{}, blocked: map[string]bool{}, strange: make(chan struct{}, maxStrangers)}
}

// TailscaleAddr is this computer's address in the user's Tailscale network, or
// "" if it isn't connected.
func TailscaleAddr() string {
	ifaces, _ := net.Interfaces()
	_, v4, _ := net.ParseCIDR("100.64.0.0/10")
	for _, i := range ifaces {
		// The range is also used by some providers, so the name counts too.
		if !strings.HasPrefix(i.Name, "tailscale") && !strings.HasPrefix(i.Name, "utun") {
			continue
		}
		addrs, _ := i.Addrs()
		for _, a := range addrs {
			if n, ok := a.(*net.IPNet); ok && v4.Contains(n.IP) {
				return n.IP.String()
			}
		}
	}
	return ""
}

// Start turns the server on. It listens once find returns an address, and
// follows it when it changes.
func (s *Server) Start(find func() string) error {
	cert, err := s.store.certificate()
	if err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.stop != nil {
		return nil
	}
	s.cert = cert
	s.blocked = map[string]bool{}
	ctx, cancel := context.WithCancel(context.Background())
	s.stop = cancel
	go s.keepListening(ctx, find)
	return nil
}

func (s *Server) keepListening(ctx context.Context, find func() string) {
	for {
		s.listen(ctx, find())
		select {
		case <-ctx.Done():
			return
		case <-time.After(5 * time.Second):
		}
	}
}

func (s *Server) listen(ctx context.Context, host string) {
	addr, problem := "", ""
	if host == "" {
		problem = "Waiting for Tailscale: it isn't connected on this computer."
	} else if h, _, err := net.SplitHostPort(host); err == nil && h != "" {
		addr = host
	} else {
		addr = net.JoinHostPort(host, strconv.Itoa(DefaultPort))
	}

	s.mu.Lock()
	if ctx.Err() != nil || s.listener != nil && s.addr == addr {
		s.mu.Unlock()
		return
	}
	if s.listener != nil {
		s.listener.Close()
		s.listener = nil
	}
	if addr != "" {
		l, err := net.Listen("tcp", addr)
		if err != nil {
			addr, problem = "", "Can't listen: "+err.Error()
		} else {
			s.listener = l
			addr = l.Addr().String()
			go s.accept(ctx, l)
		}
	}
	changed := s.addr != addr || s.problem != problem
	s.addr, s.problem = addr, problem
	s.mu.Unlock()
	if changed {
		s.onChange()
	}
}

// Stop turns the server off and disconnects everyone. The terminals go on.
func (s *Server) Stop() {
	s.mu.Lock()
	if s.stop == nil {
		s.mu.Unlock()
		return
	}
	s.stop()
	s.stop = nil
	if s.listener != nil {
		s.listener.Close()
		s.listener = nil
	}
	s.addr, s.problem, s.secret = "", "", ""
	for c := range s.conns {
		c.Close()
	}
	s.mu.Unlock()
	s.onChange()
}

// Status is the address the server is at, or else why it isn't.
func (s *Server) Status() (addr, problem string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.addr, s.problem
}

// Connected lists the devices that are connected or kept out.
func (s *Server) Connected() []Connected {
	c, _ := s.store.Load()
	s.mu.Lock()
	defer s.mu.Unlock()
	on := map[string]bool{}
	for _, key := range s.conns {
		on[key] = true
	}
	var out []Connected
	for _, d := range c.Devices {
		if on[d.Key] || s.blocked[d.Key] {
			out = append(out, Connected{d, s.blocked[d.Key]})
		}
	}
	return out
}

// Disconnect ends a device's connections and keeps it out, as it would come
// back by itself, until Allow or until the server is started again.
func (s *Server) Disconnect(key string) {
	s.mu.Lock()
	s.blocked[key] = true
	s.drop(key)
	s.mu.Unlock()
	s.onChange()
}

func (s *Server) Allow(key string) {
	s.mu.Lock()
	delete(s.blocked, key)
	s.mu.Unlock()
	s.onChange()
}

// Revoke forgets a device: it has to be paired again.
func (s *Server) Revoke(key string) error {
	err := s.store.Update(func(c *Config) {
		var left []Device
		for _, d := range c.Devices {
			if d.Key != key {
				left = append(left, d)
			}
		}
		c.Devices = left
	})
	s.mu.Lock()
	delete(s.blocked, key)
	s.drop(key)
	s.mu.Unlock()
	s.onChange()
	return err
}

func (s *Server) drop(key string) {
	for c, k := range s.conns {
		if k == key {
			c.Close()
		}
	}
}

// PairingCode returns a new code that lets one device in, for pairFor. It
// starts with a part of this computer's key, so that the device can tell that
// it isn't talking to another one before it gives the secret away.
func (s *Server) PairingCode() (string, error) {
	b := make([]byte, 5)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.addr == "" {
		return "", errors.New("remote access isn't ready on this computer")
	}
	s.secret = base32Text.EncodeToString(b)
	s.until = time.Now().Add(pairFor)
	s.tries = 0
	code := keyOf(s.cert.Leaf)[:keyCodeLen] + s.secret
	var groups []string
	for ; code != ""; code = code[4:] {
		groups = append(groups, code[:4])
	}
	return strings.Join(groups, "-"), nil
}

func (s *Server) accept(ctx context.Context, l net.Listener) {
	for {
		c, err := l.Accept()
		if err != nil {
			if errors.Is(err, net.ErrClosed) {
				return
			}
			time.Sleep(100 * time.Millisecond)
			continue
		}
		select {
		case s.strange <- struct{}{}:
			go s.serve(ctx, c)
		default:
			c.Close() // too many that haven't said who they are
		}
	}
}

func (s *Server) serve(ctx context.Context, raw net.Conn) {
	known := sync.OnceFunc(func() { <-s.strange })
	defer known()
	idle := &idleConn{Conn: raw}
	c := tls.Server(idle, &tls.Config{
		MinVersion:   tls.VersionTLS13,
		Certificates: []tls.Certificate{s.cert},
		ClientAuth:   tls.RequireAnyClientCert, // checked below
		// The key must be checked every time.
		SessionTicketsDisabled: true,
	})
	defer c.Close()
	late := time.AfterFunc(dialLimit, func() { raw.Close() })
	defer late.Stop()
	if c.HandshakeContext(ctx) != nil {
		return
	}
	key := keyOf(c.ConnectionState().PeerCertificates[0])
	f := &frames{c: c}
	var req request
	if f.readJSON(maxRequest, &req) != nil {
		return
	}
	refuse := func(final bool, text string) { _ = f.writeJSON(response{Error: text, Final: final}) }
	if req.Protocol != protocol {
		refuse(true, "The two computers have different versions of Tiramisu. Update both.")
		return
	}
	if req.Op == "pair" {
		if err := s.pair(key, req); err != nil {
			refuse(true, err.Error())
			return
		}
		name, _ := os.Hostname()
		_ = f.writeJSON(response{Name: name})
		s.onChange()
		return
	}
	if ok, why := s.admit(ctx, raw, key); !ok {
		refuse(true, why)
		return
	}
	late.Stop()
	known()
	s.onChange()
	defer func() {
		s.mu.Lock()
		delete(s.conns, raw)
		s.mu.Unlock()
		s.onChange()
	}()

	resp := response{}
	var err error
	switch req.Op {
	case "watch":
		if f.writeJSON(resp) == nil {
			s.watch(ctx, f)
		}
		return
	case "attach":
		s.attach(ctx, f, key, req)
		return
	case "open":
		serve, err := s.host.Open(req.Tab)
		if err != nil {
			refuse(true, err.Error())
			return
		}
		if f.writeJSON(resp) == nil {
			ch := newChannel(f)
			defer ch.Close()
			serve(ch)
		}
		return
	case "dial":
		s.dial(f, idle, req.Port)
		return
	case "create":
		resp.ID, err = s.create(req)
	case "newtab":
		resp.ID, err = s.host.NewTab(req.Session, req.Type)
	case "seen":
		s.host.Seen(req.Tab)
	case "folders":
		resp.Folders, err = listFolders(req.Dir)
	default:
		err = errors.New("unknown request")
	}
	if err != nil {
		refuse(true, err.Error())
		return
	}
	_ = f.writeJSON(resp)
}

// admit registers the connection of a paired device.
func (s *Server) admit(ctx context.Context, c net.Conn, key string) (ok bool, why string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	// Under mu, so that Revoke either is seen here or sees the connection.
	conf, err := s.store.Load()
	if err != nil {
		return false, "The other computer can't read its settings."
	}
	if _, ok := conf.device(key); !ok {
		return false, "This computer isn't paired with it any more. Remove it and add it again."
	}
	if s.blocked[key] {
		return false, "Disconnected on the other computer."
	}
	if ctx.Err() != nil {
		return false, "Remote access was turned off."
	}
	s.conns[c] = key
	return true, ""
}

func (s *Server) pair(key string, req request) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.secret == "" || time.Now().After(s.until) {
		s.secret = ""
		return errors.New("The code is no longer valid. Get a new one on the other computer.")
	}
	if subtle.ConstantTimeCompare([]byte(req.Code), []byte(s.secret)) != 1 {
		if s.tries++; s.tries >= pairTries {
			s.secret = ""
		}
		return errors.New("The code isn't right.")
	}
	s.secret = ""
	d := Device{Key: key, Name: cleanName(req.Name), Paired: time.Now().Unix()}
	return s.store.Update(func(c *Config) {
		for i := range c.Devices {
			if c.Devices[i].Key == key {
				c.Devices[i] = d
				return
			}
		}
		c.Devices = append(c.Devices, d)
	})
}

// cleanName makes a name from elsewhere fit to show.
func cleanName(name string) string {
	name = strings.TrimSpace(strings.Map(func(r rune) rune {
		if r < ' ' || r == 0x7f {
			return -1
		}
		return r
	}, name))
	if r := []rune(name); len(r) > 60 {
		name = string(r[:60])
	}
	if name == "" {
		name = "Unnamed"
	}
	return name
}

// watch sends the state of the sessions, now and whenever it changes.
func (s *Server) watch(ctx context.Context, f *frames) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	go func() {
		defer cancel()
		for {
			if _, _, err := f.read(maxRequest); err != nil {
				return
			}
		}
	}()
	go f.ping(ctx.Done())
	var last []byte
	tick := time.NewTicker(time.Second)
	defer tick.Stop()
	for {
		data, err := json.Marshal(s.host.State())
		if err != nil {
			log.Printf("remote: %v", err)
			return
		}
		if !bytes.Equal(data, last) {
			if f.write(frameJSON, data) != nil {
				return
			}
			last = data
		}
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
	}
}

func (s *Server) attach(ctx context.Context, f *frames, key string, req request) {
	refuse := func(err error) { _ = f.writeJSON(response{Error: err.Error(), Final: true}) }
	started, err := s.host.OpenTerminal(req.Tab)
	if err != nil {
		refuse(err)
		return
	}
	name := key + "/" + req.Viewer
	var v *app.TermViewer
	for wait := 0; ; wait++ { // the tab starts it in the background
		if v, err = s.app.TerminalJoin(req.Tab, name, req.Epoch, req.Pos); err == nil {
			break
		}
		if wait == 100 {
			// Perhaps the keyring over there is waiting for its password.
			_ = f.writeJSON(response{Error: "The terminal hasn't started yet."})
			return
		}
		time.Sleep(100 * time.Millisecond)
	}
	if req.Cols > 0 && req.Rows > 0 {
		_ = v.Resize(req.Cols, req.Rows)
		if started {
			_ = v.TakeControl() // nobody else is using it
		}
	}
	if f.writeJSON(response{Epoch: v.Epoch()}) != nil {
		v.Leave()
		return
	}
	if busy, _ := s.app.TerminalBusy(req.Tab); busy && !started && req.Epoch != v.Epoch() {
		// What a full-screen program drew long ago is no longer in the ring.
		go s.app.TerminalNudge(req.Tab)
	}

	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	go f.ping(ctx.Done())
	go func() {
		defer cancel()
		s.attached(f, v)
	}()
	for {
		ev, err := v.Next(ctx)
		if err != nil {
			break
		}
		if ev.Sized {
			mine := byte(0)
			if ev.Mine {
				mine = 1
			}
			if f.write(frameSize, sizeBytes(ev.Cols, ev.Rows), []byte{mine}) != nil {
				break
			}
		}
		flags := byte(0)
		if ev.Reset {
			flags |= flagReset
		}
		if ev.Ended {
			flags |= flagEnded
		}
		if flags != 0 || len(ev.Data) > 0 {
			head := binary.BigEndian.AppendUint64([]byte{flags}, ev.Next)
			if f.write(frameOutput, head, ev.Data) != nil {
				break
			}
		}
		if ev.Ended {
			break
		}
	}
	f.c.Close()
}

// attached handles what a viewer sends, until it goes away. One that didn't
// say goodbye probably comes back, so it stays in control for a while.
func (s *Server) attached(f *frames, v *app.TermViewer) {
	for {
		kind, data, err := f.read(maxFrame)
		if err != nil {
			time.AfterFunc(graceControl, v.Leave)
			return
		}
		switch kind {
		case frameInput:
			_ = v.Input(data)
		case frameResize:
			if cols, rows, ok := parseSize(data); ok {
				_ = v.Resize(cols, rows)
			}
		case frameBye:
			v.Leave()
			return
		}
	}
}

// dial connects to a port of this computer. Others in the network, which this
// computer could reach, are out of bounds.
func (s *Server) dial(f *frames, idle *idleConn, port int) {
	if port < 1 || port > 65535 {
		_ = f.writeJSON(response{Error: "invalid port", Final: true})
		return
	}
	var c net.Conn
	var err error
	for _, host := range []string{"127.0.0.1", "::1"} { // some servers listen on one only
		if c, err = net.DialTimeout("tcp", net.JoinHostPort(host, strconv.Itoa(port)), dialLimit); err == nil {
			break
		}
	}
	if err != nil {
		_ = f.writeJSON(response{Error: fmt.Sprintf("Nothing is listening on port %d.", port)})
		return
	}
	defer c.Close()
	if f.writeJSON(response{}) != nil {
		return
	}
	idle.allowIdle()
	join(f.c, c)
}

func (s *Server) create(req request) (string, error) {
	dir, err := folder(req.Dir)
	if err != nil {
		return "", err
	}
	return s.host.CreateSession(cleanName(req.Name), dir)
}

// folder checks a folder that was typed; "" is the home folder.
func folder(path string) (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	path = strings.TrimSpace(path)
	if path == "" || path == "~" {
		path = home
	} else if rest, ok := strings.CutPrefix(path, "~/"); ok {
		path = filepath.Join(home, rest)
	}
	if !filepath.IsAbs(path) {
		return "", fmt.Errorf("%s: give the full path, or start with ~/", path)
	}
	path = filepath.Clean(path)
	if info, err := os.Stat(path); err != nil {
		return "", err
	} else if !info.IsDir() {
		return "", fmt.Errorf("%s is not a folder", path)
	}
	return path, nil
}

func listFolders(path string) (*Folders, error) {
	path, err := folder(path)
	if err != nil {
		return nil, err
	}
	entries, err := os.ReadDir(path)
	if err != nil {
		return nil, err
	}
	out := &Folders{Path: path, Names: []string{}}
	if up := filepath.Dir(path); up != path {
		out.Parent = up
	}
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), ".") {
			continue
		}
		isDir := e.IsDir()
		if e.Type()&os.ModeSymlink != 0 {
			info, err := os.Stat(filepath.Join(path, e.Name()))
			isDir = err == nil && info.IsDir()
		}
		if isDir {
			out.Names = append(out.Names, e.Name())
		}
	}
	sort.Slice(out.Names, func(i, j int) bool {
		return strings.ToLower(out.Names[i]) < strings.ToLower(out.Names[j])
	})
	return out, nil
}
