package ui

import "testing"

func TestPasteInfo(t *testing.T) {
	cases := []struct {
		in    string
		lines int
		multi bool
	}{
		{"a", 1, false},
		{"\r", 1, false}, // bare Enter keystroke
		{"\n", 1, false},
		{"hello world", 1, false},
		{"line one\nline two", 2, true},
		{"run me\n", 1, true}, // executes on arrival
		{"a\nb\nc\n", 3, true},
		{"a\r\nb\r\nc", 3, true},                        // CRLF
		{"a\rb", 2, true},                               // lone CR as terminator
		{"\x1b[200~one\ntwo\x1b[201~", 2, true},         // bracketed paste
		{"\x1b[200~single line\x1b[201~", 1, false},     // bracketed, one line
		{"\x1b[200~cmd\n\x1b[201~", 1, true},            // bracketed w/ newline
	}
	for _, c := range cases {
		lines, multi := pasteInfo([]byte(c.in))
		if lines != c.lines || multi != c.multi {
			t.Errorf("%q: got (%d,%v) want (%d,%v)", c.in, lines, multi, c.lines, c.multi)
		}
	}
}
