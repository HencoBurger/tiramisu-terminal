package ui

import (
	"strings"

	uv "github.com/charmbracelet/ultraviolet"
)

// wrapTokenMin is how long the unbroken token ending a full row must be for
// the next row to count as its continuation. URLs, hashes and paths split at
// the margin are far longer; an ordinary word that merely ends in the last
// column is shorter and keeps its line break (joining it would glue words).
const wrapTokenMin = 16

// selectionText rebuilds the text under a linear selection from the cells of
// a w-column grid (cell returns nil outside it). The emulator keeps no
// soft-wrap flag, so wrapped output is recognised from the cells themselves:
//
//   - A row whose text runs into the last column and ends in a long unbroken
//     token (a URL, hash or path) continues on the next row: no newline is
//     inserted. This covers the terminal's own soft wraps and the hard wraps
//     Ink apps such as Claude Code do at exactly the terminal width.
//   - A selection started at column c > 0 is a block: a later row whose first
//     c cells are blank is layout indent (Claude Code indents every wrapped
//     continuation line by two), so those cells are dropped. A row with
//     content left of c is copied whole.
//
// Trailing blanks are trimmed per row and wide-glyph placeholders are skipped.
func selectionText(w int, start, end cellPos, cell func(x, y int) *uv.Cell) string {
	var b strings.Builder
	joinNext := false
	for row := start.row; row <= end.row; row++ {
		c0, c1 := 0, w-1
		if row == start.row || (start.col > 0 && blankRun(cell, row, start.col)) {
			c0 = start.col
		}
		if row == end.row {
			c1 = end.col
		}
		line := rowText(cell, row, c0, c1, w)
		if row != start.row && !(joinNext && line != "") {
			b.WriteByte('\n')
		}
		b.WriteString(line)
		joinNext = wrapsToNextRow(cell, row, w, line)
	}
	return b.String()
}

// rowText is the text of cells c0..c1 of a row, trailing blanks trimmed.
func rowText(cell func(x, y int) *uv.Cell, row, c0, c1, w int) string {
	var line strings.Builder
	for x := c0; x <= c1 && x < w; x++ {
		c := cell(x, row)
		switch {
		case c == nil, c.Content == "" && c.Width != 0:
			line.WriteByte(' ')
		case c.Width == 0: // placeholder behind a wide glyph
		default:
			line.WriteString(c.Content)
		}
	}
	return strings.TrimRight(line.String(), " ")
}

// blankRun reports whether the first n cells of a row show nothing.
func blankRun(cell func(x, y int) *uv.Cell, row, n int) bool {
	for x := 0; x < n; x++ {
		if !cellBlank(cell(x, row)) {
			return false
		}
	}
	return true
}

// wrapsToNextRow reports whether a row's text was cut at the margin: it
// reaches the last column and ends in a long unbroken token. Full-width
// box-drawing rules reach the margin too but are never wrapped text.
func wrapsToNextRow(cell func(x, y int) *uv.Cell, row, w int, line string) bool {
	last := cell(w-1, row)
	if cellBlank(last) || ruleGlyph(last) {
		return false
	}
	tail := line[strings.LastIndexByte(line, ' ')+1:]
	return len(tail) >= wrapTokenMin
}

// cellBlank reports whether a cell shows nothing: out of range, untouched, or
// a written space. Wide-glyph placeholders belong to the glyph before them.
func cellBlank(c *uv.Cell) bool {
	return c == nil || (c.Width != 0 && strings.TrimSpace(c.Content) == "")
}

// ruleGlyph reports whether a cell draws a box-drawing or block element.
func ruleGlyph(c *uv.Cell) bool {
	if c == nil {
		return false
	}
	for _, r := range c.Content {
		return r >= 0x2500 && r <= 0x259F
	}
	return false
}
