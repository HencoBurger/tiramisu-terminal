package remote

import (
	"context"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"
)

var errWrongKey = errors.New("another computer answered at this address")

// dial connects to a computer whose key passes check, and makes a request.
func dial(ctx context.Context, store *Store, addr string, check func(key string) bool, req request) (*frames, *idleConn, response, error) {
	var resp response
	cert, err := store.certificate()
	if err != nil {
		return nil, nil, resp, err
	}
	if _, _, err := net.SplitHostPort(addr); err != nil {
		addr = net.JoinHostPort(strings.Trim(addr, "[]"), strconv.Itoa(DefaultPort))
	}
	d := net.Dialer{Timeout: dialLimit}
	raw, err := d.DialContext(ctx, "tcp", addr)
	if err != nil {
		return nil, nil, resp, err
	}
	idle := &idleConn{Conn: raw}
	c := tls.Client(idle, &tls.Config{
		MinVersion:   tls.VersionTLS13,
		Certificates: []tls.Certificate{cert},
		// There is no authority to ask: the key itself is checked instead.
		InsecureSkipVerify: true,
		VerifyPeerCertificate: func(certs [][]byte, _ [][]*x509.Certificate) error {
			if len(certs) == 0 {
				return errWrongKey
			}
			leaf, err := x509.ParseCertificate(certs[0])
			if err != nil || !check(keyOf(leaf)) {
				return errWrongKey
			}
			return nil
		},
	})
	// ctx ends the request, not what is done with the connection afterwards.
	stop := context.AfterFunc(ctx, func() { raw.Close() })
	defer stop()
	f := &frames{c: c}
	req.Protocol = protocol
	if err = f.writeJSON(req); err == nil {
		err = f.readJSON(maxFrame, &resp)
	}
	if err == nil && resp.Error != "" {
		err = &remoteError{resp.Error, resp.Final}
	}
	if err != nil {
		c.Close()
		return nil, nil, resp, err
	}
	return f, idle, resp, nil
}

// Pair makes this computer known to the one at addr that shows the code, and
// stores that one.
func Pair(ctx context.Context, store *Store, addr, code string) (Computer, error) {
	code = strings.Map(func(r rune) rune {
		switch {
		case r == '0':
			return 'O'
		case r == '1':
			return 'I'
		case r == '8':
			return 'B'
		case r >= 'A' && r <= 'Z' || r >= '2' && r <= '7':
			return r
		}
		return -1
	}, strings.ToUpper(code))
	addr = strings.TrimSpace(addr)
	if addr == "" {
		return Computer{}, errors.New("Enter the address of the other computer.")
	}
	if len(code) != keyCodeLen+secretLen {
		return Computer{}, fmt.Errorf("The code has %d letters and digits.", keyCodeLen+secretLen)
	}
	var key string
	name, _ := os.Hostname()
	f, _, resp, err := dial(ctx, store, addr, func(k string) bool {
		key = k
		return strings.HasPrefix(k, code[:keyCodeLen])
	}, request{Op: "pair", Code: code[keyCodeLen:], Name: name})
	if errors.Is(err, errWrongKey) {
		return Computer{}, errors.New("The code isn't right, or another computer answered at this address.")
	}
	if err != nil {
		return Computer{}, err
	}
	f.c.Close()
	comp := Computer{Key: key, Name: cleanName(resp.Name), Addr: addr}
	err = store.Update(func(c *Config) {
		for i := range c.Computers {
			if c.Computers[i].Key == key {
				comp.Forwards = c.Computers[i].Forwards
				c.Computers[i] = comp
				return
			}
		}
		c.Computers = append(c.Computers, comp)
	})
	return comp, err
}

// Link is the connection to a computer. It keeps trying until Close.
type Link struct {
	store    *Store
	comp     Computer
	onChange func()
	ctx      context.Context
	cancel   context.CancelFunc
	retry    chan struct{}

	mu        sync.Mutex
	connected bool
	problem   string
	state     State
	forwards  map[int]*forwarder
}

// NewLink connects to a computer. onChange is called, from any goroutine, when
// what the Link tells may have changed.
func NewLink(store *Store, comp Computer, onChange func()) *Link {
	ctx, cancel := context.WithCancel(context.Background())
	l := &Link{store: store, comp: comp, onChange: onChange, ctx: ctx, cancel: cancel,
		retry: make(chan struct{}, 1), forwards: map[int]*forwarder{}}
	for _, f := range comp.Forwards {
		l.forwards[f.Port] = l.newForwarder(f.Port)
	}
	go l.run()
	return l
}

func (l *Link) Computer() Computer { return l.comp }

// Retry connects now, if it is waiting to try again.
func (l *Link) Retry() {
	select {
	case l.retry <- struct{}{}:
	default:
	}
}

