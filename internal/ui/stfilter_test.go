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
