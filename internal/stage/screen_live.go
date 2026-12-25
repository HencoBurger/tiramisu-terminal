//go:build linux

package stage

import (
	"errors"
	"sync"

	"github.com/jezek/xgb/xproto"
)

// live is what the user holds down, and has on the clipboard, on a screen they
// have taken over.
type live struct {
	button byte // 0 is none
	mods   []xproto.Keycode

	clipMu  sync.Mutex
	clipWin xproto.Window
	clip    string
}

func (s *screen) input(in Input) error {
	switch in.Kind {
	case InputMove:
		return s.moveTo(in.X, in.Y)
	case InputDown:
		button, err := buttonCode(in.Button)
		if err != nil {
			return err
		}
		if err := errors.Join(s.letGo(), s.moveTo(in.X, in.Y)); err != nil {
			return err
		}
		s.focusAt(in.X, in.Y)
		if in.Mods != "" {
			syms, err := parseChord(in.Mods)
			if err != nil {
				return err
			}
			for _, sym := range syms {
				pos, err := s.keyFor(sym)
				if err != nil {
					return err
				}
				if err := s.fake(xproto.KeyPress, byte(pos.code), 0, 0); err != nil {
					return err
				}
				s.live.mods = append(s.live.mods, pos.code)
			}
		}
		s.live.button = button
		return s.press(button)
	case InputUp:
		return errors.Join(s.moveTo(in.X, in.Y), s.letGo())
	case InputScroll:
		return s.do(Step{Action: "scroll", X: in.X, Y: in.Y, DX: in.DX, DY: in.DY}, nil)
	case InputKey:
		return s.do(Step{Action: "key", Keys: in.Keys}, nil)
	case InputText:
		return s.do(Step{Action: "type", Text: in.Text}, nil)
	case InputPaste:
		if err := s.setClipboard(in.Text); err != nil {
			return err
		}
		return s.do(Step{Action: "key", Keys: "ctrl+v"}, nil)
	}
	return errors.New("unknown input")
}

// letGo releases the mouse button and modifiers the user holds, if any.
func (s *screen) letGo() (err error) {
	if s.live.button != 0 {
		err = s.release(s.live.button)
		s.live.button = 0
	}
	for _, c := range s.live.mods {
		err = errors.Join(err, s.fake(xproto.KeyRelease, byte(c), 0, 0))
	}
	s.live.mods = nil
	return err
}

func (s *screen) atom(name string) xproto.Atom {
	if a, err := xproto.InternAtom(s.conn, false, uint16(len(name)), name).Reply(); err == nil && a != nil {
		return a.Atom
	}
	return 0
}

// setClipboard offers text to the apps on the screen, which ask for it when
// they paste (see serveClipboard).
func (s *screen) setClipboard(text string) error {
	s.live.clipMu.Lock()
	defer s.live.clipMu.Unlock()
	if s.live.clipWin == 0 {
		win, err := xproto.NewWindowId(s.conn)
		if err != nil {
			return err
		}
		if err := xproto.CreateWindowChecked(s.conn, 0, win, s.root, 0, 0, 1, 1, 0,
			xproto.WindowClassInputOnly, 0, 0, nil).Check(); err != nil {
			return err
		}
		s.live.clipWin = win
	}
	s.live.clip = text
	return xproto.SetSelectionOwnerChecked(s.conn, s.live.clipWin, s.atom("CLIPBOARD"), xproto.TimeCurrentTime).Check()
}

// clearClipboard takes back what setClipboard offered. What an app on the
// screen copied itself stays.
func (s *screen) clearClipboard() {
	s.live.clipMu.Lock()
	defer s.live.clipMu.Unlock()
	if s.live.clipWin != 0 {
		// The selection goes with the window.
		_ = xproto.DestroyWindowChecked(s.conn, s.live.clipWin).Check()
		s.live.clipWin, s.live.clip = 0, ""
	}
}

func (s *screen) serveClipboard(ev xproto.SelectionRequestEvent) {
	s.live.clipMu.Lock()
	ours, text := ev.Owner == s.live.clipWin, s.live.clip
	s.live.clipMu.Unlock()
	answer := xproto.SelectionNotifyEvent{
		Time: ev.Time, Requestor: ev.Requestor, Selection: ev.Selection, Target: ev.Target,
	}
	prop := ev.Property
	if prop == 0 {
		prop = ev.Target // clients of old
	}
	put := func(typ xproto.Atom, format byte, n int, data []byte) {
		if xproto.ChangePropertyChecked(s.conn, xproto.PropModeReplace, ev.Requestor, prop, typ, format, uint32(n), data).Check() == nil {
			answer.Property = prop
		}
	}
	utf8, targets := s.atom("UTF8_STRING"), s.atom("TARGETS")
	kinds := []xproto.Atom{utf8, s.atom("text/plain;charset=utf-8")}
	if ours {
		switch ev.Target {
		case targets:
			var data []byte
			all := append([]xproto.Atom{targets}, kinds...)
			for _, a := range all {
				data = append(data, byte(a), byte(a>>8), byte(a>>16), byte(a>>24))
			}
			put(xproto.AtomAtom, 32, len(all), data)
		case kinds[0], kinds[1]:
			put(ev.Target, 8, len(text), []byte(text))
		}
	}
	xproto.SendEvent(s.conn, false, ev.Requestor, 0, string(answer.Bytes()))
}
