package stage

import (
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"strings"
	"sync"
	"time"

	"github.com/jezek/xgb"
	"github.com/jezek/xgb/xproto"
	"github.com/jezek/xgb/xtest"
)

func init() {
	// A closing stage drops its connection; xgb would report that on stderr.
	xgb.Logger = log.New(io.Discard, "", 0)
}

const keyGap = 8 * time.Millisecond

// screen is a connection to the stage's X server. There is no window manager
// on it, so screen also does the little that apps need one for: giving new
// windows the keyboard focus and keeping them within the screen.
type screen struct {
	conn *xgb.Conn
	root xproto.Window
	live live

	sizeMu sync.RWMutex // held while a picture is taken, too
	w, h   int

	keyMu   sync.Mutex
	keymap  map[uint32]keyPos
	spare   []xproto.Keycode // keycodes with no symbol, for characters the layout lacks
	perCode int
	next    int
}

type keyPos struct {
	code  xproto.Keycode
	shift bool
}

func dialScreen(display int, cookieHex string) (*screen, error) {
	nc, err := net.Dial("unix", fmt.Sprintf("/tmp/.X11-unix/X%d", display))
	if err != nil {
		return nil, err
	}
	conn, err := connect(nc, cookieHex)
	if err != nil {
		nc.Close()
		return nil, err
	}
	if err := xtest.Init(conn); err != nil {
		conn.Close()
		return nil, err
	}
	info := xproto.Setup(conn).DefaultScreen(conn)
	s := &screen{conn: conn, root: info.Root, w: int(info.WidthInPixels), h: int(info.HeightInPixels)}
	if err := s.loadKeymap(); err != nil {
		conn.Close()
		return nil, err
	}
	err = xproto.ChangeWindowAttributesChecked(conn, s.root, xproto.CwEventMask,
		[]uint32{xproto.EventMaskSubstructureNotify}).Check()
	if err != nil {
		conn.Close()
		return nil, err
	}
	go s.manageWindows()
	return s, nil
}

func (s *screen) capture() (*Frame, error) {
	s.sizeMu.RLock()
	defer s.sizeMu.RUnlock()
	r, err := xproto.GetImage(s.conn, xproto.ImageFormatZPixmap, xproto.Drawable(s.root),
		0, 0, uint16(s.w), uint16(s.h), 0xffffffff).Reply()
	if err != nil {
		return nil, err
	}
	if r == nil {
		return nil, ErrClosed
	}
	if len(r.Data) != s.w*s.h*4 {
		return nil, fmt.Errorf("unexpected screen format: %d bytes for %dx%d", len(r.Data), s.w, s.h)
	}
	return &Frame{W: s.w, H: s.h, pix: r.Data}, nil
}

// --- windows ---

type window struct {
	id         xproto.Window
	title      string
	x, y, w, h int
}

// windows lists the app's visible top-level windows, topmost first. Menus and
// tooltips manage themselves (override-redirect) and are left out.
func (s *screen) windows() []window {
	tree, err := xproto.QueryTree(s.conn, s.root).Reply()
	if err != nil || tree == nil {
		return nil
	}
	var out []window
	for i := len(tree.Children) - 1; i >= 0; i-- {
		id := tree.Children[i]
		attr, err := xproto.GetWindowAttributes(s.conn, id).Reply()
		if err != nil || attr == nil || attr.OverrideRedirect ||
			attr.MapState != xproto.MapStateViewable || attr.Class != xproto.WindowClassInputOutput {
			continue
		}
		g, err := xproto.GetGeometry(s.conn, xproto.Drawable(id)).Reply()
		if err != nil || g == nil || g.Width <= 1 || g.Height <= 1 {
			continue
		}
		out = append(out, window{id, s.title(id), int(g.X), int(g.Y), int(g.Width), int(g.Height)})
	}
	return out
}

func (s *screen) title(id xproto.Window) string {
	atoms := []xproto.Atom{xproto.AtomWmName}
	const netName = "_NET_WM_NAME"
	if a, err := xproto.InternAtom(s.conn, true, uint16(len(netName)), netName).Reply(); err == nil && a != nil && a.Atom != 0 {
		atoms = []xproto.Atom{a.Atom, xproto.AtomWmName}
	}
	for _, atom := range atoms {
		p, err := xproto.GetProperty(s.conn, false, id, atom, xproto.GetPropertyTypeAny, 0, 64).Reply()
		if err == nil && p != nil && len(p.Value) > 0 {
			return strings.ToValidUTF8(string(p.Value), "?")
		}
	}
	return ""
}

