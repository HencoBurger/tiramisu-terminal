package ui

import (
	"strings"
	"testing"

	"fyne.io/fyne/v2/test"
	uv "github.com/charmbracelet/ultraviolet"
)

// copyText feeds raw output to an 80x24 test view and returns what a
// selection from start to end would put on the clipboard.
func copyText(t *testing.T, out string, start, end cellPos) string {
	t.Helper()
	v := newTestView()
	v.emWrite([]byte(out))
	v.emMu.Lock()
	defer v.emMu.Unlock()
	sbLen := v.em.ScrollbackLen()
	return selectionText(v.em.Width(), start, end, func(x, y int) *uv.Cell {
		return v.viewportCell(x, y, 0, sbLen)
	})
}

// Claude Code hard-wraps a long URL at exactly the terminal width and indents
// every continuation line by two. Selected from the URL's first character,
// it must paste back as one URL: no newlines, no indent spaces.
func TestCopyJoinsHardWrappedURL(t *testing.T) {
	p1 := "https://example.com/authorize?request_uri=" + strings.Repeat("a", 36) // 78 cols
	p2 := strings.Repeat("b", 78)
	p3 := "cccc&id=d-1"
	out := "  " + p1 + "\r\n  " + p2 + "\r\n  " + p3 + "\r\n"
	got := copyText(t, out, cellPos{2, 0}, cellPos{79, 2})
	if want := p1 + p2 + p3; got != want {
		t.Fatalf("copied %q\nwant   %q", got, want)
	}
}

// A long token the terminal soft-wrapped itself (echo $URL) is one line.
func TestCopyJoinsSoftWrappedToken(t *testing.T) {
	tok := strings.Repeat("0123456789", 20) // 200 cols: rows of 80, 80, 40
	got := copyText(t, tok, cellPos{0, 0}, cellPos{79, 2})
	if got != tok {
		t.Fatalf("copied %q, want the unbroken token", got)
	}
}

// Prose keeps its line breaks; the block indent left of the selection start is
// dropped from every row, but a row with content there is copied whole.
func TestCopyDedentsToSelectionStart(t *testing.T) {
	out := "  The quick brown fox\r\n  jumps over\r\n+ a diff line\r\n  the lazy dog\r\n"
	got := copyText(t, out, cellPos{2, 0}, cellPos{79, 3})
	if want := "The quick brown fox\njumps over\n+ a diff line\nthe lazy dog"; got != want {
		t.Fatalf("copied %q\nwant   %q", got, want)
	}
	// Started at column 0, nothing is an indent.
	got = copyText(t, out, cellPos{0, 0}, cellPos{79, 1})
	if want := "  The quick brown fox\n  jumps over"; got != want {
		t.Fatalf("from column 0 copied %q\nwant %q", got, want)
	}
}

// A row that happens to end in the last column with an ordinary word is not a
// wrap: joining it would glue "word" to the next line's first word.
func TestCopyKeepsBreakAfterShortWordAtMargin(t *testing.T) {
	row := strings.Repeat("a ", 37) + "word12" // exactly 80 cols
	got := copyText(t, row+"\r\nnext line\r\n", cellPos{0, 0}, cellPos{79, 1})
	if want := row + "\nnext line"; got != want {
		t.Fatalf("copied %q\nwant   %q", got, want)
	}
}

// Full-width box-drawing rules reach the margin but never continue.
func TestCopyKeepsBreakAfterRule(t *testing.T) {
	rule := strings.Repeat("─", 80)
	got := copyText(t, rule+"\r\ntext\r\n", cellPos{0, 0}, cellPos{79, 1})
	if want := rule + "\ntext"; got != want {
		t.Fatalf("copied %q\nwant   %q", got, want)
	}
}

// A blank row after a wrapped-looking one is a real paragraph break.
func TestCopyKeepsBlankLineAfterFullRow(t *testing.T) {
	tok := strings.Repeat("x", 80)
	got := copyText(t, tok+"\r\n\r\nnext\r\n", cellPos{0, 0}, cellPos{79, 2})
	if want := tok + "\n\nnext"; got != want {
		t.Fatalf("copied %q\nwant   %q", got, want)
	}
}

// Wide glyphs occupy two cells; the placeholder cell must not become a space.
func TestCopySkipsWidePlaceholders(t *testing.T) {
	got := copyText(t, "日本x  ", cellPos{0, 0}, cellPos{79, 0})
	if got != "日本x" {
		t.Fatalf("copied %q, want %q", got, "日本x")
	}
}

// End to end through the widget path: drag-select puts the text on the
// clipboard with the same rules.
func TestCopySelectionViewportToClipboard(t *testing.T) {
	a := test.NewApp()
	a.Clipboard().SetContent("")
	v := newTestView()
	v.emWrite([]byte("  " + strings.Repeat("u", 78) + "\r\n  tail\r\n"))
	v.selAnchor, v.selHead = cellPos{2, 0}, cellPos{79, 1}
	v.copySelection()
	if got, want := a.Clipboard().Content(), strings.Repeat("u", 78)+"tail"; got != want {
		t.Fatalf("clipboard %q\nwant      %q", got, want)
	}
}
