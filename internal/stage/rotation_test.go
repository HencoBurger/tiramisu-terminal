package stage

import "testing"

func TestUpright(t *testing.T) {
	// The panel shows, in numbers: 1 2 3
	//                              4 5 6
	panel := &Frame{W: 3, H: 2, pix: make([]byte, 24)}
	for i := range 6 {
		panel.pix[i*4] = byte(i + 1)
	}
	for r, want := range map[rotation][][]byte{
		0: {{1, 2, 3}, {4, 5, 6}},
		1: {{3, 6}, {2, 5}, {1, 4}},
		2: {{6, 5, 4}, {3, 2, 1}},
		3: {{4, 1}, {5, 2}, {6, 3}},
	} {
		f := panel.upright(r)
		if f.H != len(want) || f.W != len(want[0]) {
			t.Fatalf("%d: %dx%d", r, f.W, f.H)
		}
		for y, row := range want {
			for x, n := range row {
				// A touch must land on what is seen there.
				px, py := r.panel(x, y, panel.W, panel.H)
				if got := f.pix[(y*f.W+x)*4]; got != n || panel.pix[(py*panel.W+px)*4] != n {
					t.Errorf("%d: at %d,%d %d, want %d; touches %d,%d", r, x, y, got, n, px, py)
				}
			}
		}
	}
}
