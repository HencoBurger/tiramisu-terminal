package ui

import (
	"bytes"
	"strings"
	"testing"
)

// screenRow reads one emulator row as text, trailing blanks trimmed.
func screenRow(v *termView, y int) string {
	v.emMu.Lock()
	defer v.emMu.Unlock()
	var b strings.Builder
	for x := 0; x < v.em.Width(); x++ {
		if c := v.em.CellAt(x, y); c != nil && c.Content != "" {
			b.WriteString(c.Content)
		} else {
			b.WriteByte(' ')
		}
	}
	return strings.TrimRight(b.String(), " ")
}

// Claude CLI retitles the window "✳ <topic>" when a request finishes or is
// interrupted. ✳ is E2 9C B3, and the parser took the 0x9C for a String
// Terminator: the title ended after one byte and " Short story" was printed
// at the cursor — inside Claude's input box.
func TestTitleWithC1ByteDoesNotPrint(t *testing.T) {
	for name, seq := range map[string]string{
		"BEL-terminated": "\x1b]0;✳ Short story\x07hi",
		"ST-terminated":  "\x1b]0;✳ Short story\x1b\\hi",
	} {
		t.Run(name, func(t *testing.T) {
			v := newTestView()
			go v.replyLoop()
			defer v.em.Close()
			v.emWrite([]byte(seq))
			if got := screenRow(v, 0); got != "hi" {
				t.Fatalf("row 0 = %q, want only the text after the sequence, \"hi\"", got)
			}
		})
	}
}

// PTY reads split sequences anywhere — including inside the ✳ character.
func TestTitleSplitAcrossWrites(t *testing.T) {
	v := newTestView()
	go v.replyLoop()
	defer v.em.Close()
	for _, c := range []byte("\x1b]0;✳ Short story\x07hi") {
		v.emWrite([]byte{c})
	}
	if got := screenRow(v, 0); got != "hi" {
		t.Fatalf("row 0 = %q, want \"hi\"", got)
	}
}

// Only strings are touched: ✳ in ordinary output still renders, and titles
// without 0x9C (Claude's ◐/◑ spinner) pass through byte for byte.
func TestFilterLeavesTextAndOtherUTF8Alone(t *testing.T) {
	v := newTestView()
	go v.replyLoop()
	defer v.em.Close()
	v.emWrite([]byte("✳ ok"))
	if got := screenRow(v, 0); got != "✳ ok" {
		t.Fatalf("row 0 = %q, want \"✳ ok\"", got)
	}

	var f stFilter
	for _, s := range []string{
		"✳ plain text", "\x1b]0;◐ Working\x07", "\x1b[31mred\x1b[0m",
		"\x1bP✳\x1b\\", // DCS: the parser takes no UTF-8 there, so neither does the filter
	} {
		if got := f.filter([]byte(s)); !bytes.Equal(got, []byte(s)) {
			t.Errorf("filter(%q) = %q, want it unchanged", s, got)
		}
	}
}

// A genuine 8-bit ST still ends the string, so the filter's state stays in step
// with the parser and later output is left alone.
func TestFilterRealSTEndsString(t *testing.T) {
	var f stFilter
	got := string(f.filter([]byte("\x1b]0;title\x9c✳")))
	if want := "\x1b]0;title\x9c✳"; got != want {
		t.Fatalf("filter = %q, want %q (✳ after the ST is ordinary text)", got, want)
	}
}

// Claude CLI draws its lines as one ─ and "repeat that". The emulator repeated
// the last ASCII character instead.
func TestRepeatOfNonASCII(t *testing.T) {
	line := strings.Repeat("─", 9)
	for name, c := range map[string]struct{ in, want string }{
		"line":          {"f(x)\r\n─\x1b[8b", line},
		"ascii":         {"é\r\n-\x1b[8b", "---------"},
		"no count":      {")\r\n─\x1b[b", "──"},
		"zero":          {")\r\n─\x1b[0b", "──"},
		"colour before": {")\r\n\x1b[38;5;244m─\x1b[8b\x1b[m end", line + " end"},
		"colour within": {")\r\n─\x1b[1m\x1b[8b", line},
		"charset":       {")\r\n─\x1b(B\x1b[8b", line},
		"last of many":  {")\r\n╭─\x1b[2b╮", "╭───╮"},
		"accent":        {")\r\nxé\x1b[2b", "xééé"},
		"wide":          {")\r\n語\x1b[2b", "語 語 語"},
		"other csi":     {")\r\n─\x1b[3Cx\x1b[2D\x1b[1Cy", "─   y"},
	} {
		for _, split := range []bool{false, true} { // PTY reads end anywhere
			v := newTestView()
			go v.replyLoop()
			if split {
				for _, b := range []byte(c.in) {
					v.emWrite([]byte{b})
				}
			} else {
				v.emWrite([]byte(c.in))
			}
			got := screenRow(v, 1)
			v.em.Close()
			if got != c.want {
				t.Errorf("%s (split %v): %q, want %q", name, split, got, c.want)
			}
		}
	}
}

// Nothing but REPs and titles is changed, however the output is cut up.
func TestFilterPassesTheRestThrough(t *testing.T) {
	in := "a─\x1b[1;31mb\x1b[?25l\x1b\x1b[H\x1b(B\x1b7é\x1b[2\x1b[K\x1b[12\x18x\x1bP1$r\x1b\\\x1b]0;t\x1b\\-\x1b[4b\x1b[123456789b\x1b[31m"
	for _, step := range []int{1, 3, len(in)} {
		var f stFilter
		var out []byte
		for i := 0; i < len(in); i += step {
			out = append(out, f.filter([]byte(in[i:min(i+step, len(in))]))...)
		}
		if string(out) != in {
			t.Errorf("in steps of %d:\n%q, want\n%q", step, out, in)
		}
	}
}