// manageWindows runs until the connection closes.
func (s *screen) manageWindows() {
	for {
		ev, xerr := s.conn.WaitForEvent()
		if ev == nil && xerr == nil {
			return
		}
		switch ev := ev.(type) {
		case xproto.MapNotifyEvent:
			if !ev.OverrideRedirect {
				s.fit(ev.Window)
				s.focusTop()
			}
		case xproto.SelectionRequestEvent:
			s.serveClipboard(ev)
		case xproto.UnmapNotifyEvent, xproto.DestroyNotifyEvent:
			s.focusTop()
		}
	}
}

// fit brings a window that hangs off the screen back onto it.
func (s *screen) fit(id xproto.Window) {
	g, err := xproto.GetGeometry(s.conn, xproto.Drawable(id)).Reply()
	if err != nil || g == nil {
		return
	}
	x, y, w, h := int(g.X), int(g.Y), int(g.Width), int(g.Height)
	sw, sh := s.size()
	nw, nh := min(w, sw), min(h, sh)
	// Chrome leaves out a pixel when it is to fill the screen.
	if w == sw-1 && h == sh-1 {
		nw, nh = sw, sh
	}
	nx, ny := max(0, min(x, sw-nw)), max(0, min(y, sh-nh))
	if nx == x && ny == y && nw == w && nh == h {
		return
	}
	s.place(id, nx, ny, nw, nh)
}

func (s *screen) place(id xproto.Window, x, y, w, h int) {
	xproto.ConfigureWindow(s.conn, id,
		xproto.ConfigWindowX|xproto.ConfigWindowY|xproto.ConfigWindowWidth|xproto.ConfigWindowHeight,
		[]uint32{uint32(x), uint32(y), uint32(w), uint32(h)})
}

func (s *screen) focusTop() {
	if ws := s.windows(); len(ws) > 0 {
		s.focus(ws[0].id)
	}
}

func (s *screen) focus(id xproto.Window) {
	_ = xproto.SetInputFocusChecked(s.conn, xproto.InputFocusPointerRoot, id, xproto.TimeCurrentTime).Check()
}

// focusAt raises and focuses the app window at a point, as a window manager
// does on a click. A menu there is left alone.
func (s *screen) focusAt(x, y int) {
	p, err := xproto.TranslateCoordinates(s.conn, s.root, s.root, int16(x), int16(y)).Reply()
	if err != nil || p == nil || p.Child == 0 {
		return
	}
	for i, w := range s.windows() {
		if w.id != p.Child {
			continue
		}
		if i > 0 {
			xproto.ConfigureWindow(s.conn, w.id, xproto.ConfigWindowStackMode, []uint32{xproto.StackModeAbove})
		}
		s.focus(w.id)
		return
	}
}

// --- input ---

func (s *screen) fake(kind, detail byte, x, y int) error {
	return xtest.FakeInputChecked(s.conn, kind, detail, 0, s.root, int16(x), int16(y), 0).Check()
}

func (s *screen) moveTo(x, y int) error { return s.fake(xproto.MotionNotify, 0, x, y) }

func (s *screen) press(button byte) error {
	return s.fake(xproto.ButtonPress, button, 0, 0)
}

func (s *screen) release(button byte) error {
	return s.fake(xproto.ButtonRelease, button, 0, 0)
}

func (s *screen) clickButton(button byte, count int, hold time.Duration) error {
	for i := 0; i < count; i++ {
		err := s.press(button)
		time.Sleep(hold)
		if err = errors.Join(err, s.release(button)); err != nil {
			return err
		}
		time.Sleep(stepGap)
	}
	return nil
}

