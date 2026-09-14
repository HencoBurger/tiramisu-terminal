package ui

import (
	"reflect"
	"testing"
)

// The model picker matches every term anywhere in the ID, in any order, so a
// user can narrow hundreds of OpenRouter IDs with "opus 4.8" or "4.8 opus".
func TestFilterModelsTermsAnyOrder(t *testing.T) {
	all := []string{"", "anthropic/claude-opus-4.8", "anthropic/claude-opus-4.8:batch", "anthropic/claude-haiku-4.5", "openai/gpt-5", "google/gemini-3-pro"}
	cases := map[string][]string{
		"":               all,
		"   ":            all,
		"opus 4.8":       {"anthropic/claude-opus-4.8", "anthropic/claude-opus-4.8:batch"},
		"4.8 OPUS":       {"anthropic/claude-opus-4.8", "anthropic/claude-opus-4.8:batch"},
		"opus 4.8 batch": {"anthropic/claude-opus-4.8:batch"},
		"gemini":         {"google/gemini-3-pro"},
		"claude gpt":     nil,
	}
	for q, want := range cases {
		got := filterModels(all, q)
		if len(got) == 0 && len(want) == 0 {
			continue
		}
		if !reflect.DeepEqual(got, want) {
			t.Errorf("filterModels(%q) = %v, want %v", q, got, want)
		}
	}
}
