package ui

import (
	"bytes"
	"strconv"

	"github.com/charmbracelet/x/ansi"
)

// stFilter keeps UTF-8 inside OSC strings from ending them early. The
// emulator's parser (charmbracelet/x/ansi, still so in v0.11.9) accepts UTF-8
// in OSC payloads but also treats any bare 0x9C there as the 8-bit String
// Terminator, even mid-character. Claude CLI sets the window title to
// "✳ <topic>" whenever a request finishes or is interrupted; ✳ is E2 9C B3,
// so the title ended after one byte and " <topic>" was printed at the cursor —
// into Claude's input box, where it mixed with whatever was typed next.
//
// A character containing 0x9C inside an OSC string is replaced with U+FFFD
// (EF BF BD). OSC payloads are never drawn (titles aren't shown by the atlas
// terminal), so the substitution is invisible; text outside OSC passes
// through untouched, as the parser decodes UTF-8 correctly there. (DCS and
// APC are left alone: the parser doesn't accept UTF-8 in them at all.)
//
// It also spells out REP (CSI n b, "repeat the last character n times") after a
// character that isn't ASCII. The emulator (charmbracelet/x/vt) remembers only
// ASCII ones, and repeated whichever of those came last: the lines Claude CLI
// draws as ─ and a REP came out as ")))))", or as spaces.
//
// The filter is a byte-level mirror of the parser's OSC state, so it must see
// exactly the bytes the emulator sees, in order: it lives in emWrite.
type stFilter struct {
	state   stState
	pending []byte // UTF-8 character bytes collected inside a string
	need    int    // continuation bytes still expected for pending
	out     []byte // reused output buffer

	esc bool   // an ESC is held back until what follows shows what it starts
	csi []byte // a CSI sequence held back, from its ESC, while it may still be a REP
	run []byte // the end of the text printed last, if that wasn't ASCII
}

type stState uint8

const (
	stGround stState = iota
	stEscape         // after ESC, deciding what it introduces
	stString         // inside an OSC string
	stCSI            // inside a CSI sequence
)

const (
	maxRun    = 64      // bytes of run to keep; far more than a character has
	maxRepeat = 1 << 16 // more than fits on a screen
)

var replacementChar = []byte("\uFFFD")

// filter returns b with OSC-embedded characters containing 0x9C replaced.
// The result aliases an internal buffer valid until the next call. A
// character split across calls is held back until it completes.
func (f *stFilter) filter(b []byte) []byte {
	f.out = f.out[:0]
	for _, c := range b {
		if f.need > 0 {
			if c >= 0x80 && c <= 0xBF {
				f.pending = append(f.pending, c)
				if f.need--; f.need == 0 {
					f.flushPending()
				}
				continue
			}
			f.flushPending() // malformed: the character ended early
		}
		switch f.state {
		case stGround:
			switch {
			case c == 0x1b:
				f.state, f.esc = stEscape, true
				continue
			case c >= 0x80:
				if len(f.run) >= 2*maxRun {
					f.run = append(f.run[:0], f.run[maxRun:]...)
				}
				f.run = append(f.run, c)
			case c >= 0x20 && c < 0x7f:
				f.run = f.run[:0] // the emulator can repeat this itself
			}
		case stEscape:
			if f.esc && c == '[' {
				f.state, f.esc = stCSI, false
				f.csi = append(f.csi[:0], 0x1b, c)
				continue
			}
			if f.esc {
				f.out = append(f.out, 0x1b)
				f.esc = false
			}
			switch {
			case c == ']': // OSC
				f.state = stString
			case c == 0x1b:
				f.esc = true
				continue
			case c >= 0x20 && c <= 0x2f: // more of it to come
			default:
				f.state = stGround
			}
		case stCSI:
			if len(f.csi) > 0 { // so far, it may be a REP
				if c >= '0' && c <= '9' && len(f.csi) < 9 {
					f.csi = append(f.csi, c)
					continue
				}
				if c == 'b' && len(f.run) > 0 {
					f.repeat()
					f.state = stGround
					continue
				}
				f.out = append(f.out, f.csi...)
				f.csi = f.csi[:0]
			}
			switch {
			case c == 0x1b:
				f.state, f.esc = stEscape, true
				continue
			case c == 0x18, c == 0x1a, c >= 0x40 && c <= 0x7e:
				f.state = stGround
			}
		case stString:
			switch {
			case c == 0x1b: // ESC \ (ST), or ESC starting something new
				f.state, f.esc = stEscape, true
				continue
			case c == 0x07, c == 0x18, c == 0x1a, c == 0x9c: // BEL, CAN, SUB, a real 8-bit ST
				f.state = stGround
			case c >= 0xc2 && c <= 0xf4: // UTF-8 lead byte: collect the character
				f.need = utf8Continuations(c)
				f.pending = append(f.pending[:0], c)
				continue
			}
		}
		f.out = append(f.out, c)
	}
	return f.out
}

// repeat writes the last character out as often as the REP in csi says.
func (f *stFilter) repeat() {
	n, _ := strconv.Atoi(string(f.csi[2:]))
	f.csi = f.csi[:0]
	last := f.run
	for rest := f.run; len(rest) > 0; rest = rest[len(last):] {
		last, _ = ansi.FirstGraphemeCluster(rest, ansi.GraphemeWidth)
	}
	f.out = append(f.out, bytes.Repeat(last, min(max(n, 1), maxRepeat))...)
}

// flushPending emits the collected character, replaced if it contains 0x9C.
func (f *stFilter) flushPending() {
	f.need = 0
	for _, c := range f.pending {
		if c == 0x9c {
			f.out = append(f.out, replacementChar...)
			f.pending = f.pending[:0]
			return
		}
	}
	f.out = append(f.out, f.pending...)
	f.pending = f.pending[:0]
}

func utf8Continuations(lead byte) int {
	switch {
	case lead >= 0xf0:
		return 3
	case lead >= 0xe0:
		return 2
	default:
		return 1
	}
}
