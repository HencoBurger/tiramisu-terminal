package ui

import (
	"testing"

	"fyne.io/fyne/v2"
)

func TestParseChordDefaults(t *testing.T) {
	// Every default binding must parse and round-trip to itself.
	for action, spec := range defaultKeybindings {
		c, err := parseChord(spec)
		if err != nil {
			t.Fatalf("default %s = %q does not parse: %v", action, spec, err)
		}
		if got := chordString(c); got != spec {
			t.Errorf("%s: round-trip %q -> %q", action, spec, got)
		}
	}
}

func TestParseChordInsensitivity(t *testing.T) {
	a, err1 := parseChord("Shift+Ctrl+T")
	b, err2 := parseChord("ctrl+shift+t")
	if err1 != nil || err2 != nil {
		t.Fatalf("errors: %v %v", err1, err2)
	}
	if a != b {
		t.Errorf("modifier order/case should not matter: %+v vs %+v", a, b)
	}
}

func TestParseChordSpecials(t *testing.T) {
	cases := map[string]keyChord{
		"ctrl+tab":      {Key: fyne.KeyTab, Mod: fyne.KeyModifierControl},
		"alt+enter":     {Key: fyne.KeyReturn, Mod: fyne.KeyModifierAlt},
		"ctrl+f5":       {Key: fyne.KeyName("F5"), Mod: fyne.KeyModifierControl},
		"super+9":       {Key: fyne.KeyName("9"), Mod: fyne.KeyModifierSuper},
		"ctrl+shift+up": {Key: fyne.KeyUp, Mod: fyne.KeyModifierControl | fyne.KeyModifierShift},
	}
	for spec, want := range cases {
		got, err := parseChord(spec)
		if err != nil {
			t.Errorf("%q: %v", spec, err)
			continue
		}
		if got != want {
			t.Errorf("%q: got %+v want %+v", spec, got, want)
		}
	}
}

func TestParseChordInvalid(t *testing.T) {
	for _, spec := range []string{"", "t", "ctrl+", "bogus+t", "ctrl+notakey", "ctrl+f13"} {
		if _, err := parseChord(spec); err == nil {
			t.Errorf("%q should not parse", spec)
		}
	}
}

func TestEffectiveKeybindings(t *testing.T) {
	eff := effectiveKeybindings(map[string]string{
		"close-tab": "ctrl+shift+q",
		"unknown":   "ctrl+u", // unknown actions ignored
		"new-tab":   "",       // empty override ignored
	})
	if eff["close-tab"] != "ctrl+shift+q" {
		t.Errorf("override lost: %q", eff["close-tab"])
	}
	if eff["new-tab"] != defaultKeybindings["new-tab"] {
		t.Errorf("empty override should fall back: %q", eff["new-tab"])
	}
	if _, ok := eff["unknown"]; ok {
		t.Error("unknown action leaked into effective set")
	}
}
