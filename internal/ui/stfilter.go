package ui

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
// The filter is a byte-level mirror of the parser's OSC state, so it must see
// exactly the bytes the emulator sees, in order: it lives in emWrite.
type stFilter struct {
	state   stState
	pending []byte // UTF-8 character bytes collected inside a string
	need    int    // continuation bytes still expected for pending
	out     []byte // reused output buffer
}

type stState uint8

const (
	stGround stState = iota
	stEscape         // after ESC, deciding what it introduces
	stString         // inside an OSC string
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
			if c == 0x1b {
				f.state = stEscape
			}
		case stEscape:
			switch c {
			case ']': // OSC
				f.state = stString
			case 0x1b:
			default:
				f.state = stGround
			}
		case stString:
			switch {
			case c == 0x1b: // ESC \ (ST), or ESC starting something new
				f.state = stEscape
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
