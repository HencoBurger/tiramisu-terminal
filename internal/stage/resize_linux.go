package stage

import (
	"errors"
	"fmt"
	"net"
	"sync"

	"github.com/jezek/xgb"
	"github.com/jezek/xgb/randr"
	"github.com/jezek/xgb/xproto"
)

var randrReady struct {
	sync.Mutex
	done bool
}

// connect opens a connection that can use RandR. Its Init writes to tables
// shared by all connections, which read them unguarded, so that is done once,
// before there is a second connection. The numbers in them are the same for
// every Xvfb.
func connect(nc net.Conn, cookieHex string) (*xgb.Conn, error) {
	r := &randrReady
	r.Lock()
	if !r.done {
		defer r.Unlock()
		conn, err := xgb.NewConnNetWithCookieHex(nc, cookieHex)
		if err == nil {
			if err = randr.Init(conn); err != nil {
				conn.Close()
				return nil, err
			}
			r.done = true
		}
		return conn, err
	}
	r.Unlock()
	conn, err := xgb.NewConnNetWithCookieHex(nc, cookieHex)
	if err != nil {
		return nil, err
	}
	const name = "RANDR"
	ext, err := xproto.QueryExtension(conn, uint16(len(name)), name).Reply()
	if err == nil && !ext.Present {
		err = errors.New("the display can't be resized")
	}
	if err != nil {
		conn.Close()
		return nil, err
	}
	conn.ExtLock.Lock()
	conn.Extensions[name] = ext.MajorOpcode
	conn.ExtLock.Unlock()
	return conn, nil
}

// size is the size of the display now.
func (s *screen) size() (w, h int) {
	s.sizeMu.RLock()
	defer s.sizeMu.RUnlock()
	return s.w, s.h
}

// resize changes the size of the display, as if another monitor were plugged
// in, and has the windows that fill it do so again. The server can't go beyond
// the size it was started with.
func (s *screen) resize(w, h int) error {
	s.sizeMu.Lock()
	oldW, oldH := s.w, s.h
	if w == oldW && h == oldH {
		s.sizeMu.Unlock()
		return nil
	}
	err := s.setMode(w, h)
	if err == nil {
		s.w, s.h = w, h
	}
	s.sizeMu.Unlock()
	if err != nil {
		return fmt.Errorf("the display could not be resized: %w", err)
	}
	for _, win := range s.windows() {
		if win.x <= 0 && win.y <= 0 && win.x+win.w >= oldW && win.y+win.h >= oldH {
			s.place(win.id, 0, 0, w, h)
		} else {
			s.fit(win.id)
		}
	}
	return nil
}

func (s *screen) setMode(w, h int) error {
	res, err := randr.GetScreenResources(s.conn, s.root).Reply()
	if err != nil {
		return err
	}
	if len(res.Crtcs) == 0 || len(res.Outputs) == 0 {
		return errors.New("it has no monitor")
	}
	crtc, output := res.Crtcs[0], res.Outputs[0]
	var mode randr.Mode
	for _, m := range res.Modes {
		if int(m.Width) == w && int(m.Height) == h {
			mode = randr.Mode(m.Id)
		}
	}
	if mode == 0 {
		name := fmt.Sprintf("%dx%d", w, h)
		made, err := randr.CreateMode(s.conn, s.root, randr.ModeInfo{
			Width: uint16(w), Height: uint16(h), DotClock: uint32(w * h * 60), Htotal: uint16(w), Vtotal: uint16(h),
			HsyncStart: uint16(w), HsyncEnd: uint16(w), VsyncStart: uint16(h), VsyncEnd: uint16(h),
			NameLen: uint16(len(name)),
		}, name).Reply()
		if err != nil {
			return err
		}
		mode = made.Mode
		if err := randr.AddOutputModeChecked(s.conn, output, mode).Check(); err != nil {
			return err
		}
	}
	// Apps shouldn't see the moment without a monitor.
	xproto.GrabServer(s.conn)
	defer xproto.UngrabServer(s.conn)
	set := func(mode randr.Mode, outputs []randr.Output) error {
		r, err := randr.SetCrtcConfig(s.conn, crtc, 0, 0, 0, 0, mode, randr.RotationRotate0, outputs).Reply()
		if err == nil && r.Status != randr.SetConfigSuccess {
			err = fmt.Errorf("status %d", r.Status)
		}
		return err
	}
	if err := set(0, nil); err != nil {
		return err
	}
	const perInch = 96
	if err := randr.SetScreenSizeChecked(s.conn, s.root, uint16(w), uint16(h),
		uint32(w*254/perInch/10), uint32(h*254/perInch/10)).Check(); err != nil {
		return err
	}
	return set(mode, []randr.Output{output})
}
