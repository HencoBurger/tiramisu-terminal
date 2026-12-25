// Package stage gives an AI session a private screen: a virtual X display with
// one app on it, plus eyes (screen capture) and hands (mouse and keyboard).
//
// A stage never touches the user's own desktop: the display, its auth cookie
// and the app's D-Bus session are the stage's own. It is not a sandbox — the
// app still runs as the user, with the user's files and network.
package stage

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"image"
	"image/png"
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
	maxOpenTimeout     = 5 * time.Minute

	// The picture must hold still for settleQuiet to count as settled; that is
	// shorter than a text cursor's blink, so a blinking cursor still settles.
	settleQuiet = 300 * time.Millisecond
	settlePoll  = 75 * time.Millisecond
	settleMax   = 5 * time.Second
	drawMax     = 5 * time.Second // for a new window to show something

	maxSteps = 50
	maxWait  = 30 * time.Second
	maxLog   = 256 * 1024
)

// ErrClosed is returned by calls on a stage that has been closed.
var ErrClosed = errors.New("the stage is closed")

// Options says what to put on a new stage.
type Options struct {
	Command string        // run by /bin/sh -c
	WorkDir string        // "" is the current directory
	Env     []string      // base environment; the stage overrides the display variables
	Width   int           // 0 is the default size
	Height  int           //
	Timeout time.Duration // how long to wait for the first window; 0 is the default
	// OnProcess, if set, is told about each process the stage starts.
	OnProcess func(pid int)
}

func (o *Options) normalize() error {
	if strings.TrimSpace(o.Command) == "" {
		return errors.New("command is required")
	}
	if o.Width == 0 {
		o.Width = defaultWidth
	}
	if o.Height == 0 {
		o.Height = defaultHeight
	}
	if o.Width < minSide || o.Width > maxWidth || o.Height < minSide || o.Height > maxHeight {
		return fmt.Errorf("size %dx%d is out of range (%dx%d to %dx%d)",
			o.Width, o.Height, minSide, minSide, maxWidth, maxHeight)
	}
	if o.Timeout <= 0 {
		o.Timeout = defaultOpenTimeout
	}
	o.Timeout = min(o.Timeout, maxOpenTimeout)
	return nil
}

// Step is one input action.
type Step struct {
	Action string `json:"action"` // click, move, drag, scroll, type, key, wait
	X      int    `json:"x"`
	Y      int    `json:"y"`
	ToX    int    `json:"to_x"`
	ToY    int    `json:"to_y"`
	Button string `json:"button"` // left (default), middle, right
	Count  int    `json:"count"`  // clicks, or presses of a key
	DX     int    `json:"dx"`     // wheel notches, right is positive
	DY     int    `json:"dy"`     // wheel notches, down is positive
	Text   string `json:"text"`
	Keys   string `json:"keys"` // a chord such as "ctrl+shift+t"
	MS     int    `json:"ms"`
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
	return fmt.Errorf("unknown action %q", st.Action)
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

// Frame is one capture of the screen, in the server's BGRX byte order.
type Frame struct {
	W, H int
	pix  []byte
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
	for i := 0; i+3 < len(f.pix) && i+3 < len(img.Pix); i += 4 {
		img.Pix[i], img.Pix[i+1], img.Pix[i+2], img.Pix[i+3] = f.pix[i+2], f.pix[i+1], f.pix[i], 0xff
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

// settleFrames captures until the picture holds still for settleQuiet or limit
// passes, and returns the last capture and whether it held still.
func settleFrames(ctx context.Context, limit time.Duration, capture func() (*Frame, error)) (*Frame, bool, error) {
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
		if now.Sub(still) >= settleQuiet {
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