// Close ends the connection, the forwarded ports and all terminal views.
func (l *Link) Close() {
	l.cancel()
	l.mu.Lock()
	defer l.mu.Unlock()
	for _, f := range l.forwards {
		f.close()
	}
}

// State is what was last heard of the computer, and whether it is connected or
// else why not ("" while that isn't known yet).
func (l *Link) State() (st State, connected bool, problem string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.state, l.connected, l.problem
}

func (l *Link) dial(ctx context.Context, req request) (*frames, *idleConn, response, error) {
	return dial(ctx, l.store, l.comp.Addr, func(k string) bool { return k == l.comp.Key }, req)
}

func (l *Link) run() {
	wait := time.Second
	for l.ctx.Err() == nil {
		began := time.Now()
		err := l.watch()
		if l.ctx.Err() != nil {
			return
		}
		l.mu.Lock()
		l.connected, l.problem = false, explain(err)
		l.mu.Unlock()
		l.onChange()
		if time.Since(began) > time.Minute {
			wait = time.Second
		}
		// A refusal can be taken back on the other computer: ask now and then.
		if IsFinal(err) {
			wait = 30 * time.Second
		}
		select {
		case <-l.ctx.Done():
		case <-l.retry:
		case <-time.After(wait):
		}
		wait = min(2*wait, 15*time.Second)
	}
}

// explain says what a failed connection means to the user.
func explain(err error) string {
	var refused *remoteError
	var dns *net.DNSError
	switch {
	case errors.As(err, &refused):
		return refused.text
	case errors.Is(err, errWrongKey):
		return "Another computer answered at this address."
	case errors.As(err, &dns):
		return "The address can't be found. Is Tailscale connected here?"
	}
	return "Can't be reached. Is it on, with Tailscale connected on both computers?"
}

func (l *Link) watch() error {
	ctx, cancel := context.WithCancel(l.ctx)
	defer cancel()
	f, _, _, err := l.dial(ctx, request{Op: "watch"})
	if err != nil {
		return err
	}
	defer f.c.Close()
	context.AfterFunc(ctx, func() { f.c.Close() })
	go f.ping(ctx.Done())
	for {
		kind, data, err := f.read(maxFrame)
		if err != nil {
			return err
		}
		if kind != frameJSON {
			continue
		}
		var st State
		if err := json.Unmarshal(data, &st); err != nil {
			return err
		}
		l.mu.Lock()
		l.state, l.connected, l.problem = st, true, ""
		l.mu.Unlock()
		l.onChange()
	}
}

func (l *Link) call(req request) (response, error) {
	ctx, cancel := context.WithTimeout(l.ctx, 2*dialLimit)
	defer cancel()
	f, _, resp, err := l.dial(ctx, req)
	if err != nil {
		var refused *remoteError
		if !errors.As(err, &refused) {
			err = errors.New(explain(err))
		}
		return resp, err
	}
	f.c.Close()
	return resp, nil
}

// CreateSession makes a session on the computer and returns its id.
func (l *Link) CreateSession(name, dir string) (string, error) {
	r, err := l.call(request{Op: "create", Name: name, Dir: dir})
	return r.ID, err
}

// NewTab adds a tab of a type to a session and returns its id.
func (l *Link) NewTab(session, typ string) (string, error) {
	r, err := l.call(request{Op: "newtab", Session: session, Type: typ})
	return r.ID, err
}

// Seen tells the computer that the user has looked at a tab.
func (l *Link) Seen(tab string) { _, _ = l.call(request{Op: "seen", Tab: tab}) }

// Folders lists a folder of the computer; "" is the home folder.
func (l *Link) Folders(dir string) (*Folders, error) {
	r, err := l.call(request{Op: "folders", Dir: dir})
	if err == nil && r.Folders == nil {
		err = errors.New("unexpected answer")
	}
	return r.Folders, err
}

// TermSink gets what happens to a Terminal, one call at a time.
type TermSink struct {
	Output func(data []byte, reset bool)
	Sized  func(cols, rows int, mine bool)
	// Status tells whether keys get through. problem is why not, if known. After
	// ended it won't try again.
	Status func(connected, ended bool, problem string)
}

// Terminal is a view of a terminal on the computer. When the connection is
// lost it is made again, and the output goes on where it was.
type Terminal struct {
	link   *Link
	tab    string
	viewer string
	sink   TermSink
	cancel context.CancelFunc
	ctx    context.Context

	mu         sync.Mutex
	live       bool
	cols, rows int
	input      []byte
	resized    bool
	bye        bool
	wake       chan struct{}
}

// maxUnsent is how much input may wait for the connection.
const maxUnsent = 1 << 20

