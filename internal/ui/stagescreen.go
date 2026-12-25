package ui

import (
	"image"
	"math"
	"strings"
	"sync"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/canvas"
	"fyne.io/fyne/v2/driver/desktop"
	"fyne.io/fyne/v2/widget"

	"tiramisu/internal/stage"
)

// stageScreen shows a stage's screen. While the user has the stage, it passes
// their mouse and keyboard on to it, all of it: like in a terminal, shortcuts
// belong to what has the focus.
type stageScreen struct {
	widget.BaseWidget
	img *canvas.Image

	// All below are for the UI goroutine only.
	w, h   int // the stage's size
	hands  *inputQueue
	held   string // the mouse button that is down
	shift  bool
	scroll fyne.Delta // not yet passed on: less than a notch
	pasted string     // what the stage's clipboard has from the user's
}

var (
	_ desktop.Mouseable = (*stageScreen)(nil)
	_ desktop.Hoverable = (*stageScreen)(nil)
	_ desktop.Keyable   = (*stageScreen)(nil)
	_ fyne.Draggable    = (*stageScreen)(nil)
	_ fyne.Scrollable   = (*stageScreen)(nil)
	_ fyne.Shortcutable = (*stageScreen)(nil)
	_ fyne.Tabbable     = (*stageScreen)(nil)
)

func newStageScreen() *stageScreen {
	s := &stageScreen{img: canvas.NewImageFromImage(nil)}
	s.img.FillMode = canvas.ImageFillContain
	s.ExtendBaseWidget(s)
	return s
}

func (s *stageScreen) CreateRenderer() fyne.WidgetRenderer { return widget.NewSimpleRenderer(s.img) }

func (s *stageScreen) show(img image.Image) {
	s.img.Image = img
	s.img.Refresh()
}

// begin passes the user's input to send, until end.
func (s *stageScreen) begin(send func(stage.Input)) {
	if s.hands == nil {
		s.hands = newInputQueue(send)
		s.held, s.shift, s.scroll, s.pasted = "", false, fyne.Delta{}, ""
	}
}

// end stops that; then runs once everything has been passed on.
func (s *stageScreen) end(then func()) {
	if s.hands != nil {
		s.hands.finish(then)
		s.hands = nil
	} else {
		go then()
	}
}

func (s *stageScreen) push(in stage.Input) {
	if s.hands != nil {
		s.hands.push(in)
	}
}

// at maps a place on the widget to the stage; inside is false next to the
// picture, where the nearest place on it is given.
func (s *stageScreen) at(p fyne.Position) (x, y int, inside bool) {
	if s.w <= 0 || s.h <= 0 {
		return 0, 0, false
	}
	size := s.Size()
	scale := min(size.Width/float32(s.w), size.Height/float32(s.h))
	if scale <= 0 {
		return 0, 0, false
	}
	x = int(math.Floor(float64((p.X - (size.Width-float32(s.w)*scale)/2) / scale)))
	y = int(math.Floor(float64((p.Y - (size.Height-float32(s.h)*scale)/2) / scale)))
	inside = x >= 0 && y >= 0 && x < s.w && y < s.h
	return max(0, min(x, s.w-1)), max(0, min(y, s.h-1)), inside
}

func (s *stageScreen) MouseDown(ev *desktop.MouseEvent) {
	if s.hands == nil {
		return
	}
	if c := fyne.CurrentApp().Driver().CanvasForObject(s); c != nil {
		c.Focus(s)
	}
	x, y, inside := s.at(ev.Position)
	button := map[desktop.MouseButton]string{
		desktop.MouseButtonPrimary: "left", desktop.MouseButtonSecondary: "right", desktop.MouseButtonTertiary: "middle",
	}[ev.Button]
	if !inside || button == "" {
		return
	}
	s.held = button
	s.push(stage.Input{Kind: stage.InputDown, X: x, Y: y, Button: button, Mods: chordOf(ev.Modifier, "")})
}

