package app

import (
	"context"
	"fmt"
	"sync"
	"time"
	"unicode/utf8"
)

// MaxTermRing bounds the output kept per terminal, for replay.
const MaxTermRing = 256 * 1024

// maxTermChunk is the most output one TermEvent carries.
const maxTermChunk = 32 * 1024

// LocalViewer is the name of this window among a terminal's viewers. Remote
// ones have names of their own (see TerminalJoin).
const LocalViewer = ""

// termStream is a terminal's output and who looks at it. The output is numbered
// by byte, so a viewer that was away can go on from where it was. Viewers read
// from the ring at their own pace: one that is slow holds up nobody, and one
// that falls behind by more than the ring starts over.
//
// A terminal has one size, that of the viewer in control: the last to type.
type termStream struct {
	epoch int64 // tells apart terminals that had the same id, one after another

	mu      sync.Mutex
	ring    []byte
	end     uint64 // the number of the byte after the last in ring
	cut     ansiScan
	closed  bool
	changed chan struct{} // closed on the next change; nil while nobody waits

	cols, rows int
	sizeSeq    int
	control    string
	sizes      map[string][2]int // the size each viewer would like
	joins      map[string]int    // by viewer: its latest join
	joinSeq    int
}

func newTermStream(cols, rows int) *termStream {
	return &termStream{
		epoch: time.Now().UnixNano(), cols: cols, rows: rows,
		sizes: map[string][2]int{LocalViewer: {cols, rows}},
		joins: map[string]int{},
	}
}

// wake tells the waiting viewers to look again. Caller holds mu.
func (s *termStream) wake() {
	if s.changed != nil {
		close(s.changed)
		s.changed = nil
	}
}

func (s *termStream) append(b []byte) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.ring = append(s.ring, b...)
	s.end += uint64(len(b))
	if over := len(s.ring) - MaxTermRing; over > 0 {
		s.ring = s.ring[s.cut.skip(s.ring, over):]
	}
	s.wake()
}

func (s *termStream) close() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.closed = true
	s.wake()
}

func (s *termStream) snapshot() []byte {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]byte{}, s.ring...)
}

// TermEvent is the next thing a TermViewer sees. Parts that are set apply in
// the order of the fields.
type TermEvent struct {
	Sized      bool // Cols, Rows or Mine changed
	Cols, Rows int
	Mine       bool // the viewer is in control
	Reset      bool // start over with an empty screen, then Data
	Data       []byte
	Next       uint64 // the number of the byte after Data
	Ended      bool   // the terminal is gone; there is nothing after this
}

// TermViewer reads a terminal's output. Not for concurrent use.
type TermViewer struct {
	app    *App
	id     string
	name   string
	join   int
	s      *termStream
	pos    uint64
	reset  bool
	seq    int
	first  bool
	mine   bool
	closed bool
}

// TerminalJoin starts viewing a terminal as the named viewer. With the epoch
// and position of an earlier view it goes on from there if it can; otherwise
// the viewer is sent all output there is. A name that is in use moves to the
// new view.
func (a *App) TerminalJoin(id, name string, epoch int64, pos uint64) (*TermViewer, error) {
	p := a.terminal(id)
	if p == nil {
		return nil, fmt.Errorf("terminal session %s not found", id)
	}
	s := p.stream
	s.mu.Lock()
	defer s.mu.Unlock()
	s.joinSeq++
	s.joins[name] = s.joinSeq
	v := &TermViewer{app: a, id: id, name: name, join: s.joinSeq, s: s, pos: pos, first: true}
	v.reset = epoch != s.epoch || pos > s.end
	return v, nil
}

// Epoch identifies the terminal's run, for TerminalJoin.
func (v *TermViewer) Epoch() int64 { return v.s.epoch }

