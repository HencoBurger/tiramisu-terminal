package ui

import (
	"regexp"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	uv "github.com/charmbracelet/ultraviolet"

	"tiramisu/internal/app"
)

// What the user entered is read off the screen when they press Enter, from
// behind the prompt: keystrokes alone don't tell what Tab or the shell's own
// history made of the line. It also means that what a program doesn't show, a
// password above all, is never recorded.

// typedLine is the line being typed.
type typedLine struct {
	open   bool
	prompt string // what was left of the cursor when the line was begun
	col    int    // where the cursor was
	keys   string // as typed
	sure   bool   // only text was typed, so keys is all there is to it
}

// noteTyped follows the user's keystrokes, before they are sent.
func (v *termView) noteTyped(b []byte) {
	s, l := string(b), &v.typed
	enter := s == "\r" || s == "\n"
	if v.altScreen() { // an editor or the like: not something one enters
		*l = typedLine{}
		if enter { // but the Claude CLI may be one, with a history of its own
			v.onEntered("", time.Now())
		}
		return
	}
	if !l.open {
		l.prompt, l.col = v.beforeCursor()
		l.open, l.sure, l.keys = true, true, ""
	}
	switch {
	case enter:
		// Counted before the look: what shows up in between is then either seen
		// or new.
		text, late, before := "", false, v.countOnScreen(l.prompt+l.keys)
		if v.hidesInput == nil || !v.hidesInput() {
			text, late = v.enteredText(*l)
		}
		at := time.Now()
		if late {
			line, entered := *l, v.onEntered
			time.AfterFunc(typedEcho, func() {
				if v.countOnScreen(line.prompt+line.keys) <= before {
					line.keys = ""
				}
				entered(strings.TrimRight(line.keys, " "), at)
			})
		} else {
			v.onEntered(text, at)
		}
		*l = typedLine{}
	case s == "\x03" || s == "\x04": // the line is dropped
		*l = typedLine{}
	case s == "\x7f":
		_, n := utf8.DecodeLastRuneInString(l.keys)
		l.keys = l.keys[:len(l.keys)-n]
	case strings.ContainsAny(s, "\r\n"):
		v.notePastedLines(s)
	case strings.IndexFunc(s, unicode.IsControl) >= 0:
		l.sure = false
	default:
		l.keys += s
	}
}

// typedEcho is how long what was entered gets to show up on the screen.
const typedEcho = 500 * time.Millisecond

// notePastedLines handles a paste that enters lines by itself. Those that show
// up on the screen are recorded.
func (v *termView) notePastedLines(s string) {
	l := &v.typed
	if l.sure {
		s = l.keys + s
	}
	lines := strings.Split(strings.ReplaceAll(strings.ReplaceAll(s, "\r\n", "\n"), "\r", "\n"), "\n")
	last := len(lines) - 1
	// The rest is on a line whose prompt isn't there yet.
	*l = typedLine{open: lines[last] != "", col: -1, keys: lines[last], sure: true}
	if v.hidesInput != nil && v.hidesInput() {
		return
	}
	// A password isn't shown, but the same word may well be there already.
	entered, before, at := v.onEntered, make([]int, last), time.Now()
	for i, line := range lines[:last] {
		before[i] = v.countOnScreen(line)
	}
	time.AfterFunc(typedEcho, func() {
		for i, line := range lines[:last] {
			if v.countOnScreen(line) > before[i] {
				entered(line, at.Add(time.Duration(i)*time.Millisecond)) // in this order
			}
		}
	})
}

func (v *termView) altScreen() bool {
	v.emMu.Lock()
	defer v.emMu.Unlock()
	return v.em.IsAltScreen()
}

// rawRow is a row's text as it is, blanks included. Called with emMu held.
func (v *termView) rawRow(y, from, to int) string {
	var b strings.Builder
	for x := from; x < to; x++ {
		switch c := v.em.CellAt(x, y); {
		case c == nil, c.Content == "" && c.Width != 0:
			b.WriteByte(' ')
		default: // nothing for the second half of a wide character
			b.WriteString(c.Content)
		}
	}
	return b.String()
}

func (v *termView) beforeCursor() (string, int) {
	v.emMu.Lock()
	defer v.emMu.Unlock()
	cur := v.em.CursorPosition()
	return v.rawRow(cur.Y, 0, cur.X), cur.X
}

