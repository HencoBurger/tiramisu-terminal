package ui

import "bytes"

var (
	bracketedPasteStart = []byte("\x1b[200~")
	bracketedPasteEnd   = []byte("\x1b[201~")
)

// pasteInfo analyzes one terminal input write for the paste guard. multiline
// means delivering it runs or spans more than the visible line: an interior
// newline, or content plus a trailing terminator (which executes on arrival).
// Bracketed-paste wrappers are ignored for the analysis; single keystrokes
// (including bare Enter) are never multiline.
func pasteInfo(p []byte) (lines int, multiline bool) {
	payload := bytes.TrimPrefix(p, bracketedPasteStart)
	payload = bytes.TrimSuffix(payload, bracketedPasteEnd)
	if len(payload) <= 1 {
		return 1, false
	}
	norm := bytes.ReplaceAll(payload, []byte("\r\n"), []byte("\n"))
	norm = bytes.ReplaceAll(norm, []byte("\r"), []byte("\n"))
	terms := bytes.Count(norm, []byte("\n"))
	if terms == 0 {
		return 1, false
	}
	lines = terms
	if !bytes.HasSuffix(norm, []byte("\n")) {
		lines = terms + 1
	}
	return lines, true
}
