package stage

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"sync"
	"time"
)

const cdpTimeout = 5 * time.Second // unless the caller sets a limit

// cdp is a connection to Chrome's DevTools protocol over a pair of pipes. There
// is no port that other programs could connect to.
type cdp struct {
	r, w *os.File
	on   func(session, method string, params json.RawMessage)
	done chan struct{} // closed when the connection is gone

	mu   sync.Mutex
	next int
	wait map[int]chan cdpMessage
}

type cdpMessage struct {
	ID      int             `json:"id"`
	Session string          `json:"sessionId"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params"`
	Result  json.RawMessage `json:"result"`
	Error   *struct {
		Message string `json:"message"`
	} `json:"error"`
}

// newCDP takes over both pipes. Events go to on, one at a time and in order; it
// may use send but not call, whose answer could not arrive meanwhile.
func newCDP(r, w *os.File, on func(session, method string, params json.RawMessage)) *cdp {
	c := &cdp{r: r, w: w, on: on, done: make(chan struct{}), wait: map[int]chan cdpMessage{}}
	go c.read()
	return c
}

func (c *cdp) read() {
	defer close(c.done)
	r := bufio.NewReaderSize(c.r, 64*1024)
	for {
		line, err := r.ReadBytes(0)
		if err != nil {
			return
		}
		var m cdpMessage
		if json.Unmarshal(line[:len(line)-1], &m) != nil {
			continue
		}
		if m.Method != "" {
			c.on(m.Session, m.Method, m.Params)
			continue
		}
		c.mu.Lock()
		ch := c.wait[m.ID]
		delete(c.wait, m.ID)
		c.mu.Unlock()
		if ch != nil {
			ch <- m
		}
	}
}

func (c *cdp) write(session, method string, params any, answer chan cdpMessage) (int, error) {
	if params == nil {
		params = object{}
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.next++
	msg := object{"id": c.next, "method": method, "params": params}
	if session != "" {
		msg["sessionId"] = session
	}
	b, err := json.Marshal(msg)
	if err != nil {
		return 0, err
	}
	_ = c.w.SetWriteDeadline(time.Now().Add(cdpTimeout))
	if _, err := c.w.Write(append(b, 0)); err != nil {
		return 0, fmt.Errorf("the browser is gone: %w", err)
	}
	if answer != nil {
		c.wait[c.next] = answer
	}
	return c.next, nil
}

// send gives a command without waiting for the outcome.
func (c *cdp) send(session, method string, params any) {
	_, _ = c.write(session, method, params, nil)
}

// call gives a command and decodes its result into out, unless that is nil.
func (c *cdp) call(ctx context.Context, session, method string, params, out any) error {
	if _, limited := ctx.Deadline(); !limited {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, cdpTimeout)
		defer cancel()
	}
	ch := make(chan cdpMessage, 1)
	id, err := c.write(session, method, params, ch)
	if err != nil {
		return err
	}
	select {
	case m := <-ch:
		if m.Error != nil {
			return fmt.Errorf("%s: %s", method, m.Error.Message)
		}
		if out == nil {
			return nil
		}
		return json.Unmarshal(m.Result, out)
	case <-c.done:
		return errors.New("the browser is gone")
	case <-ctx.Done():
		c.mu.Lock()
		delete(c.wait, id)
		c.mu.Unlock()
		return fmt.Errorf("%s: no answer from the browser: %w", method, ctx.Err())
	}
}

// eval runs JavaScript in a page and decodes its value into out.
func (c *cdp) eval(ctx context.Context, session, js string, out any) error {
	var res struct {
		Result struct {
			Value json.RawMessage `json:"value"`
		} `json:"result"`
		Exception *cdpException `json:"exceptionDetails"`
	}
	err := c.call(ctx, session, "Runtime.evaluate", object{"expression": js, "returnByValue": true}, &res)
	if err != nil {
		return err
	}
	if res.Exception != nil {
		return errors.New(res.Exception.String())
	}
	return json.Unmarshal(res.Result.Value, out)
}

func (c *cdp) close() {
	c.w.Close()
	c.r.Close()
}
