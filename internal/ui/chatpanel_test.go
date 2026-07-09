package ui

import "testing"

func TestNearBottomAt(t *testing.T) {
	cases := []struct {
		name                     string
		contentH, viewH, offsetY float32
		want                     bool
	}{
		{"content fits, no scroll", 200, 400, 0, true},
		{"scrolled to exact bottom", 1000, 400, 600, true},
		{"just above bottom within slack", 1000, 400, 520, true},
		{"scrolled up reading history", 1000, 400, 100, false},
		{"scrolled up a little past slack", 1000, 400, 400, false},
		{"zero sizes (pre-layout)", 0, 0, 0, true},
	}
	for _, c := range cases {
		if got := nearBottomAt(c.contentH, c.viewH, c.offsetY); got != c.want {
			t.Errorf("%s: nearBottomAt(%v,%v,%v)=%v want %v",
				c.name, c.contentH, c.viewH, c.offsetY, got, c.want)
		}
	}
}

func TestResolvePlainSeeding(t *testing.T) {
	// Unset message seeds from the default, then pins so a per-message toggle
	// survives window rebuilds (which re-call resolvePlain).
	m := &ChatMessage{}
	if got := resolvePlain(m, true); got != true || !m.PlainSet || m.Plain != true {
		t.Fatalf("seed from default=true: got=%v set=%v plain=%v", got, m.PlainSet, m.Plain)
	}
	// A later default flip must NOT override the seeded/toggled value.
	if got := resolvePlain(m, false); got != true {
		t.Errorf("seeded value must persist against new default: got %v", got)
	}
	// Simulate a toggle to false, then confirm it sticks across resolves.
	m.Plain = false
	if got := resolvePlain(m, true); got != false {
		t.Errorf("toggled value must persist: got %v", got)
	}
}
