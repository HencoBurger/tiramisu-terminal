package ui

import (
	"testing"
	"time"

	"tiramisu/internal/app"
)

func TestFilterClaudeSessions(t *testing.T) {
	all := []app.ClaudeSessionEntry{
		{Title: "map-import", Cwd: "/home/u/code/fieldcanary"},
		{Title: "Logo design", Cwd: "/home/u/code/brand"},
	}
	if got := filterClaudeSessions(all, "FIELD map"); len(got) != 1 || got[0].Title != "map-import" {
		t.Fatalf("got %+v", got)
	}
	if got := filterClaudeSessions(all, ""); len(got) != 2 {
		t.Fatalf("empty query kept %d", len(got))
	}
}

func TestRelativeAge(t *testing.T) {
	for d, want := range map[time.Duration]string{
		10 * time.Second: "just now",
		5 * time.Minute:  "5 min ago",
		3 * time.Hour:    "3 h ago",
		30 * time.Hour:   "yesterday",
		72 * time.Hour:   "3 days ago",
	} {
		if got := relativeAge(d); got != want {
			t.Errorf("%v: got %q, want %q", d, got, want)
		}
	}
}

func TestMatchClaudeSession(t *testing.T) {
	all := []app.ClaudeSessionEntry{
		{SessionID: "a", Title: "Hardware"},              // newest, generated title
		{SessionID: "b", Title: "hardware", Named: true}, // older, named by the user
		{SessionID: "c", Title: "other"},
	}
	if e, ok := matchClaudeSession(all, "hardware"); !ok || e.SessionID != "b" {
		t.Fatalf("got %+v %v", e, ok)
	}
	if _, ok := matchClaudeSession(all, "hard"); ok {
		t.Fatal("partial name matched")
	}
}
