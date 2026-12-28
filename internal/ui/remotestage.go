package ui

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"image"
	"image/draw"
	"image/jpeg"
	"sync"
	"time"

	"fyne.io/fyne/v2"

	"tiramisu/internal/app"
	"tiramisu/internal/remote"
	"tiramisu/internal/stage"
)

// A stage of another computer. Its pictures come as JPEGs, one after the other:
// the next is sent once an earlier one has arrived, so that a slow connection
// gives fewer pictures rather than old ones.

// The messages. To the viewer:
const (
	stageMsgState = 's' // stageState
	stageMsgFrame = 'f' // a JPEG
	stageMsgShot  = 'p' // a PNG; empty if it failed
	stageMsgError = 'e' // text: what the user asked for didn't work
)

// And from it:
const (
	stageMsgGot   = 'g' // a frame has arrived
	stageMsgInput = 'i' // stage.Input
	stageMsgDo    = 'd' // stageDo
)

type stageState struct {
	N         int // another one is another app; 0 is none
	Title     string
	W, H      int
	Phone     bool
	Resizable bool
	Control   app.StageControl
}

type stageDo struct {
	Op   string // take, back, stop, size, shot
	W, H int
}

// stageSource is where a stagePanel gets its stage from: the App, or another
// computer.
type stageSource interface {
	Stage(owner string) stage.Stage
	StageControl(owner string) app.StageControl
	StageTakeOver(owner string) error
	StageHandBack(owner string)
	StageInput(owner string, in stage.Input) error
	StageResize(owner string, w, h int) error
	StageScreenshot(owner string) (path string, copied bool, err error)
	StageReplayVersion(owner string) int
	StageClose(owner string)
	StageForget(owner string)
}

var _ stageSource = (*app.App)(nil)
var _ stageSource = (*farStages)(nil)

// --- on the computer the stage is on ---

const (
	framesUnderway = 2 // sent but not yet arrived
	sharpenAfter   = time.Second
	sharpQuality   = 85
)

// frameQuality is lower the longer a picture takes to arrive.
func frameQuality(took time.Duration) int {
	switch {
	case took < 150*time.Millisecond:
		return 80
	case took < 400*time.Millisecond:
		return 60
	}
	return 40
}

func (h remoteHost) serveStage(owner string) func(*remote.Channel) {
	a := h.ui.app
	return func(ch *remote.Channel) {
		got := make(chan struct{}, framesUnderway)
		go receiveStage(a, owner, ch, got)

		var sent stageState
		var last *stage.Frame
		var shown stage.Stage
		var starts []time.Time // of the frames under way
		var took time.Duration // for one to arrive, about
		var lastSent time.Time
		quality, n := 0, 0
		first := true
		for {
			s := a.Stage(owner)
			if s != shown {
				shown, last = s, nil
				n++
			}
			st := stageState{Control: a.StageControl(owner)}
			if s != nil {
				st.N, st.Title, st.Resizable = n, s.Title(), app.StageResizable(s)
				st.W, st.H = s.Size()
				if p, ok := s.(interface{ Phone() bool }); ok {
					st.Phone = p.Phone()
				}
			}
			if first || st != sent {
				if ch.SendJSON(stageMsgState, st) != nil {
					return
				}
				sent, first = st, false
			}
			if s != nil && len(starts) < framesUnderway {
				if f, err := s.Capture(); err == nil {
					same := f.Same(last)
					q := frameQuality(took)
					if same {
						q = sharpQuality // it holds still: worth a better one
					}
					if !same || quality < 80 && len(starts) == 0 && time.Since(lastSent) > sharpenAfter {
						var b bytes.Buffer
						if jpeg.Encode(&b, f.Image(), &jpeg.Options{Quality: q}) == nil {
							lastSent = time.Now()
							if ch.Send(stageMsgFrame, b.Bytes()) != nil {
								return
							}
							starts = append(starts, lastSent)
							last, quality = f, q
						}
					}
				}
			}
			pace := stageFrameInterval
			if st.Control.Taken {
				pace = stageHandsInterval
			}
			next := time.After(pace)
			for waiting := true; waiting; {
				select {
				case <-ch.Done():
					return
				case <-got:
					if len(starts) > 0 {
						took = (took + time.Since(starts[0])) / 2
						starts = starts[1:]
					}
				case <-next:
					waiting = false
				}
			}
		}
	}
}

