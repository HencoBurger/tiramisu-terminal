//go:build !linux

package app

// TerminalHidesInput can't tell here; what isn't on the screen is not recorded
// anyway.
func (a *App) TerminalHidesInput(termID string) bool { return false }