// Attach views a terminal tab, which is started if it isn't running.
func (l *Link) Attach(tab string, sink TermSink) *Terminal {
	ctx, cancel := context.WithCancel(l.ctx)
	t := &Terminal{link: l, tab: tab, viewer: rand.Text(), sink: sink, ctx: ctx, cancel: cancel,
		wake: make(chan struct{}, 1)}
	return t
}

// Start begins the view, at the size it has room for.
func (t *Terminal) Start(cols, rows int) {
	t.mu.Lock()
	if t.cols == 0 {
		t.cols, t.rows = cols, rows
	}
	t.mu.Unlock()
	go t.run()
}

func (t *Terminal) poke() {
	select {
	case t.wake <- struct{}{}:
	default:
	}
}

// Input sends what the user typed. Without a connection it is dropped: typed
// blindly, it might do harm once it arrives.
func (t *Terminal) Input(b []byte) {
	t.mu.Lock()
	if t.live && len(t.input)+len(b) <= maxUnsent {
		t.input = append(t.input, b...)
	}
	t.mu.Unlock()
	t.poke()
}

// Resize says what size the view has room for.
func (t *Terminal) Resize(cols, rows int) {
	t.mu.Lock()
	t.cols, t.rows, t.resized = cols, rows, true
	t.mu.Unlock()
	t.poke()
}

// Close ends the view; the terminal goes on.
func (t *Terminal) Close() {
	t.mu.Lock()
	t.bye = true
	live := t.live
	t.mu.Unlock()
	if !live {
		t.cancel()
		return
	}
	t.poke()
	time.AfterFunc(2*time.Second, t.cancel) // if the goodbye doesn't get through
}

func (t *Terminal) run() {
	var epoch int64
	var pos uint64
	wait := 500 * time.Millisecond
	for {
		began := time.Now()
		ended, err := t.attach(&epoch, &pos)
		t.mu.Lock()
		t.live, t.input = false, nil
		bye := t.bye
		t.mu.Unlock()
		if t.ctx.Err() != nil || bye {
			return
		}
		if ended || IsFinal(err) {
			why := ""
			if !ended {
				why = explain(err)
			}
			t.sink.Status(false, true, why)
			return
		}
		t.sink.Status(false, false, explain(err))
		if time.Since(began) > 10*time.Second {
			wait = 500 * time.Millisecond
		}
		select {
		case <-t.ctx.Done():
			return
		case <-time.After(wait):
		}
		wait = min(2*wait, 5*time.Second)
	}
}

// attach is one connection of the view.
func (t *Terminal) attach(epoch *int64, pos *uint64) (ended bool, err error) {
	ctx, cancel := context.WithCancel(t.ctx)
	defer cancel()
	t.mu.Lock()
	req := request{Op: "attach", Tab: t.tab, Viewer: t.viewer, Epoch: *epoch, Pos: *pos, Cols: t.cols, Rows: t.rows}
	t.resized = false
	t.mu.Unlock()
	f, _, resp, err := t.link.dial(ctx, req)
	if err != nil {
		return false, err
	}
	defer f.c.Close()
	context.AfterFunc(ctx, func() { f.c.Close() })
	*epoch = resp.Epoch
	t.mu.Lock()
	t.live = true
	t.mu.Unlock()
	t.sink.Status(true, false, "")
	go f.ping(ctx.Done())
	go t.send(ctx, f)
	for {
		kind, data, err := f.read(maxFrame)
		if err != nil {
			return false, err
		}
		switch kind {
		case frameSize:
			if cols, rows, ok := parseSize(data); ok && len(data) == 5 {
				t.sink.Sized(cols, rows, data[4] == 1)
			}
		case frameOutput:
			if len(data) < 9 {
				return false, errors.New("unexpected answer")
			}
			*pos = binary.BigEndian.Uint64(data[1:])
			reset := data[0]&flagReset != 0
			if reset || len(data) > 9 {
				t.sink.Output(data[9:], reset)
			}
			if data[0]&flagEnded != 0 {
				return true, nil
			}
		}
	}
}

// send passes on what the user does, until ctx ends.
func (t *Terminal) send(ctx context.Context, f *frames) {
	for {
		t.mu.Lock()
		input, resized, bye := t.input, t.resized, t.bye
		cols, rows := t.cols, t.rows
		t.input, t.resized = nil, false
		t.mu.Unlock()
		if resized && f.write(frameResize, sizeBytes(cols, rows)) != nil {
			return
		}
		if len(input) > 0 && f.write(frameInput, input) != nil {
			return
		}
		if bye {
			_ = f.write(frameBye)
			t.cancel()
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-t.wake:
		}
	}
}