var (
	reverseSearchRe = regexp.MustCompile("^\\((?:reverse|forward|failed|i-search|[ -])+\\)?[^`]*`[^']*': (.*)$")
	maskedRe        = regexp.MustCompile(`^[*•●·]+$`)
)

// enteredText is the text of the line being entered, "" if there is none to be
// seen. late says that it may still show up: it was typed only just now, or the
// other end is far away.
func (v *termView) enteredText(l typedLine) (text string, late bool) {
	shown, found := v.shownLine(l)
	if !found {
		// The prompt came up while typing, or is no longer there.
		if before, _ := v.beforeCursor(); l.sure && strings.TrimSpace(l.keys) != "" && strings.HasSuffix(before, l.keys) {
			return strings.TrimRight(l.keys, " "), false
		}
		return "", false
	}
	shown = strings.TrimRight(shown, " ")
	if strings.TrimSpace(shown) == "" {
		return "", l.sure && strings.TrimSpace(l.keys) != ""
	}
	if maskedRe.MatchString(shown) && shown != l.keys {
		return "", false
	}
	// The screen may be a few keys behind, or show a suggestion of the shell's
	// as well.
	if l.sure && l.keys != "" {
		return strings.TrimRight(l.keys, " "), false
	}
	return shown, false
}

// shownLine reads what stands behind the line's prompt.
func (v *termView) shownLine(l typedLine) (string, bool) {
	v.emMu.Lock()
	defer v.emMu.Unlock()
	w, h, cur := v.em.Width(), v.em.Height(), v.em.CursorPosition()
	if m := reverseSearchRe.FindStringSubmatch(v.rawRow(cur.Y, 0, w)); m != nil {
		return m[1], true
	}
	if l.col < 0 || l.col >= w {
		return "", false
	}
	full := func(y int) bool { return !cellBlank(v.em.CellAt(w-1, y)) }
	top := cur.Y
	if l.col == 0 { // no prompt
		for top > 0 && full(top-1) {
			top--
		}
	} else {
		for top >= 0 && v.rawRow(top, 0, l.col) != l.prompt {
			top--
		}
		if top < 0 {
			return "", false
		}
	}
	var b strings.Builder
	from := l.col
	for y := top; y < h; y++ {
		row := v.rawRow(y, from, w)
		from = 0
		text := strings.TrimRight(row, " ")
		if y >= cur.Y && !full(y) {
			b.WriteString(text)
			break
		}
		if len(row)-len(text) > 1 { // it ends here, and the line has more
			row = text + "\n"
		}
		b.WriteString(row)
	}
	return b.String(), true
}

// countOnScreen counts how often a text is on the screen or a little above it,
// however it is wrapped.
func (v *termView) countOnScreen(text string) int {
	squeeze := func(s string) string {
		return strings.Map(func(r rune) rune {
			if unicode.IsSpace(r) {
				return -1
			}
			return r
		}, s)
	}
	want := squeeze(text)
	if want == "" {
		return 0
	}
	v.emMu.Lock()
	defer v.emMu.Unlock()
	w := v.em.Width()
	var b strings.Builder
	n := v.em.ScrollbackLen()
	for y := max(0, n-200); y < n; y++ {
		b.WriteString(rowText(func(x, y int) *uv.Cell { return v.em.ScrollbackCellAt(x, y) }, y, 0, w-1, w))
	}
	for y := 0; y < v.em.Height(); y++ {
		b.WriteString(v.rawRow(y, 0, w))
	}
	return strings.Count(squeeze(b.String()), want)
}

// recordEntered adds what the user entered in a pane to the history. The text is
// "" if it can't be seen.
func (p *termPane) recordEntered(text string, at time.Time) {
	a := p.panel.ui.app
	dir := a.TerminalShellDir(p.id) // before the command changes it
	go func() {
		if c, ok := a.TerminalClaudeSession(p.id); ok {
			a.LinkClaudeSession(c.SessionID, p.id)
			// It is in the CLI's own history in a moment.
			time.Sleep(2 * time.Second)
			a.CopyClaudeHistory()
			return
		}
		// As with bash's ignorespace, a space in front keeps it private.
		if !strings.HasPrefix(text, " ") {
			a.RecordInput(app.InputShell, p.id, text, dir, at)
		}
	}()
}