func (s *stageScreen) MouseUp(ev *desktop.MouseEvent) {
	if s.held != "" {
		x, y, _ := s.at(ev.Position)
		s.held = ""
		s.push(stage.Input{Kind: stage.InputUp, X: x, Y: y})
	}
}

func (s *stageScreen) moved(p fyne.Position) {
	if x, y, inside := s.at(p); inside || s.held != "" {
		s.push(stage.Input{Kind: stage.InputMove, X: x, Y: y})
	}
}

func (s *stageScreen) MouseIn(ev *desktop.MouseEvent)    { s.moved(ev.Position) }
func (s *stageScreen) MouseMoved(ev *desktop.MouseEvent) { s.moved(ev.Position) }
func (s *stageScreen) MouseOut()                         {}
func (s *stageScreen) Dragged(ev *fyne.DragEvent)        { s.moved(ev.Position) }

// DragEnd comes without a MouseUp when the button is let go outside.
func (s *stageScreen) DragEnd() {
	if s.held != "" {
		s.held = ""
		s.push(stage.Input{Kind: stage.InputUp, X: -1})
	}
}

const scrollNotch = 25 // what Fyne reports for one notch of the wheel

func (s *stageScreen) Scrolled(ev *fyne.ScrollEvent) {
	x, y, inside := s.at(ev.Position)
	if s.hands == nil || !inside {
		return
	}
	s.scroll = fyne.NewDelta(s.scroll.DX+ev.Scrolled.DX, s.scroll.DY+ev.Scrolled.DY)
	dx, dy := int(s.scroll.DX/scrollNotch), int(s.scroll.DY/scrollNotch)
	s.scroll = fyne.NewDelta(s.scroll.DX-float32(dx*scrollNotch), s.scroll.DY-float32(dy*scrollNotch))
	if dx != 0 || dy != 0 {
		s.push(stage.Input{Kind: stage.InputScroll, X: x, Y: y, DX: -dx, DY: -dy})
	}
}

func (s *stageScreen) FocusGained()     {}
func (s *stageScreen) FocusLost()       { s.shift = false }
func (s *stageScreen) AcceptsTab() bool { return s.hands != nil }

func (s *stageScreen) KeyDown(k *fyne.KeyEvent) { s.trackShift(k.Name, true) }
func (s *stageScreen) KeyUp(k *fyne.KeyEvent)   { s.trackShift(k.Name, false) }

func (s *stageScreen) trackShift(name fyne.KeyName, down bool) {
	if name == desktop.KeyShiftLeft || name == desktop.KeyShiftRight {
		s.shift = down
	}
}

func (s *stageScreen) TypedRune(r rune) { s.push(stage.Input{Kind: stage.InputText, Text: string(r)}) }

// stageKeys are the keys that type nothing, by their name on a stage. The
// others arrive as runes, or in a shortcut.
var stageKeys = map[fyne.KeyName]string{
	fyne.KeyReturn: "return", fyne.KeyEnter: "return", fyne.KeyTab: "tab", fyne.KeyEscape: "escape",
	fyne.KeyBackspace: "backspace", fyne.KeyDelete: "delete", fyne.KeyInsert: "insert",
	fyne.KeyLeft: "left", fyne.KeyRight: "right", fyne.KeyUp: "up", fyne.KeyDown: "down",
	fyne.KeyHome: "home", fyne.KeyEnd: "end", fyne.KeyPageUp: "pageup", fyne.KeyPageDown: "pagedown",
	fyne.KeyF1: "f1", fyne.KeyF2: "f2", fyne.KeyF3: "f3", fyne.KeyF4: "f4", fyne.KeyF5: "f5", fyne.KeyF6: "f6",
	fyne.KeyF7: "f7", fyne.KeyF8: "f8", fyne.KeyF9: "f9", fyne.KeyF10: "f10", fyne.KeyF11: "f11", fyne.KeyF12: "f12",
}

func (s *stageScreen) TypedKey(k *fyne.KeyEvent) {
	if key := stageKeys[k.Name]; key != "" {
		if s.shift {
			key = "shift+" + key
		}
		s.push(stage.Input{Kind: stage.InputKey, Keys: key})
	}
}