// receiveStage does what the viewer asks for.
func receiveStage(a *app.App, owner string, ch *remote.Channel, got chan<- struct{}) {
	var held *stage.Input
	defer func() {
		if held != nil { // the connection was lost with a button down
			_ = a.StageInput(owner, stage.Input{Kind: stage.InputUp, X: held.X, Y: held.Y})
		}
	}()
	fail := func(what string, err error) {
		if err != nil {
			_ = ch.Send(stageMsgError, []byte(what+err.Error()))
		}
	}
	for {
		kind, data, err := ch.Receive()
		if err != nil {
			return
		}
		switch kind {
		case stageMsgGot:
			select {
			case got <- struct{}{}:
			case <-ch.Done():
			}
		case stageMsgInput:
			var in stage.Input
			if json.Unmarshal(data, &in) != nil {
				continue
			}
			switch in.Kind {
			case stage.InputDown, stage.InputMove:
				if held != nil || in.Kind == stage.InputDown {
					now := in
					held = &now
				}
			case stage.InputUp:
				held = nil
			}
			if err := a.StageInput(owner, in); err != nil {
				debugf("[stage] input from a device: %v", err)
			}
		case stageMsgDo:
			var do stageDo
			if json.Unmarshal(data, &do) != nil {
				continue
			}
			switch do.Op {
			case "take":
				fail("Not taken over: ", a.StageTakeOver(owner))
			case "back":
				a.StageHandBack(owner)
			case "stop":
				a.StageClose(owner)
			case "size":
				fail("Not resized: ", a.StageResize(owner, do.W, do.H))
			case "shot":
				go func() {
					var png []byte
					if s := a.Stage(owner); s != nil {
						png, _ = stage.Screenshot(s)
					}
					_ = ch.Send(stageMsgShot, png)
				}()
			}
		}
	}
}

// --- on the computer that watches ---

// farStages is the one stage of a tab of another computer. The owner that its
// methods get is of no use to it.
type farStages struct {
	link   *remote.Link
	tab    string
	status func(connected, ended bool, problem string)
	failed func(msg string)
	cancel context.CancelFunc // nil while not shown

	mu    sync.Mutex
	ch    *remote.Channel
	state stageState
	shown stage.Stage // a farStage, or nil
	frame *stage.Frame
	shots chan []byte
}

// farStage is as much of a stage as a stagePanel needs.
type farStage struct {
	stage.Stage // nil
	src         *farStages
	n           int
}

type farStageSized struct{ *farStage }

func (s *farStage) state() stageState {
	s.src.mu.Lock()
	defer s.src.mu.Unlock()
	return s.src.state
}
func (s *farStage) Title() string    { return s.state().Title }
func (s *farStage) Size() (w, h int) { st := s.state(); return st.W, st.H }
func (s *farStage) Phone() bool      { return s.state().Phone }

func (s *farStage) Capture() (*stage.Frame, error) {
	s.src.mu.Lock()
	defer s.src.mu.Unlock()
	if s.src.frame == nil || s.src.state.N != s.n {
		return nil, errors.New("no picture yet")
	}
	return s.src.frame, nil
}

func (s farStageSized) Resize(w, h int) error { return s.src.StageResize("", w, h) }

func (f *farStages) start() {
	if f.cancel != nil {
		return
	}
	var ctx context.Context
	ctx, f.cancel = context.WithCancel(context.Background())
	go f.link.Follow(ctx, f.tab, f.status, f.receive)
}

func (f *farStages) stop() {
	if f.cancel != nil {
		f.cancel()
		f.cancel = nil
	}
}

