package ui

import (
	"fmt"
	"strconv"
	"strings"

	"fyne.io/fyne/v2"
)

// keyChord is a parsed keybinding: one key plus at least one modifier.
type keyChord struct {
	Key fyne.KeyName
	Mod fyne.KeyModifier
}

// defaultKeybindings are the stock app-level bindings; GlobalConfig.Keybindings
// overrides per action. Pane-adjacent actions default to ctrl+shift chords
// because focused terminal panes eat plain ctrl+<key>.
var defaultKeybindings = map[string]string{
	"new-tab":         "ctrl+t",
	"close-tab":       "ctrl+shift+w",
	"next-tab":        "ctrl+tab",
	"prev-tab":        "ctrl+shift+tab",
	"switch-session":  "ctrl+shift+s",
	"toggle-sessions": "ctrl+shift+b",
	"claude-session":  "ctrl+shift+r",
	"history":         "ctrl+shift+h",
	"split-right":     "ctrl+shift+e",
	"split-down":      "ctrl+shift+o",
	"close-pane":      "ctrl+shift+x",
}

// keybindActions is the settings-page display order.
var keybindActions = []string{
	"new-tab", "close-tab", "next-tab", "prev-tab",
	"switch-session", "toggle-sessions", "claude-session", "history", "split-right", "split-down", "close-pane",
}

// effectiveKeybindings merges the config overrides onto the defaults.
func effectiveKeybindings(overrides map[string]string) map[string]string {
	out := make(map[string]string, len(defaultKeybindings))
	for a, s := range defaultKeybindings {
		out[a] = s
	}
	for a, s := range overrides {
		if _, known := out[a]; known && s != "" {
			out[a] = s
		}
	}
	return out
}

// parseChord parses "ctrl+shift+t"-style specs (case- and order-insensitive
// for modifiers; the last token is the key).
func parseChord(s string) (keyChord, error) {
	var c keyChord
	parts := strings.Split(strings.ToLower(strings.TrimSpace(s)), "+")
	if len(parts) == 0 || parts[len(parts)-1] == "" {
		return c, fmt.Errorf("empty binding")
	}
	for _, m := range parts[:len(parts)-1] {
		switch strings.TrimSpace(m) {
		case "ctrl", "control":
			c.Mod |= fyne.KeyModifierControl
		case "shift":
			c.Mod |= fyne.KeyModifierShift
		case "alt":
			c.Mod |= fyne.KeyModifierAlt
		case "super", "meta", "cmd":
			c.Mod |= fyne.KeyModifierSuper
		default:
			return c, fmt.Errorf("unknown modifier %q", m)
		}
	}
	key, ok := lookupKeyName(strings.TrimSpace(parts[len(parts)-1]))
	if !ok {
		return c, fmt.Errorf("unknown key %q", parts[len(parts)-1])
	}
	c.Key = key
	if c.Mod == 0 {
		return c, fmt.Errorf("binding needs at least one modifier (e.g. ctrl+%s)", parts[len(parts)-1])
	}
	return c, nil
}

// chordString renders the canonical form of a chord (modifier order fixed).
func chordString(c keyChord) string {
	var b []string
	if c.Mod&fyne.KeyModifierControl != 0 {
		b = append(b, "ctrl")
	}
	if c.Mod&fyne.KeyModifierShift != 0 {
		b = append(b, "shift")
	}
	if c.Mod&fyne.KeyModifierAlt != 0 {
		b = append(b, "alt")
	}
	if c.Mod&fyne.KeyModifierSuper != 0 {
		b = append(b, "super")
	}
	return strings.Join(append(b, strings.ToLower(string(c.Key))), "+")
}

var specialKeys = map[string]fyne.KeyName{
	"tab": fyne.KeyTab, "space": fyne.KeySpace,
	"enter": fyne.KeyReturn, "return": fyne.KeyReturn,
	"escape": fyne.KeyEscape, "esc": fyne.KeyEscape,
	"up": fyne.KeyUp, "down": fyne.KeyDown, "left": fyne.KeyLeft, "right": fyne.KeyRight,
	"home": fyne.KeyHome, "end": fyne.KeyEnd,
	"pageup": fyne.KeyPageUp, "pagedown": fyne.KeyPageDown,
	"insert": fyne.KeyInsert, "delete": fyne.KeyDelete, "backspace": fyne.KeyBackspace,
	"minus": fyne.KeyMinus, "equal": fyne.KeyEqual, "comma": fyne.KeyComma,
	"period": fyne.KeyPeriod, "slash": fyne.KeySlash, "backslash": fyne.KeyBackslash,
	"semicolon": fyne.KeySemicolon, "apostrophe": fyne.KeyApostrophe,
}

func lookupKeyName(tok string) (fyne.KeyName, bool) {
	if len(tok) == 1 {
		switch r := tok[0]; {
		case r >= 'a' && r <= 'z':
			return fyne.KeyName(strings.ToUpper(tok)), true
		case r >= '0' && r <= '9':
			return fyne.KeyName(tok), true
		}
	}
	if k, ok := specialKeys[tok]; ok {
		return k, true
	}
	if strings.HasPrefix(tok, "f") && len(tok) > 1 {
		if n, err := strconv.Atoi(tok[1:]); err == nil && n >= 1 && n <= 12 {
			return fyne.KeyName("F" + strconv.Itoa(n)), true
		}
	}
	return "", false
}
