package ui

import (
	"fmt"
	"image"
	"image/color"
	"image/draw"
	"math"
	"slices"
	"time"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/canvas"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/theme"
	"fyne.io/fyne/v2/widget"

	"tiramisu/internal/app"
)

// While playing, a moment stays for as long as it took, within these limits.
const (
	replayShortest = 700 * time.Millisecond
	replayLongest  = 2 * time.Second
)

// stageReplay shows what Claude did on a stage, moment by moment. It takes the
// place of the live picture. For the UI goroutine only.
type stageReplay struct {
	ui    *UI
	owner string

	root    *fyne.Container
	img     *canvas.Image
	what    *widget.Label
	count   *widget.Label
	slider  *widget.Slider
	prev    *widget.Button
	play    *widget.Button
	next    *widget.Button
	setting bool // the slider is being moved by us

	moments []*app.StageMoment
	at      int
	playing *time.Timer // to the next moment; nil when paused
	wanted  int         // counts pictures asked for; only the latest is shown
}

func newStageReplay(u *UI, owner string) *stageReplay {
	r := &stageReplay{ui: u, owner: owner, img: canvas.NewImageFromImage(nil)}
	r.img.FillMode = canvas.ImageFillContain
	r.what = widget.NewLabel("")
	r.what.Truncation = fyne.TextTruncateEllipsis
	r.count = widget.NewLabel("")
	r.slider = widget.NewSlider(0, 1)
	r.slider.OnChanged = func(v float64) {
		if !r.setting {
			r.pause()
			r.show(int(v))
		}
	}
	button := func(icon fyne.Resource, fn func()) *widget.Button {
		b := widget.NewButtonWithIcon("", icon, fn)
		b.Importance = widget.LowImportance
		return b
	}
	r.prev = button(theme.MediaSkipPreviousIcon(), func() { r.pause(); r.show(r.at - 1) })
	r.next = button(theme.MediaSkipNextIcon(), func() { r.pause(); r.show(r.at + 1) })
	r.play = button(theme.MediaPlayIcon(), r.playOrPause)
	controls := container.NewBorder(nil, nil, container.NewHBox(r.prev, r.play, r.next), r.count, r.slider)
	r.root = container.NewBorder(nil, container.NewVBox(r.what, controls), nil, nil, r.img)
	r.root.Hide()
	return r
}

func (r *stageReplay) open() bool { return r.root.Visible() }

// begin shows the replay, from where an app was last opened.
func (r *stageReplay) begin() {
	r.moments = r.ui.app.StageReplay(r.owner)
	at := 0
	for i, m := range r.moments {
		if m.Start {
			at = i
		}
	}
	r.root.Show()
	r.show(at)
}

func (r *stageReplay) end() {
	r.pause()
	r.wanted++
	r.root.Hide()
	r.moments, r.img.Image = nil, nil
}

// refresh takes in what has been recorded since, and stays where it is.
func (r *stageReplay) refresh() {
	if !r.open() {
		return
	}
	var now *app.StageMoment
	if r.at < len(r.moments) {
		now = r.moments[r.at]
	}
	r.moments = r.ui.app.StageReplay(r.owner)
	if at := slices.Index(r.moments, now); at >= 0 {
		r.at = at
		r.showPlace()
		return
	}
	r.show(0) // it was the oldest, and has been dropped
}

func (r *stageReplay) show(at int) {
	r.at = max(0, min(at, len(r.moments)-1))
	r.showPlace()
	if len(r.moments) == 0 {
		return
	}
	m := r.moments[r.at]
	r.what.Importance = widget.MediumImportance
	if m.Failed {
		r.what.Importance = widget.DangerImportance
	}
	r.what.SetText(m.At.Format("15:04:05") + "  ·  " + m.What)

	shot := m.Shot
	for i := r.at - 1; shot == nil && i >= 0; i-- {
		shot = r.moments[i].Shot // the last that was seen
	}
	r.wanted++
	wanted := r.wanted
	if shot == nil {
		r.img.Image = nil
		r.img.Refresh()
		return
	}
	go func() {
		img, err := shot.Image()
		if err != nil {
			debugf("[stage] replay: %v", err)
			img = nil
		} else {
			img = marked(img, m)
		}
		r.ui.do(func() {
			if r.wanted == wanted {
				r.img.Image = img
				r.img.Refresh()
			}
		})
	}()
}

