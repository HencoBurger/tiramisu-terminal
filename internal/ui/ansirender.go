package ui

import (
	"strings"
	"unicode/utf8"
)

// ansiToLines renders raw terminal output to plain text lines for the
// scrollback viewer. It is a small state machine, not a regex strip: escape
// sequences are consumed properly (CSI, OSC with both BEL and ST terminators,
// DCS/PM/APC, charset designations, single-final escapes), carriage returns
// rewind the column so progress bars collapse to their final state, backspace
// steps back, tabs expand to 8-column stops. Colors are dropped — the viewer
// is a text view.
func ansiToLines(b []byte) []string {
	var lines []string
	line := make([]rune, 0, 120)
	col := 0
	flush := func() {
		lines = append(lines, strings.TrimRight(string(line), " "))
		line = line[:0]
		col = 0
	}
	put := func(r rune) {
		for col >= len(line) {
			line = append(line, ' ')
		}
		line[col] = r
		col++
	}

	s := string(b)
	for i := 0; i < len(s); {
		c := s[i]
		switch {
		case c == 0x1b:
			i = skipEscape(s, i)
		case c == '\n':
			flush()
			i++
		case c == '\r':
			col = 0
			i++
		case c == '\b':
			if col > 0 {
				col--
			}
			i++
		case c == '\t':
			col = (col/8 + 1) * 8
			for len(line) < col {
				line = append(line, ' ')
			}
			i++
		case c < 0x20 || c == 0x7f: // BEL and other control bytes
			i++
		default:
			r, size := utf8.DecodeRuneInString(s[i:])
			put(r)
			i += size
		}
	}
	if len(line) > 0 {
		flush()
	}
	return lines
}

// skipEscape returns the index just past the escape sequence starting at
// s[i] (which is ESC). Truncated sequences at the buffer end consume the rest.
func skipEscape(s string, i int) int {
	j := i + 1
	if j >= len(s) {
		return len(s)
	}
	switch s[j] {
	case '[': // CSI: parameter/intermediate bytes 0x20–0x3f, final 0x40–0x7e
		j++
		for j < len(s) && s[j] >= 0x20 && s[j] <= 0x3f {
			j++
		}
		if j < len(s) {
			j++
		}
		return j
	case ']': // OSC: terminated by BEL or ST (ESC \)
		j++
		for j < len(s) {
			if s[j] == 0x07 {
				return j + 1
			}
			if s[j] == 0x1b && j+1 < len(s) && s[j+1] == '\\' {
				return j + 2
			}
			j++
		}
		return j
	case 'P', '^', '_': // DCS / PM / APC: terminated by ST
		j++
		for j < len(s) {
			if s[j] == 0x1b && j+1 < len(s) && s[j+1] == '\\' {
				return j + 2
			}
			j++
		}
		return j
	case '(', ')', '*', '+': // charset designation: one selector byte
		if j+1 < len(s) {
			return j + 2
		}
		return len(s)
	default: // single-final escapes: ESC 7 8 = > c D E M …
		return j + 1
	}
}