func (f *farStages) receive(ch *remote.Channel) {
	f.mu.Lock()
	f.ch = ch
	f.state.N = -1 // whatever is shown stays until the first state is here
	f.mu.Unlock()
	defer func() {
		f.mu.Lock()
		if f.ch == ch {
			f.ch = nil
		}
		f.mu.Unlock()
	}()
	for {
		kind, data, err := ch.Receive()
		if err != nil {
			return
		}
		switch kind {
		case stageMsgState:
			var st stageState
			if json.Unmarshal(data, &st) != nil {
				continue
			}
			f.mu.Lock()
			if st.N != f.state.N {
				f.shown, f.frame = nil, nil
				if s := (&farStage{src: f, n: st.N}); st.N != 0 && st.Resizable {
					f.shown = farStageSized{s}
				} else if st.N != 0 {
					f.shown = s
				}
			}
			f.state = st
			f.mu.Unlock()
		case stageMsgFrame:
			img, err := jpeg.Decode(bytes.NewReader(data))
			if err == nil {
				rgba := image.NewRGBA(image.Rect(0, 0, img.Bounds().Dx(), img.Bounds().Dy()))
				draw.Draw(rgba, rgba.Rect, img, img.Bounds().Min, draw.Src)
				f.mu.Lock()
				f.frame = stage.FrameOf(rgba)
				f.mu.Unlock()
			}
			if ch.Send(stageMsgGot, nil) != nil {
				return
			}
		case stageMsgShot:
			f.mu.Lock()
			if f.shots != nil {
				f.shots <- data
				f.shots = nil
			}
			f.mu.Unlock()
		case stageMsgError:
			f.failed(string(data))
		}
	}
}

var errFarAway = errors.New("the other computer can't be reached now")

func (f *farStages) send(kind byte, v any) error {
	f.mu.Lock()
	ch := f.ch
	f.mu.Unlock()
	if ch == nil {
		return errFarAway
	}
	return ch.SendJSON(kind, v)
}

func (f *farStages) Stage(string) stage.Stage {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.shown
}

func (f *farStages) StageControl(string) app.StageControl {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.state.Control
}

func (f *farStages) StageInput(_ string, in stage.Input) error { return f.send(stageMsgInput, in) }
func (f *farStages) StageTakeOver(string) error {
	return f.send(stageMsgDo, stageDo{Op: "take"})
}
func (f *farStages) StageHandBack(string) { _ = f.send(stageMsgDo, stageDo{Op: "back"}) }
func (f *farStages) StageClose(string)    { _ = f.send(stageMsgDo, stageDo{Op: "stop"}) }
func (f *farStages) StageResize(_ string, w, h int) error {
	return f.send(stageMsgDo, stageDo{Op: "size", W: w, H: h})
}

// StageScreenshot saves the picture on this computer.
func (f *farStages) StageScreenshot(string) (string, bool, error) {
	shots := make(chan []byte, 1)
	f.mu.Lock()
	f.shots = shots
	f.mu.Unlock()
	if err := f.send(stageMsgDo, stageDo{Op: "shot"}); err != nil {
		return "", false, err
	}
	select {
	case png := <-shots:
		if len(png) == 0 {
			return "", false, errors.New("no app is running on the stage")
		}
		return app.SaveScreenshot(png)
	case <-time.After(30 * time.Second):
		return "", false, errFarAway
	}
}

// What Claude did is only kept on the other computer.
func (f *farStages) StageReplayVersion(string) int { return 0 }
func (f *farStages) StageForget(string)            {}

// remoteStage is the body of a remotePanel with a stage. Pictures come only
// while it is shown.
type remoteStage struct {
	*stagePanel
	src *farStages
}

func newRemoteStage(u *UI, st *TabState, status func(connected, ended bool, problem string)) *remoteStage {
	r := &remoteStage{src: &farStages{link: st.Remote, tab: st.ID}}
	r.stagePanel = newStagePanelOn(u, st.ID, r.src)
	r.again.Hide()
	r.src.failed = func(msg string) { u.do(func() { r.say(msg) }) }
	r.src.status = func(connected, ended bool, problem string) {
		status(connected, ended, problem)
		u.do(r.refreshControl) // what was asked for may have got lost
	}
	return r
}

func (r *remoteStage) Object() fyne.CanvasObject { return r.root }
func (r *remoteStage) show()                     { r.src.start(); r.onShow() }
func (r *remoteStage) hide()                     { r.onHide(); r.src.stop() }
func (r *remoteStage) close() {
	r.hide()
	r.screen.end(func() {})
}