// Next waits for something to happen, until ctx ends.
func (v *TermViewer) Next(ctx context.Context) (TermEvent, error) {
	s := v.s
	for {
		s.mu.Lock()
		var ev TermEvent
		mine := s.control == v.name
		if v.first || v.seq != s.sizeSeq || v.mine != mine {
			ev.Sized, ev.Cols, ev.Rows, ev.Mine = true, s.cols, s.rows, mine
			v.first, v.seq, v.mine = false, s.sizeSeq, mine
		}
		start := s.end - uint64(len(s.ring))
		if v.reset || v.pos < start {
			v.reset = false
			v.pos = start
			ev.Reset = true
			ev.Data = s.cut.modes()
		}
		if v.pos < s.end {
			part := s.ring[v.pos-start:]
			if len(part) > maxTermChunk {
				part = part[:maxTermChunk]
			}
			ev.Data = append(ev.Data, part...)
			v.pos += uint64(len(part))
		}
		ev.Next = v.pos
		ev.Ended = s.closed && v.pos == s.end
		if ev.Sized || ev.Reset || len(ev.Data) > 0 || ev.Ended {
			s.mu.Unlock()
			return ev, nil
		}
		if s.changed == nil {
			s.changed = make(chan struct{})
		}
		wait := s.changed
		s.mu.Unlock()
		select {
		case <-wait:
		case <-ctx.Done():
			return TermEvent{}, ctx.Err()
		}
	}
}

// Input is what the user typed. It puts the viewer in control.
func (v *TermViewer) Input(data []byte) error { return v.app.terminalInput(v.id, v.name, data) }

// Resize says what size the viewer would like.
func (v *TermViewer) Resize(cols, rows int) error {
	return v.app.terminalResize(v.id, v.name, cols, rows)
}

// TakeControl puts the viewer in control without typing.
func (v *TermViewer) TakeControl() error { return v.app.terminalControl(v.id, v.name) }

// Leave ends the view. If it was in control, that goes back to this window.
// After a newer join by the same name it does nothing.
func (v *TermViewer) Leave() {
	s := v.s
	s.mu.Lock()
	if s.joins[v.name] != v.join {
		s.mu.Unlock()
		return
	}
	delete(s.joins, v.name)
	delete(s.sizes, v.name)
	was := s.control == v.name
	s.mu.Unlock()
	if was {
		_ = v.app.terminalControl(v.id, LocalViewer)
	}
}

// TerminalSize is a terminal's size, and whether this window is in control of it.
func (a *App) TerminalSize(id string) (cols, rows int, mine, ok bool) {
	p := a.terminal(id)
	if p == nil {
		return 0, 0, false, false
	}
	p.stream.mu.Lock()
	defer p.stream.mu.Unlock()
	return p.stream.cols, p.stream.rows, p.stream.control == LocalViewer, true
}

// TerminalOutput is the latest output of a terminal, up to MaxTermRing.
func (a *App) TerminalOutput(id string) []byte {
	if p := a.terminal(id); p != nil {
		return p.stream.snapshot()
	}
	return nil
}

// TerminalNudge makes the program in a terminal draw its screen again, by
// changing the size for a moment.
func (a *App) TerminalNudge(id string) {
	p := a.terminal(id)
	if p == nil {
		return
	}
	s := p.stream
	s.mu.Lock()
	if s.rows > 2 {
		_ = p.pty.Resize(s.cols, s.rows-1)
	}
	s.mu.Unlock()
	time.Sleep(100 * time.Millisecond)
	s.mu.Lock()
	_ = p.pty.Resize(s.cols, s.rows)
	s.mu.Unlock()
}

func (a *App) terminal(id string) *PTYSession {
	a.termMu.RLock()
	defer a.termMu.RUnlock()
	return a.terminals[id]
}

// terminalControl puts a viewer in control and applies its size. When that
// changes anything it emits "terminal:size" (see TerminalSize).
func (a *App) terminalControl(id, viewer string) error {
	return a.updateSize(id, func(s *termStream) { s.control = viewer })
}

func (a *App) terminalResize(id, viewer string, cols, rows int) error {
	if cols < 1 || rows < 1 || cols > 2000 || rows > 2000 {
		return fmt.Errorf("invalid terminal size %dx%d", cols, rows)
	}
	return a.updateSize(id, func(s *termStream) { s.sizes[viewer] = [2]int{cols, rows} })
}

func (a *App) updateSize(id string, change func(*termStream)) error {
	p := a.terminal(id)
	if p == nil {
		return fmt.Errorf("terminal session %s not found", id)
	}
	s := p.stream
	s.mu.Lock()
	control := s.control
	change(s)
	changed := s.control != control
	var err error
	if want, ok := s.sizes[s.control]; ok && want != [2]int{s.cols, s.rows} {
		if err = p.pty.Resize(want[0], want[1]); err == nil {
			s.cols, s.rows = want[0], want[1]
			changed = true
		}
	}
	if changed {
		s.sizeSeq++
		s.wake()
	}
	s.mu.Unlock()
	if changed {
		a.safeEmit("terminal:size", id)
	}
	return err
}

