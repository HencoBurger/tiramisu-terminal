package stage

import "image"

// rotation is how far Android has turned what it draws, in quarter turns, as
// in Android's ROTATION_0 to ROTATION_270. The panel itself doesn't turn: its
// picture and its touches stay as in ROTATION_0.
type rotation int

// size is that of the upright picture on a panel of w by h.
func (r rotation) size(w, h int) (int, int) {
	if r&1 == 1 {
		return h, w
	}
	return w, h
}

// panel maps a point of the upright picture to the panel, which is w by h.
func (r rotation) panel(x, y, w, h int) (int, int) {
	switch r & 3 {
	case 1:
		return w - 1 - y, x
	case 2:
		return w - 1 - x, h - 1 - y
	case 3:
		return y, h - 1 - x
	}
	return x, y
}

// upright turns a picture of the panel the way up Android means it.
func (f *Frame) upright(r rotation) *Frame {
	if r&3 == 0 {
		return f
	}
	out := &Frame{rgba: f.rgba, pix: make([]byte, len(f.pix))}
	out.W, out.H = r.size(f.W, f.H)
	// The way from one pixel to the next along a row is the same everywhere.
	x0, y0 := r.panel(0, 0, f.W, f.H)
	x1, y1 := r.panel(1, 0, f.W, f.H)
	step := ((y1-y0)*f.W + x1 - x0) * 4
	for y := range out.H {
		px, py := r.panel(0, y, f.W, f.H)
		from := (py*f.W + px) * 4
		for to := y * out.W * 4; to < (y+1)*out.W*4; to += 4 {
			copy(out.pix[to:to+4], f.pix[from:from+4])
			from += step
		}
	}
	return out
}

// nearly reports whether two captures differ in less than one pixel in a
// hundred: by the mark of a finger, say, but not by what the tap leads to.
func (f *Frame) nearly(o *Frame) bool {
	if f.W != o.W || f.H != o.H {
		return false
	}
	n := 0
	for i := 0; i+3 < len(f.pix); i += 4 {
		if f.pix[i] != o.pix[i] || f.pix[i+1] != o.pix[i+1] || f.pix[i+2] != o.pix[i+2] {
			n++
		}
	}
	return n*100 < f.W*f.H
}

// fullScreen is all of a stage, for Zoom.
func fullScreen(s Stage) image.Rectangle {
	w, h := s.Size()
	return image.Rect(0, 0, w, h)
}

// Screenshot is a PNG of the stage as it is now, as sharp as it can be.
func Screenshot(s Stage) ([]byte, error) {
	f, err := s.Capture()
	if err != nil {
		return nil, err
	}
	return s.Zoom(f, fullScreen(s))
}
