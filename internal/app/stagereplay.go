package app

import (
	"bytes"
	"context"
	"fmt"
	"image"
	"image/png"
	"strings"
	"time"

	"tiramisu/internal/stage"
)

// Replay: what Claude did on a terminal's stage, for the user to look back at.
// It is kept in memory only, and outlives the app on the stage. The user's own
// turns aren't in it.

const (
	replayMoments = 500
	replayBytes   = 64 << 20 // of pictures, per terminal
)

// StageMoment is one thing that happened. It doesn't change once recorded.
type StageMoment struct {
	At     time.Time
	What   string // for the user to read
	Start  bool   // an app was opened
	Failed bool
	// Shot is the screen right before a step, or as Claude got to see it. Nil
	// if there is none to show.
	Shot *StageShot
	// Where on the screen it was, if anywhere: a place, a line from Mark to
	// MarkTo, or an area.
	Mark, MarkTo *image.Point
	Area         image.Rectangle
}

// StageShot is a picture in a replay. Moments that look the same share one.
type StageShot struct {
	ready chan struct{} // closed once data is there
	data  []byte        // PNG; nil if that failed

	uses int // by moments; guarded by stageHost.mu
	size int // as counted in recording.size; likewise
}

// Image waits for the picture and decodes it.
func (s *StageShot) Image() (image.Image, error) {
	<-s.ready
	return png.Decode(bytes.NewReader(s.data))
}

// recording is guarded by stageHost.mu.
type recording struct {
	moments []*StageMoment
	added   int // ever; tells whether there is something new
	size    int
	frame   *stage.Frame // the latest picture
	shot    *StageShot
}

func (r *recording) add(m *StageMoment) {
	m.At = time.Now()
	r.moments = append(r.moments, m)
	r.added++
	if m.Shot != nil {
		m.Shot.uses++
	}
	r.trim()
}

// trim forgets the oldest moments when there is too much.
func (r *recording) trim() {
	for len(r.moments) > replayMoments || r.size > replayBytes && len(r.moments) > 1 {
		if s := r.moments[0].Shot; s != nil {
			if s.uses--; s.uses == 0 {
				r.size -= s.size
				if r.shot == s {
					r.shot, r.frame = nil, nil
				}
			}
		}
		r.moments[0] = nil
		r.moments = r.moments[1:]
		r.added++
	}
}

// StageReplay returns what has been recorded for a terminal, oldest first.
func (a *App) StageReplay(owner string) []*StageMoment {
	a.stages.mu.Lock()
	defer a.stages.mu.Unlock()
	if r := a.stages.replays[owner]; r != nil {
		return append([]*StageMoment(nil), r.moments...)
	}
	return nil
}

// StageReplayVersion changes whenever StageReplay does; 0 if there is nothing.
func (a *App) StageReplayVersion(owner string) int {
	a.stages.mu.Lock()
	defer a.stages.mu.Unlock()
	if r := a.stages.replays[owner]; r != nil {
		return r.added
	}
	return 0
}

// StageForget drops a terminal's replay.
func (a *App) StageForget(owner string) {
	a.stages.mu.Lock()
	defer a.stages.mu.Unlock()
	delete(a.stages.replays, owner)
}

// startReplay makes sure there is a recording. Nothing else creates one, so
// that what still comes in after StageForget doesn't linger.
func (a *App) startReplay(owner string) {
	h := &a.stages
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.replays == nil {
		h.replays = map[string]*recording{}
	}
	if h.replays[owner] == nil {
		h.replays[owner] = &recording{}
	}
}