func (s *stageScreen) TypedShortcut(sc fyne.Shortcut) {
	key := func(chord string) { s.push(stage.Input{Kind: stage.InputKey, Keys: chord}) }
	switch sc := sc.(type) {
	case *fyne.ShortcutPaste:
		// Theirs, unless it is there already: they may have copied something
		// on the stage since.
		if text := fyne.CurrentApp().Clipboard().Content(); text != "" && text != s.pasted {
			s.pasted = text
			s.push(stage.Input{Kind: stage.InputPaste, Text: text})
			return
		}
		key("ctrl+v")
	case *fyne.ShortcutCopy:
		key("ctrl+c")
	case *fyne.ShortcutCut:
		key("ctrl+x")
	case *fyne.ShortcutSelectAll:
		key("ctrl+a")
	case *fyne.ShortcutUndo:
		key("ctrl+z")
	case *fyne.ShortcutRedo:
		key("ctrl+y")
	case *desktop.CustomShortcut:
		if chord := chordOf(sc.Modifier, sc.KeyName); chord != "" {
			key(chord)
		}
	}
}

// chordOf writes modifiers and a key, which may be "", as a stage reads them.
func chordOf(mod fyne.KeyModifier, key fyne.KeyName) string {
	var parts []string
	for _, m := range []struct {
		bit  fyne.KeyModifier
		name string
	}{{fyne.KeyModifierControl, "ctrl"}, {fyne.KeyModifierAlt, "alt"}, {fyne.KeyModifierSuper, "super"}, {fyne.KeyModifierShift, "shift"}} {
		if mod&m.bit != 0 {
			parts = append(parts, m.name)
		}
	}
	switch name := stageKeys[key]; {
	case key == "":
	case name != "":
		parts = append(parts, name)
	case key == fyne.KeySpace:
		parts = append(parts, "space")
	case key == fyne.KeyPlus:
		parts = append(parts, "plus")
	case len(key) == 1:
		parts = append(parts, strings.ToLower(string(key)))
	default:
		return "" // a modifier by itself, or a key a stage doesn't know
	}
	return strings.Join(parts, "+")
}

// inputQueue passes input on in order without holding up the UI. Moves and
// scrolls that a slow stage hasn't got to yet are merged.
type inputQueue struct {
	mu    sync.Mutex
	ready *sync.Cond
	items []stage.Input
	last  stage.Input // the latest place of the pointer
	done  func()      // set by finish
}

func newInputQueue(send func(stage.Input)) *inputQueue {
	q := &inputQueue{}
	q.ready = sync.NewCond(&q.mu)
	go func() {
		for {
			q.mu.Lock()
			for len(q.items) == 0 && q.done == nil {
				q.ready.Wait()
			}
			if len(q.items) == 0 {
				done := q.done
				q.mu.Unlock()
				done()
				return
			}
			in := q.items[0]
			q.items = q.items[1:]
			q.mu.Unlock()
			send(in)
		}
	}()
	return q
}

func (q *inputQueue) push(in stage.Input) {
	q.mu.Lock()
	defer q.mu.Unlock()
	if in.Kind == stage.InputUp && in.X < 0 {
		in.X, in.Y = q.last.X, q.last.Y
	}
	switch in.Kind {
	case stage.InputMove, stage.InputDown, stage.InputUp, stage.InputScroll:
		q.last = in
	}
	if n := len(q.items); n > 0 && q.items[n-1].Kind == in.Kind {
		switch prev := &q.items[n-1]; in.Kind {
		case stage.InputMove:
			*prev = in
			return
		case stage.InputScroll:
			in.DX, in.DY = in.DX+prev.DX, in.DY+prev.DY
			if max(in.DX, -in.DX, in.DY, -in.DY) <= 10 {
				*prev = in
			}
			return
		case stage.InputText:
			prev.Text += in.Text
			return
		}
	}
	q.items = append(q.items, in)
	q.ready.Signal()
}

func (q *inputQueue) finish(then func()) {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.done = then
	q.ready.Signal()
}