func (a *App) terminalInput(id, viewer string, data []byte) error {
	p := a.terminal(id)
	if p == nil {
		return fmt.Errorf("terminal session %s not found", id)
	}
	p.stream.mu.Lock()
	control := p.stream.control
	p.stream.mu.Unlock()
	if control != viewer {
		_ = a.terminalControl(id, viewer)
	}
	_, err := p.pty.Write(data)
	return err
}

// TerminalReply passes on what the terminal emulator itself answers to the
// program. Nobody typed it, so it doesn't put this window in control.
func (a *App) TerminalReply(id string, data []byte) error {
	p := a.terminal(id)
	if p == nil {
		return fmt.Errorf("terminal session %s not found", id)
	}
	_, err := p.pty.Write(data)
	return err
}

// ansiScan follows the output that is dropped from the ring. It finds where
// the rest can be cut without splitting an escape sequence, and remembers the
// modes that were set (alternate screen, mouse reports and so on), without
// which a full-screen program would look and work wrong after a replay.
type ansiScan struct {
	state byte // 0 text, or where in a sequence: e(sc) c(si) s(tring) t (string, after ESC)
	seq   []byte
	on    []string // private modes that are on, in the order they were set
	off   []string // and those that were turned off, such as the cursor
}

// maxCutOver is how much more than asked skip drops to find a good place.
const maxCutOver = 16 * 1024

// skip reads at least n bytes of b, and returns how many it read.
func (a *ansiScan) skip(b []byte, n int) int {
	i := 0
	for ; i < len(b) && i < n+maxCutOver; i++ {
		if i >= n && a.state == 0 && utf8.RuneStart(b[i]) {
			break
		}
		a.feed(b[i])
	}
	return i
}

func (a *ansiScan) feed(c byte) {
	switch a.state {
	case 0:
		if c == 0x1b {
			a.state = 'e'
		}
	case 'e':
		switch {
		case c == '[':
			a.state, a.seq = 'c', a.seq[:0]
		case c == ']' || c == 'P' || c == '_' || c == '^' || c == 'X':
			a.state = 's'
		case c == 0x1b || c >= 0x20 && c <= 0x2f:
		case c == 'c': // full reset
			a.on, a.off, a.state = nil, nil, 0
		default:
			a.state = 0
		}
	case 'c':
		switch {
		case c == 0x1b:
			a.state = 'e'
		case c >= 0x40 && c <= 0x7e:
			a.state = 0
			if (c == 'h' || c == 'l') && len(a.seq) > 1 && a.seq[0] == '?' {
				a.setModes(string(a.seq[1:]), c == 'h')
			}
		case len(a.seq) < 64:
			a.seq = append(a.seq, c)
		}
	case 's':
		if c == 0x07 {
			a.state = 0
		} else if c == 0x1b {
			a.state = 't'
		}
	case 't':
		if c == '\\' {
			a.state = 0
		} else if c != 0x1b {
			a.state = 's'
		}
	}
}

func (a *ansiScan) setModes(list string, on bool) {
	start := 0
	for i := 0; i <= len(list); i++ {
		if i < len(list) && list[i] != ';' {
			continue
		}
		m := list[start:i]
		start = i + 1
		if m == "" {
			continue
		}
		a.on, a.off = without(a.on, m), without(a.off, m)
		if on {
			a.on = append(a.on, m)
		} else if len(a.off) < 64 {
			a.off = append(a.off, m)
		}
	}
}

func without(list []string, m string) []string {
	for i, x := range list {
		if x == m {
			return append(list[:i], list[i+1:]...)
		}
	}
	return list
}

// modes is the output that sets the modes again.
func (a *ansiScan) modes() []byte {
	var b []byte
	for _, m := range a.off {
		b = append(b, "\x1b[?"+m+"l"...)
	}
	for _, m := range a.on {
		b = append(b, "\x1b[?"+m+"h"...)
	}
	return b
}
