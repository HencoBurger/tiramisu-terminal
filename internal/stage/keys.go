package stage

import (
	"fmt"
	"strings"
	"unicode/utf8"
)

// X keysyms for the keys that have no character of their own.
var keyNames = map[string]uint32{
	"return": 0xff0d, "enter": 0xff0d, "tab": 0xff09, "escape": 0xff1b, "esc": 0xff1b,
	"backspace": 0xff08, "delete": 0xffff, "del": 0xffff, "insert": 0xff63,
	"home": 0xff50, "end": 0xff57, "pageup": 0xff55, "pagedown": 0xff56,
	"left": 0xff51, "up": 0xff52, "right": 0xff53, "down": 0xff54,
	"space": 0x20, "plus": '+', "minus": '-', "menu": 0xff67, "print": 0xff61,
	"shift": 0xffe1, "ctrl": 0xffe3, "control": 0xffe3, "alt": 0xffe9,
	"super": 0xffeb, "meta": 0xffeb, "win": 0xffeb, "cmd": 0xffeb,
}

const (
	symShift  = 0xffe1
	symReturn = 0xff0d
	symTab    = 0xff09
)

func init() {
	for i := uint32(1); i <= 12; i++ {
		keyNames[fmt.Sprintf("f%d", i)] = 0xffbe + i - 1
	}
}

// parseChord turns "ctrl+shift+t" into keysyms in the order to press them.
func parseChord(s string) ([]uint32, error) {
	if strings.TrimSpace(s) == "" {
		return nil, fmt.Errorf("key needs keys, such as \"ctrl+s\"")
	}
	if s == "+" {
		return []uint32{'+'}, nil
	}
	var syms []uint32
	for _, part := range strings.Split(s, "+") {
		part = strings.TrimSpace(part)
		if sym, ok := keyNames[strings.ToLower(strings.ReplaceAll(part, "_", ""))]; ok {
			syms = append(syms, sym)
			continue
		}
		if utf8.RuneCountInString(part) != 1 {
			return nil, fmt.Errorf("unknown key %q in %q", part, s)
		}
		r, _ := utf8.DecodeRuneInString(part)
		syms = append(syms, runeKeysym(r))
	}
	return syms, nil
}

// runeKeysym is the keysym that types r.
func runeKeysym(r rune) uint32 {
	switch {
	case r == '\n' || r == '\r':
		return symReturn
	case r == '\t':
		return symTab
	case r >= 0x20 && r <= 0x7e, r >= 0xa0 && r <= 0xff:
		return uint32(r)
	}
	return 0x01000000 | uint32(r)
}
