// Package stage gives an AI session a private screen with an app on it, plus
// eyes (screen capture) and hands (mouse or touch, and keyboard). The screen is
// a virtual X display for desktop apps and web pages, or an Android emulator
// without a window.
//
// A stage never touches the user's own desktop, nor a phone or emulator that it
// didn't start itself. It is not a sandbox: what runs on the host still runs as
// the user, with the user's files and network.
package stage

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"image"
	"image/png"
	"os"
	"strings"
	"sync"
	"time"
)

const (
	defaultWidth  = 1280
	defaultHeight = 800
	minSide       = 320
	maxWidth      = 1920
	maxHeight     = 1200

	defaultOpenTimeout = 30 * time.Second
	serverOpenTimeout  = time.Minute
	androidOpenTimeout = 3 * time.Minute
	maxOpenTimeout     = 15 * time.Minute // it may include a build

	// The picture must hold still for settleQuiet to count as settled; that is
	// shorter than a text cursor's blink, so a blinking cursor still settles.
	settleQuiet = 300 * time.Millisecond
	settlePoll  = 75 * time.Millisecond
	settleMax   = 5 * time.Second
	drawMax     = 5 * time.Second // for a new window to show something

	stepGap  = 30 * time.Millisecond // between input events that apps tell apart
	maxSteps = 50
	maxWait  = 30 * time.Second
	maxHold  = 10 * time.Second
	maxLog   = 256 * 1024
)

// ErrClosed is returned by calls on a stage that has been closed.
var ErrClosed = errors.New("the stage is closed")

// Stage is an open stage. Its methods may be called from any goroutine.
type Stage interface {
	Title() string // what is on it, for people
	// Size is the size of a Capture, and the space Step coordinates are in.
	Size() (w, h int)
	// Done is closed once the stage is gone and everything on it has ended.
	Done() <-chan struct{}
	// Closed reports whether the stage is closed or closing.
	Closed() bool
	// Capture takes a picture of the screen as it is now.
	Capture() (*Frame, error)
	// Look waits for the picture to hold still, up to a limit, and returns it.
	Look() (f *Frame, settled bool, err error)
	// Zoom returns part of the screen as a PNG, as sharp as the stage can: from
	// f, or from a new capture at full resolution.
	Zoom(f *Frame, r image.Rectangle) ([]byte, error)
	// Elements lists what is on the screen as text, with coordinates.
	Elements() (string, error)
	// Act performs the steps in order, until ctx ends. Nothing runs unless every
	// step is valid.
	Act(ctx context.Context, steps []Step) error
	// Input passes on what the user does, once an Act under way is done.
	Input(in Input) error
	// LetGo ends the user's turn: it releases what they still hold down and
	// clears what they had on the stage's clipboard from their own.
	LetGo()
	// Logs returns the last lines the app printed.
	Logs(lines int) string
	// NewLogs returns the end of what the app printed since the last call.
	NewLogs(lines int) string
	// Status describes the app and its windows in a few lines.
	Status() string
	// Close ends the stage and returns when everything on it is gone.
	Close()
}

// Options says what to put on a new stage.
type Options struct {
	Command string        // run by /bin/sh -c; optional with AVD or URL
	WorkDir string        // "" is the current directory
	Env     []string      // base environment; the stage overrides the display variables
	Width   int           // 0 is the default size
	Height  int           //
	Timeout time.Duration // how long to wait for the first window; 0 is the default
	// URL is a web page to open in a browser with a new profile. Command, if
	// set, is then the server for it, and is ended with the stage.
	URL  string
	Dark bool // what the page is told of the user's taste in colours
	// AVD names an Android emulator to open instead of a desktop display. Its
	// saved state is left alone unless Keep is set.
	AVD  string
	Keep bool
	// OnProcess, if set, is told about each process the stage starts.
	OnProcess func(pid int)
}

func (o *Options) normalize() error {
	if o.Env == nil {
		o.Env = os.Environ()
	}
	if o.URL != "" {
		if o.AVD != "" {
			return errors.New("give either url or android, not both")
		}
		u, err := webURL(o.URL)
		if err != nil {
			return err
		}
		if o.URL = u; o.Command != "" && !strings.HasPrefix(u, "http") {
			return errors.New("a command to serve the page needs an http address")
		}
	}
	if o.Timeout <= 0 {
		o.Timeout = defaultOpenTimeout
		if o.URL != "" && o.Command != "" {
			o.Timeout = serverOpenTimeout
		}
		if o.AVD != "" {
			o.Timeout = androidOpenTimeout
		}
	}
	o.Timeout = min(o.Timeout, maxOpenTimeout)
	if o.AVD != "" {
		return nil // it has a size of its own, and is of use without a command
	}
	if strings.TrimSpace(o.Command) == "" && o.URL == "" {
		return errors.New("command is required")
	}
	if o.Width == 0 {
		o.Width = defaultWidth
	}
	if o.Height == 0 {
		o.Height = defaultHeight
	}
	return checkSize(o.Width, o.Height)
}