// do performs a step; stop, unless nil, cuts a long one short.
func (s *screen) do(st Step, stop <-chan struct{}) error {
	count := max(st.Count, 1)
	button, _ := buttonCode(st.Button)
	switch st.Action {
	case "move":
		return s.moveTo(st.X, st.Y)
	case "click":
		if err := s.moveTo(st.X, st.Y); err != nil {
			return err
		}
		s.focusAt(st.X, st.Y)
		time.Sleep(stepGap)
		return s.clickButton(button, count, time.Duration(st.MS)*time.Millisecond)
	case "drag":
		if err := s.moveTo(st.X, st.Y); err != nil {
			return err
		}
		s.focusAt(st.X, st.Y)
		time.Sleep(stepGap)
		if err := s.press(button); err != nil {
			return err
		}
		// Apps start a drag only after seeing the pointer travel.
		const hops = 12
		var err error
		for i := 1; i <= hops && err == nil; i++ {
			time.Sleep(stepGap / 2)
			err = s.moveTo(st.X+(st.ToX-st.X)*i/hops, st.Y+(st.ToY-st.Y)*i/hops)
		}
		time.Sleep(stepGap)
		return errors.Join(err, s.release(button))
	case "scroll":
		if err := s.moveTo(st.X, st.Y); err != nil {
			return err
		}
		time.Sleep(stepGap)
		wheel := func(n int, back, forward byte) error {
			if n < 0 {
				return s.clickButton(back, -n, 0)
			}
			return s.clickButton(forward, n, 0)
		}
		return errors.Join(wheel(st.DY, 4, 5), wheel(st.DX, 6, 7))
	case "type":
		for _, r := range strings.ReplaceAll(st.Text, "\r\n", "\n") {
			if err := s.chord([]uint32{runeKeysym(r)}); err != nil {
				return err
			}
			select {
			case <-stop:
				return ErrClosed
			case <-time.After(keyGap):
			}
		}
		return nil
	case "key":
		syms, err := parseChord(st.Keys)
		if err != nil {
			return err
		}
		for i := 0; i < count; i++ {
			if err := s.chord(syms); err != nil {
				return err
			}
			time.Sleep(stepGap)
		}
		return nil
	}
	return fmt.Errorf("unknown action %q", st.Action)
}

// chord presses keys in order and releases them in reverse, always releasing
// whatever it pressed.
func (s *screen) chord(syms []uint32) (err error) {
	var codes []xproto.Keycode
	needShift, hasShift := false, false
	for _, sym := range syms {
		pos, err := s.keyFor(sym)
		if err != nil {
			return err
		}
		hasShift = hasShift || sym == symShift
		needShift = needShift || pos.shift
		codes = append(codes, pos.code)
	}
	if needShift && !hasShift {
		pos, err := s.keyFor(symShift)
		if err != nil {
			return err
		}
		codes = append([]xproto.Keycode{pos.code}, codes...)
	}
	down := 0
	defer func() {
		for i := down - 1; i >= 0; i-- {
			err = errors.Join(err, s.fake(xproto.KeyRelease, byte(codes[i]), 0, 0))
		}
	}()
	for _, c := range codes {
		if err := s.fake(xproto.KeyPress, byte(c), 0, 0); err != nil {
			return err
		}
		down++
	}
	return nil
}

func (s *screen) loadKeymap() error {
	setup := xproto.Setup(s.conn)
	first, count := setup.MinKeycode, int(setup.MaxKeycode)-int(setup.MinKeycode)+1
	m, err := xproto.GetKeyboardMapping(s.conn, first, byte(count)).Reply()
	if err != nil {
		return err
	}
	s.perCode = int(m.KeysymsPerKeycode)
	s.keymap = map[uint32]keyPos{}
	for i := 0; i < count; i++ {
		code := first + xproto.Keycode(i)
		syms := m.Keysyms[i*s.perCode : (i+1)*s.perCode]
		empty := true
		for level, sym := range syms {
			if sym == 0 {
				continue
			}
			empty = false
			if level > 1 {
				continue // needs a modifier other than Shift
			}
			pos := keyPos{code, level == 1}
			// The plain position wins over a shifted one.
			if old, ok := s.keymap[uint32(sym)]; !ok || old.shift && !pos.shift {
				s.keymap[uint32(sym)] = pos
			}
		}
		if empty {
			s.spare = append(s.spare, code)
		}
	}
	return nil
}

// keyFor finds the key that types sym, putting it on a spare key if the
// keyboard layout has none.
func (s *screen) keyFor(sym uint32) (keyPos, error) {
	s.keyMu.Lock()
	defer s.keyMu.Unlock()
	if pos, ok := s.keymap[sym]; ok {
		return pos, nil
	}
	if len(s.spare) == 0 {
		return keyPos{}, fmt.Errorf("no key available to type %U", sym&0xffffff)
	}
	code := s.spare[s.next%len(s.spare)]
	s.next++
	for old, pos := range s.keymap {
		if pos.code == code {
			delete(s.keymap, old)
		}
	}
	syms := make([]xproto.Keysym, s.perCode)
	for i := range syms[:min(2, len(syms))] {
		syms[i] = xproto.Keysym(sym)
	}
	time.Sleep(stepGap) // let apps read earlier keys with the old layout
	if err := xproto.ChangeKeyboardMappingChecked(s.conn, 1, code, byte(s.perCode), syms).Check(); err != nil {
		return keyPos{}, err
	}
	time.Sleep(2 * stepGap) // and pick up the new one
	s.keymap[sym] = keyPos{code: code}
	return s.keymap[sym], nil
}
