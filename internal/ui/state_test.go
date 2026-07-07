package ui

import (
	"encoding/json"
	"testing"

	"tiramisu/internal/app"
)

// TestTabConfigRoundTrip guards the byte-compatibility promise: a persisted
// TabConfig must survive tabFromConfig → toConfig unchanged, so Fyne-written
// ~/.tiramisu/sessions/*.json stays interchangeable with the Wails app.
func TestTabConfigRoundTrip(t *testing.T) {
	orig := app.TabConfig{
		ID:            "tab-1730000000000-3",
		Name:          "refactor parser",
		WorkDir:       "/home/u/proj",
		SessionID:     "sess-abc",
		SoundOverride: "chime",
		ProfileID:     "p1",
		Model:         "opus",
		Provider:      "openrouter",
		WorkerModel:   "haiku",
		VisionModel:   "qwen-vl",
		ImageModel:    "sdxl",
		VideoModel:    "veo",
		Effort:        "high",
		ShellProfile:  "fish",
		Type:          "ide",
		OpenFiles:     []string{"a.go", "b.go"},
		ActiveFile:    "b.go",
	}
	got := tabFromConfig(orig).toConfig()

	// JSON must be byte-identical (field names + omitempty behavior).
	oj, _ := json.Marshal(orig)
	gj, _ := json.Marshal(got)
	if string(oj) != string(gj) {
		t.Fatalf("JSON differs:\n orig=%s\n got =%s", oj, gj)
	}
}

func TestDefaultTabName(t *testing.T) {
	cases := map[string]bool{"Tab 1": true, "Tab 42": true, "Tab": false, "refactor": false, "Tab 1x": false}
	for name, want := range cases {
		if isDefaultTabName(name) != want {
			t.Errorf("isDefaultTabName(%q) = %v, want %v", name, !want, want)
		}
	}
}

func TestAutoName(t *testing.T) {
	st := &TabState{Name: "Tab 3"}
	st.autoName("Fix the streaming bug in the agent loop that overflows context")
	// Matches the frontend's slice(0,30)+'…'.
	if want := "Fix the streaming bug in the a…"; st.Name != want {
		t.Fatalf("autoName truncation = %q, want %q", st.Name, want)
	}
	st2 := &TabState{Name: "renamed"}
	st2.autoName("should not change")
	if st2.Name != "renamed" {
		t.Fatalf("autoName clobbered a custom name: %q", st2.Name)
	}
}