func checkSize(w, h int) error {
	if w < minSide || w > maxWidth || h < minSide || h > maxHeight {
		return fmt.Errorf("size %dx%d is out of range (%dx%d to %dx%d)", w, h, minSide, minSide, maxWidth, maxHeight)
	}
	return nil
}

// FitSize brings a size within what Resize takes.
func FitSize(w, h int) (int, int) {
	return max(minSide, min(w, maxWidth)), max(minSide, min(h, maxHeight))
}

// Step is one input action.
type Step struct {
	Action string `json:"action"` // click, move, drag, scroll, type, key, wait, resize; goto for web pages
	X      int    `json:"x"`
	Y      int    `json:"y"`
	ToX    int    `json:"to_x"`
	ToY    int    `json:"to_y"`
	Button string `json:"button"` // left (default), middle, right
	Count  int    `json:"count"`  // clicks, or presses of a key
	DX     int    `json:"dx"`     // wheel notches, right is positive
	DY     int    `json:"dy"`     // wheel notches, down is positive
	Text   string `json:"text"`
	// Secret names what to type instead of Text. Filling that in is up to the
	// caller, which also sets Private.
	Secret  string   `json:"secret"`
	Private *Private `json:"-"`
	Keys    string   `json:"keys"`  // a chord such as "ctrl+shift+t"
	URL     string   `json:"url"`   // goto
	MS      int      `json:"ms"`    // wait; click: how long to hold it
	Width   int      `json:"width"` // resize; 0 leaves it
	Height  int      `json:"height"`
}

// check rejects a step before any step of its batch has run.
func (st Step) check(w, h int) error {
	inside := func(x, y int) error {
		if x < 0 || y < 0 || x >= w || y >= h {
			return fmt.Errorf("(%d,%d) is outside the %dx%d screen", x, y, w, h)
		}
		return nil
	}
	if st.Count < 0 || st.Count > 100 {
		return errors.New("count must be between 1 and 100")
	}
	switch st.Action {
	case "click":
		if _, err := buttonCode(st.Button); err != nil {
			return err
		}
		if st.MS < 0 || time.Duration(st.MS)*time.Millisecond > maxHold {
			return fmt.Errorf("a click can be held for at most %d ms", maxHold.Milliseconds())
		}
		return inside(st.X, st.Y)
	case "move":
		return inside(st.X, st.Y)
	case "drag":
		if _, err := buttonCode(st.Button); err != nil {
			return err
		}
		return errors.Join(inside(st.X, st.Y), inside(st.ToX, st.ToY))
	case "scroll":
		if st.DX == 0 && st.DY == 0 {
			return errors.New("scroll needs dx or dy")
		}
		if max(st.DX, -st.DX, st.DY, -st.DY) > 100 {
			return errors.New("scroll is limited to 100 notches")
		}
		return inside(st.X, st.Y)
	case "type":
		if st.Text == "" {
			return errors.New("type needs text")
		}
		if len(st.Text) > 10000 {
			return errors.New("text is limited to 10000 bytes")
		}
		return nil
	case "key":
		_, err := parseChord(st.Keys)
		return err
	case "wait":
		if st.MS <= 0 || time.Duration(st.MS)*time.Millisecond > maxWait {
			return fmt.Errorf("wait needs ms between 1 and %d", maxWait.Milliseconds())
		}
		return nil
	}
	if st.Action == "goto" {
		return errors.New("goto is for a stage opened with url")
	}
	if st.Action == "resize" {
		return errors.New("resize is for web pages and desktop apps; a phone can be turned with the key rotate")
	}
	return fmt.Errorf("unknown action %q", st.Action)
}

// runSteps checks all steps, then performs them with do.
func runSteps(ctx context.Context, steps []Step, check, do func(Step) error) error {
	if len(steps) == 0 || len(steps) > maxSteps {
		return fmt.Errorf("give between 1 and %d steps", maxSteps)
	}
	for i, st := range steps {
		if err := check(st); err != nil {
			return fmt.Errorf("step %d: %w (nothing was done)", i+1, err)
		}
	}
	watch := watcher(ctx)
	for i, st := range steps {
		if ctx.Err() != nil {
			return ErrClosed
		}
		watch(st)
		pause := stepGap
		if st.Action == "wait" {
			pause = time.Duration(st.MS) * time.Millisecond
		} else if err := do(st); err != nil {
			return fmt.Errorf("step %d: %w", i+1, err)
		}
		if !sleep(ctx, pause) {
			return ErrClosed
		}
	}
	return nil
}

