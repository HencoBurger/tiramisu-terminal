package app

import (
	"github.com/aymanbagabas/go-pty"
	"golang.org/x/sys/unix"
)

// TerminalHidesInput reports whether a program in the terminal reads a line
// without showing it, as for a password. A shell's line editor doesn't have the
// terminal echo either, but it doesn't read by the line.
func (a *App) TerminalHidesInput(termID string) bool {
	a.termMu.RLock()
	defer a.termMu.RUnlock()
	s := a.terminals[termID]
	if s == nil {
		return false
	}
	p, ok := s.pty.(pty.UnixPty)
	if !ok {
		return false
	}
	hidden := false
	_ = p.Control(func(fd uintptr) {
		if t, err := unix.IoctlGetTermios(int(fd), unix.TCGETS); err == nil {
			hidden = t.Lflag&unix.ECHO == 0 && t.Lflag&unix.ICANON != 0
		}
	})
	return hidden
}
