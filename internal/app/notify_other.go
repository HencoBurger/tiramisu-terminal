//go:build !linux

package app

// The freedesktop notification service is a Linux desktop thing; elsewhere
// notifications go through the notify-send fallback (if any).
func notifyBus(title, body string, onClick func()) bool { return false }