// sleep pauses, and reports false if ctx ended meanwhile.
func sleep(ctx context.Context, d time.Duration) bool {
	select {
	case <-time.After(d):
		return true
	case <-ctx.Done():
		return false
	}
}

// turn derives a context for one Act: it ends with the stage's or the call's.
func turn(stage, call context.Context) (context.Context, func()) {
	ctx, cancel := context.WithCancel(WatchSteps(stage, watcher(call)))
	stop := context.AfterFunc(call, cancel)
	return ctx, func() { stop(); cancel() }
}

func buttonCode(name string) (byte, error) {
	switch name {
	case "", "left":
		return 1, nil
	case "middle":
		return 2, nil
	case "right":
		return 3, nil
	}
	return 0, fmt.Errorf("unknown button %q", name)
}

// Frame is one capture of the screen, four bytes per pixel.
type Frame struct {
	W, H int
	pix  []byte
	rgba bool // the byte order: RGBA from the emulator, BGRX from X
}

// FrameOf makes a Frame of a picture that came from elsewhere, which has to
// start at (0,0).
func FrameOf(img *image.RGBA) *Frame {
	return &Frame{W: img.Rect.Dx(), H: img.Rect.Dy(), pix: img.Pix, rgba: true}
}

// Same reports whether two captures show the same picture.
func (f *Frame) Same(o *Frame) bool {
	return f != nil && o != nil && f.W == o.W && f.H == o.H && bytes.Equal(f.pix, o.pix)
}

// black reports whether nothing has been drawn.
func (f *Frame) black() bool {
	for i := 0; i+3 < len(f.pix); i += 4 {
		if f.pix[i]|f.pix[i+1]|f.pix[i+2] != 0 {
			return false
		}
	}
	return true
}

// Image converts the capture to an image.
func (f *Frame) Image() *image.RGBA {
	img := image.NewRGBA(image.Rect(0, 0, f.W, f.H))
	r, b := 2, 0
	if f.rgba {
		r, b = 0, 2
	}
	for i := 0; i+3 < len(f.pix) && i+3 < len(img.Pix); i += 4 {
		img.Pix[i], img.Pix[i+1], img.Pix[i+2], img.Pix[i+3] = f.pix[i+r], f.pix[i+1], f.pix[i+b], 0xff
	}
	return img
}

// PNG encodes the capture, cropped to r unless r is empty.
func (f *Frame) PNG(r image.Rectangle) ([]byte, error) {
	var img image.Image = f.Image()
	if !r.Empty() {
		r = r.Intersect(img.Bounds())
		if r.Empty() {
			return nil, fmt.Errorf("the region is outside the %dx%d screen", f.W, f.H)
		}
		img = img.(*image.RGBA).SubImage(r)
	}
	var b bytes.Buffer
	enc := png.Encoder{CompressionLevel: png.BestSpeed}
	err := enc.Encode(&b, img)
	return b.Bytes(), err
}

// settleFrames captures until the picture holds still for a while or limit
// passes, and returns the last capture and whether it held still.
func settleFrames(ctx context.Context, quiet, limit time.Duration, capture func() (*Frame, error)) (*Frame, bool, error) {
	last, err := capture()
	if err != nil {
		return nil, false, err
	}
	start := time.Now()
	still := start
	tick := time.NewTicker(settlePoll)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil, false, ErrClosed
		case <-tick.C:
		}
		f, err := capture()
		if err != nil {
			return nil, false, err
		}
		now := time.Now()
		if !f.Same(last) {
			last, still = f, now
		}
		if now.Sub(still) >= quiet {
			return last, true, nil
		}
		if now.Sub(start) >= limit {
			return last, false, nil
		}
	}
}

// logBuffer keeps the tail of the app's output and what has been reported.
type logBuffer struct {
	mu    sync.Mutex
	buf   []byte
	fresh int // bytes at the end of buf not yet handed out by takeNew
}

func (l *logBuffer) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.buf = append(l.buf, p...)
	if n := len(l.buf) - maxLog; n > 0 {
		l.buf = append([]byte(nil), l.buf[n:]...)
	}
	l.fresh = min(l.fresh+len(p), len(l.buf))
	return len(p), nil
}

func (l *logBuffer) tail(lines int) string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return lastLines(string(l.buf), lines)
}

// takeNew returns the end of what was written since the previous call.
func (l *logBuffer) takeNew(lines int) string {
	l.mu.Lock()
	defer l.mu.Unlock()
	s := string(l.buf[len(l.buf)-l.fresh:])
	l.fresh = 0
	return lastLines(s, lines)
}

func lastLines(s string, n int) string {
	s = strings.TrimRight(strings.ToValidUTF8(s, "?"), "\n")
	parts := strings.Split(s, "\n")
	if len(parts) > n {
		parts = parts[len(parts)-n:]
	}
	return strings.Join(parts, "\n")
}
