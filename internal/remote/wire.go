package remote

import (
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"sync"
	"sync/atomic"
	"time"
)

// DefaultPort is where a Server listens.
const DefaultPort = 47433

// protocol changes when an older Tiramisu can't talk to a newer one.
const protocol = 1

const (
	pingEvery  = 5 * time.Second
	idleLimit  = 20 * time.Second // nothing heard for so long: the connection is dead
	dialLimit  = 10 * time.Second
	maxRequest = 16 * 1024
	maxFrame   = 4 * 1024 * 1024
)

// request opens every connection.
type request struct {
	Protocol int    `json:"protocol"`
	Op       string `json:"op"`

	Code string `json:"code,omitempty"` // pair
	Name string `json:"name,omitempty"` // pair, create

	Tab    string `json:"tab,omitempty"` // attach, open, seen
	Viewer string `json:"viewer,omitempty"`
	Epoch  int64  `json:"epoch,omitempty"`
	Pos    uint64 `json:"pos,omitempty"`
	Cols   int    `json:"cols,omitempty"`
	Rows   int    `json:"rows,omitempty"`

	Session string `json:"session,omitempty"` // newtab
	Type    string `json:"type,omitempty"`    // newtab
	Dir     string `json:"dir,omitempty"`     // create, folders
	Port    int    `json:"port,omitempty"`    // dial
}

type response struct {
	Error string `json:"error,omitempty"`
	Final bool   `json:"final,omitempty"` // trying again won't help

	Name    string   `json:"name,omitempty"`
	Epoch   int64    `json:"epoch,omitempty"`
	ID      string   `json:"id,omitempty"`
	Folders *Folders `json:"folders,omitempty"`
}

// Folders is what is in a folder of the other computer.
type Folders struct {
	Path   string   `json:"path"`
	Parent string   `json:"parent"` // "" at the top
	Names  []string `json:"names"`
}

// State is what a computer lets others see of its sessions.
type State struct {
	Sessions []Session `json:"sessions"`
}

type Session struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	Color   string `json:"color,omitempty"`
	Running bool   `json:"running,omitempty"`
	Tabs    []Tab  `json:"tabs"`
}

type Tab struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	Type    string `json:"type"`
	Status  string `json:"status,omitempty"`
	Claude  bool   `json:"claude,omitempty"`
	Idle    bool   `json:"idle,omitempty"` // at its prompt, or not started
	Stopped bool   `json:"stopped,omitempty"`
}

// remoteError is a refusal by the other computer.
type remoteError struct {
	text  string
	final bool
}

func (e *remoteError) Error() string { return e.text }

// IsFinal reports whether trying again won't help.
func IsFinal(err error) bool {
	var e *remoteError
	return errors.As(err, &e) && e.final
}

// The kinds of frames. Either end may send a ping, at any time.
const (
	frameJSON   = 'j'
	framePing   = 'p'
	frameInput  = 'i' // to the server: bytes
	frameResize = 'z' // to the server: cols, rows
	frameBye    = 'b' // to the server: the user closed the view
	frameSize   = 's' // to the client: cols, rows, whether it is in control
	frameOutput = 'o' // to the client: flags, number of the next byte, bytes

	frameMessage = 'm' // on a Channel, either way: kind, bytes
)

const (
	flagReset = 1 << iota
	flagEnded
)

// frames reads and writes frames: a kind, a length and that many bytes.
type frames struct {
	c  net.Conn
	mu sync.Mutex // for writing
}

func (f *frames) write(kind byte, parts ...[]byte) error {
	b := make([]byte, 5, 64)
	b[0] = kind
	for _, p := range parts {
		b = append(b, p...)
	}
	binary.BigEndian.PutUint32(b[1:], uint32(len(b)-5))
	f.mu.Lock()
	defer f.mu.Unlock()
	_, err := f.c.Write(b)
	return err
}

func (f *frames) read(limit int) (kind byte, data []byte, err error) {
	var head [5]byte
	if _, err := io.ReadFull(f.c, head[:]); err != nil {
		return 0, nil, err
	}
	n := binary.BigEndian.Uint32(head[1:])
	if n > uint32(limit) {
		return 0, nil, fmt.Errorf("frame of %d bytes is too long", n)
	}
	data = make([]byte, n)
	_, err = io.ReadFull(f.c, data)
	return head[0], data, err
}

func (f *frames) writeJSON(v any) error {
	data, err := json.Marshal(v)
	if err != nil {
		return err
	}
	return f.write(frameJSON, data)
}

func (f *frames) readJSON(limit int, v any) error {
	kind, data, err := f.read(limit)
	if err != nil {
		return err
	}
	if kind != frameJSON {
		return errors.New("unexpected answer")
	}
	return json.Unmarshal(data, v)
}

// ping keeps the connection alive until done is closed.
func (f *frames) ping(done <-chan struct{}) {
	tick := time.NewTicker(pingEvery)
	defer tick.Stop()
	for {
		select {
		case <-done:
			return
		case <-tick.C:
			if f.write(framePing) != nil {
				return
			}
		}
	}
}

func sizeBytes(cols, rows int) []byte {
	b := binary.BigEndian.AppendUint16(nil, uint16(cols))
	return binary.BigEndian.AppendUint16(b, uint16(rows))
}

func parseSize(b []byte) (cols, rows int, ok bool) {
	if len(b) < 4 {
		return 0, 0, false
	}
	return int(binary.BigEndian.Uint16(b)), int(binary.BigEndian.Uint16(b[2:])), true
}

// idleConn fails once nothing gets through for idleLimit. It sits below TLS,
// so that a slow connection is not taken for a dead one.
type idleConn struct {
	net.Conn
	off atomic.Bool
}

func (c *idleConn) Read(b []byte) (int, error) {
	if !c.off.Load() {
		_ = c.Conn.SetReadDeadline(time.Now().Add(idleLimit))
	}
	return c.Conn.Read(b)
}

func (c *idleConn) Write(b []byte) (int, error) {
	if !c.off.Load() {
		_ = c.Conn.SetWriteDeadline(time.Now().Add(idleLimit))
	}
	return c.Conn.Write(b)
}

// allowIdle is for connections on which silence is normal.
func (c *idleConn) allowIdle() {
	c.off.Store(true)
	_ = c.Conn.SetDeadline(time.Time{})
}

func (c *idleConn) CloseWrite() error {
	if t, ok := c.Conn.(*net.TCPConn); ok {
		return t.CloseWrite()
	}
	return nil
}

// join copies both ways until both ends are done.
func join(a, b net.Conn) {
	var wg sync.WaitGroup
	one := func(dst, src net.Conn) {
		defer wg.Done()
		_, err := io.Copy(dst, src)
		if w, ok := dst.(interface{ CloseWrite() error }); ok && err == nil {
			_ = w.CloseWrite()
			return
		}
		dst.Close()
		src.Close()
	}
	wg.Add(2)
	go one(a, b)
	go one(b, a)
	wg.Wait()
	a.Close()
	b.Close()
}