// showPlace brings the controls in line with the place in the replay.
func (r *stageReplay) showPlace() {
	n := len(r.moments)
	r.count.SetText(fmt.Sprintf("%d / %d", min(r.at+1, n), n))
	r.setting = true
	r.slider.Max = float64(max(1, n-1))
	r.slider.SetValue(float64(r.at))
	r.slider.Refresh()
	r.setting = false
	for b, on := range map[*widget.Button]bool{r.prev: r.at > 0, r.next: r.at < n-1, r.play: n > 1} {
		if on {
			b.Enable()
		} else {
			b.Disable()
		}
	}
	if n > 1 {
		r.slider.Enable()
	} else {
		r.slider.Disable()
	}
}

func (r *stageReplay) playOrPause() {
	if r.playing != nil {
		r.pause()
		return
	}
	if r.at >= len(r.moments)-1 {
		r.show(0)
	}
	r.play.SetIcon(theme.MediaPauseIcon())
	r.later()
}

func (r *stageReplay) pause() {
	if r.playing != nil {
		r.playing.Stop()
		r.playing = nil
		r.play.SetIcon(theme.MediaPlayIcon())
	}
}

// later moves on after a while, until the end.
func (r *stageReplay) later() {
	if r.at >= len(r.moments)-1 {
		r.pause()
		return
	}
	took := r.moments[r.at+1].At.Sub(r.moments[r.at].At)
	var t *time.Timer
	ready := make(chan struct{})
	t = time.AfterFunc(max(replayShortest, min(took, replayLongest)), func() {
		<-ready
		r.ui.do(func() {
			if r.playing == t { // not paused meanwhile
				r.show(r.at + 1)
				r.later()
			}
		})
	})
	r.playing = t
	close(ready)
}

var (
	markColor = color.RGBA{0xff, 0x5a, 0x1f, 0xff}
	markEdge  = color.RGBA{0xff, 0xff, 0xff, 0xff}
)

// marked draws where on the picture a moment took place.
func marked(img image.Image, m *app.StageMoment) image.Image {
	if m.Shot == nil || m.Mark == nil && m.Area.Empty() {
		return img
	}
	b := img.Bounds()
	out := image.NewRGBA(b)
	draw.Draw(out, b, img, b.Min, draw.Src)
	size := float64(max(b.Dx(), b.Dy()))
	line := max(1.5, size/500)
	// Each shape is given as the distance to it, and drawn with a light edge.
	stroke := func(area image.Rectangle, distance func(x, y float64) float64) {
		area = area.Inset(-int(3*line) - 2).Intersect(b)
		for y := area.Min.Y; y < area.Max.Y; y++ {
			for x := area.Min.X; x < area.Max.X; x++ {
				switch d := distance(float64(x), float64(y)); {
				case d <= line:
					out.SetRGBA(x, y, markColor)
				case d <= 2*line:
					out.SetRGBA(x, y, markEdge)
				}
			}
		}
	}
	if !m.Area.Empty() {
		a := m.Area.Intersect(b)
		cx, cy := float64(a.Min.X+a.Max.X)/2, float64(a.Min.Y+a.Max.Y)/2
		w, h := float64(a.Dx())/2, float64(a.Dy())/2
		stroke(a, func(x, y float64) float64 { return math.Abs(max(math.Abs(x-cx)-w, math.Abs(y-cy)-h)) })
	}
	if m.Mark == nil {
		return out
	}
	radius := max(8, size/70)
	x0, y0 := float64(m.Mark.X), float64(m.Mark.Y)
	if m.MarkTo != nil {
		x1, y1 := float64(m.MarkTo.X), float64(m.MarkTo.Y)
		long := max(1, (x1-x0)*(x1-x0)+(y1-y0)*(y1-y0))
		stroke(image.Rectangle{Min: *m.Mark, Max: *m.MarkTo}.Canon().Inset(-int(radius)), func(x, y float64) float64 {
			t := max(0, min(1, ((x-x0)*(x1-x0)+(y-y0)*(y1-y0))/long))
			d := math.Hypot(x-x0-t*(x1-x0), y-y0-t*(y1-y0))
			// A dot at the end says which way it went.
			return min(d, max(0, math.Hypot(x-x1, y-y1)-radius/2))
		})
	}
	around := int(radius) + 1
	stroke(image.Rect(m.Mark.X-around, m.Mark.Y-around, m.Mark.X+around, m.Mark.Y+around),
		func(x, y float64) float64 { return math.Abs(math.Hypot(x-x0, y-y0) - radius) })
	return out
}
