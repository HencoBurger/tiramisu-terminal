package remote

import (
	"context"
	"fmt"
	"net"
	"sort"
	"strconv"
)

// ForwardStatus tells where a port of the other computer is on this one.
type ForwardStatus struct {
	Port    int
	Local   int // 0 if it isn't
	Problem string
}

type forwarder struct {
	port     int
	listener net.Listener
	problem  string
	cancel   context.CancelFunc
}

// newForwarder listens on the same port of this computer if that is free, so
// that addresses in the site and sign-ins work, and on any other if not.
func (l *Link) newForwarder(port int) *forwarder {
	ctx, cancel := context.WithCancel(l.ctx)
	f := &forwarder{port: port, cancel: cancel}
	ln, err := net.Listen("tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(port)))
	if err != nil {
		ln, err = net.Listen("tcp", "127.0.0.1:0")
	}
	if err != nil {
		f.problem = err.Error()
		return f
	}
	f.listener = ln
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go l.carry(ctx, c, port)
		}
	}()
	return f
}

// carry connects c to a port of the other computer.
func (l *Link) carry(ctx context.Context, c net.Conn, port int) {
	defer c.Close()
	reqCtx, cancel := context.WithTimeout(ctx, 2*dialLimit)
	f, idle, _, err := l.dial(reqCtx, request{Op: "dial", Port: port})
	cancel()
	if err != nil {
		return
	}
	idle.allowIdle()
	stop := context.AfterFunc(ctx, func() { f.c.Close(); c.Close() })
	defer stop()
	join(c, f.c)
}

func (f *forwarder) close() {
	f.cancel()
	if f.listener != nil {
		f.listener.Close()
	}
}

// Forwards lists the forwarded ports.
func (l *Link) Forwards() []ForwardStatus {
	l.mu.Lock()
	defer l.mu.Unlock()
	var out []ForwardStatus
	for _, f := range l.forwards {
		st := ForwardStatus{Port: f.port, Problem: f.problem}
		if f.listener != nil {
			st.Local = f.listener.Addr().(*net.TCPAddr).Port
		}
		out = append(out, st)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Port < out[j].Port })
	return out
}

// Forward makes a port of the computer available here, now and in later runs.
func (l *Link) Forward(port int) error {
	if port < 1 || port > 65535 {
		return fmt.Errorf("%d is not a port: it is a number from 1 to 65535", port)
	}
	l.mu.Lock()
	if l.forwards[port] == nil {
		l.forwards[port] = l.newForwarder(port)
	}
	l.mu.Unlock()
	return l.saveForwards()
}

// Unforward ends it.
func (l *Link) Unforward(port int) error {
	l.mu.Lock()
	if f := l.forwards[port]; f != nil {
		f.close()
		delete(l.forwards, port)
	}
	l.mu.Unlock()
	return l.saveForwards()
}

func (l *Link) saveForwards() error {
	var list []Forward
	for _, f := range l.Forwards() {
		list = append(list, Forward{Port: f.Port})
	}
	return l.store.Update(func(c *Config) {
		for i := range c.Computers {
			if c.Computers[i].Key == l.comp.Key {
				c.Computers[i].Forwards = list
			}
		}
	})
}