// record adds a moment with a picture, unless Claude's turn has ended: from
// then on the screen is the user's business.
func (a *App) record(turn context.Context, owner string, f *stage.Frame, m StageMoment) {
	h := &a.stages
	h.mu.Lock()
	defer h.mu.Unlock()
	r := h.replays[owner]
	if r == nil || turn.Err() != nil {
		return
	}
	if r.shot == nil || !f.Same(r.frame) {
		s := &StageShot{ready: make(chan struct{})}
		r.frame, r.shot = f, s
		go func() {
			data, err := f.PNG(image.Rectangle{})
			if err == nil {
				s.data = data
			}
			close(s.ready)
			h.mu.Lock()
			defer h.mu.Unlock()
			if s.uses > 0 {
				s.size = len(data)
				r.size += s.size
				r.trim()
			}
		}()
	}
	m.Shot = r.shot
	r.add(&m)
}

// recordNote adds a moment without a picture.
func (a *App) recordNote(owner, what string, failed bool) {
	a.stages.mu.Lock()
	defer a.stages.mu.Unlock()
	a.stages.note(owner, what, failed)
}

// note is recordNote with h.mu held.
func (h *stageHost) note(owner, what string, failed bool) {
	if r := h.replays[owner]; r != nil {
		r.add(&StageMoment{What: what, Failed: failed})
	}
}

// recordStep records what Claude is about to do.
func (a *App) recordStep(turn context.Context, owner string, s stage.Stage, st stage.Step) {
	if a.StageReplayVersion(owner) == 0 {
		return
	}
	f, err := s.Capture()
	if err != nil {
		return // the step will fail too, and say why
	}
	m := StageMoment{What: describeStep(st)}
	switch st.Action {
	case "drag":
		m.MarkTo = &image.Point{X: st.ToX, Y: st.ToY}
		fallthrough
	case "click", "move", "scroll":
		m.Mark = &image.Point{X: st.X, Y: st.Y}
	}
	a.record(turn, owner, f, m)
}

// describeStep says what a step does. A secret is only named.
func describeStep(st stage.Step) string {
	times := func(s string) string {
		if st.Count > 1 {
			return fmt.Sprintf("%s, %d times", s, st.Count)
		}
		return s
	}
	switch st.Action {
	case "click":
		what := "Click"
		switch {
		case st.Button == "right" || st.Button == "middle":
			what = times(strings.ToUpper(st.Button[:1]) + st.Button[1:] + "-click")
		case st.MS > 0:
			what = times("Long press")
		case st.Count == 2:
			what = "Double-click"
		default:
			what = times(what)
		}
		return fmt.Sprintf("%s at %d, %d", what, st.X, st.Y)
	case "move":
		return fmt.Sprintf("Move the mouse to %d, %d", st.X, st.Y)
	case "drag":
		return fmt.Sprintf("Drag from %d, %d to %d, %d", st.X, st.Y, st.ToX, st.ToY)
	case "scroll":
		var dirs []string
		for _, d := range []struct {
			n        int
			pos, neg string
		}{{st.DY, "down", "up"}, {st.DX, "right", "left"}} {
			if d.n > 0 {
				dirs = append(dirs, fmt.Sprintf("%s %d", d.pos, d.n))
			} else if d.n < 0 {
				dirs = append(dirs, fmt.Sprintf("%s %d", d.neg, -d.n))
			}
		}
		return "Scroll " + strings.Join(dirs, ", ")
	case "type":
		if st.Secret != "" {
			return fmt.Sprintf("Type the secret “%s”", st.Secret)
		}
		return "Type “" + shorten(st.Text, 100) + "”"
	case "key":
		return times("Press " + st.Keys)
	case "wait":
		return fmt.Sprintf("Wait %v", time.Duration(st.MS)*time.Millisecond)
	case "resize":
		side := func(n int) string {
			if n == 0 {
				return "same"
			}
			return fmt.Sprint(n)
		}
		return fmt.Sprintf("Resize the screen to %s × %s", side(st.Width), side(st.Height))
	case "goto":
		return "Go to " + shorten(st.URL, 150)
	}
	return st.Action
}

// shorten fits text on one line of at most n characters.
func shorten(s string, n int) string {
	r := []rune(strings.Join(strings.Fields(s), " "))
	if len(r) > n {
		return string(r[:n]) + "…"
	}
	return string(r)
}
