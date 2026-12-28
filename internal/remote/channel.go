package remote

import (
	"context"
	"encoding/json"
	"io"
	"sync"
	"time"
)

// maxMessage is how long a message on a Channel may be, such as a screenshot.
const maxMessage = 32 << 20

// Channel is a connection to a tab that isn't a terminal. What the messages mean
// is up to the two ends. Send may be called from any goroutine.
type Channel struct {
	f    *frames
	done chan struct{}
	once sync.Once
	rest []byte // of a message, for Read
}

func newChannel(f *frames) *Channel {
	c := &Channel{f: f, done: make(chan struct{})}
	go func() {
		f.ping(c.done)
		c.Close()
	}()
	return c
}

// Send passes on a message. It waits while the connection is busy.
func (c *Channel) Send(kind byte, data []byte) error {
	err := c.f.write(frameMessage, []byte{kind}, data)
	if err != nil {
		c.Close()
	}
	return err
}

func (c *Channel) SendJSON(kind byte, v any) error {
	data, err := json.Marshal(v)
	if err != nil {
		return err
	}
	return c.Send(kind, data)
}

// Receive waits for the next message. For one goroutine only.
func (c *Channel) Receive() (kind byte, data []byte, err error) {
	for {
		k, b, err := c.f.read(maxMessage)
		if err != nil {
			c.Close()
			return 0, nil, err
		}
		if k == frameMessage && len(b) > 0 {
			return b[0], b[1:], nil
		}
	}
}

// Read and Write use the channel for a stream of bytes instead of messages.
func (c *Channel) Read(b []byte) (int, error) {
	for len(c.rest) == 0 {
		_, data, err := c.Receive()
		if err != nil {
			return 0, io.EOF
		}
		c.rest = data
	}
	n := copy(b, c.rest)
	c.rest = c.rest[n:]
	return n, nil
}

func (c *Channel) Write(b []byte) (int, error) {
	if err := c.Send(0, b); err != nil {
		return 0, err
	}
	return len(b), nil
}

// Done is closed once the connection has ended. Receive notices that first.
func (c *Channel) Done() <-chan struct{} { return c.done }

func (c *Channel) Close() error {
	c.once.Do(func() {
		close(c.done)
		c.f.c.Close()
	})
	return nil
}

// Follow keeps a channel to a tab of the computer until ctx ends, and calls use
// with every new one; when use returns, it is closed. status tells whether there
// is one, as for a TermSink.
func (l *Link) Follow(ctx context.Context, tab string, status func(connected, ended bool, problem string), use func(*Channel)) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	defer context.AfterFunc(l.ctx, cancel)()
	wait := 500 * time.Millisecond
	for {
		began := time.Now()
		f, _, _, err := l.dial(ctx, request{Op: "open", Tab: tab})
		if err == nil {
			c := newChannel(f)
			stop := context.AfterFunc(ctx, func() { c.Close() })
			status(true, false, "")
			use(c)
			stop()
			c.Close()
			err = io.EOF
		}
		if ctx.Err() != nil {
			return
		}
		if IsFinal(err) {
			status(false, true, explain(err))
			return
		}
		status(false, false, explain(err))
		if time.Since(began) > 10*time.Second {
			wait = 500 * time.Millisecond
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(wait):
		}
		wait = min(2*wait, 5*time.Second)
	}
}
