package app

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func historyApp(t *testing.T) (*App, string) {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("CLAUDE_CONFIG_DIR", "")
	a := NewApp()
	a.KeepSecretsInMemory()
	dir := filepath.Join(home, ".claude")
	_ = os.MkdirAll(filepath.Join(dir, "paste-cache"), 0o755)
	return a, dir
}

func claudeEnters(t *testing.T, dir string, at int64, text string, pasted map[string]claudePaste) {
	t.Helper()
	line, _ := json.Marshal(map[string]any{"display": text, "timestamp": at, "project": "/p", "pastedContents": pasted})
	f, err := os.OpenFile(filepath.Join(dir, "history.jsonl"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	fmt.Fprintf(f, "%s\n", line)
}

func texts(t *testing.T, a *App) []string {
	t.Helper()
	list, err := a.InputHistory()
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, e := range list {
		// Other Claudes running on this computer have histories too.
		if e.Kind != InputClaude || e.Dir == "/p" {
			out = append(out, e.Text)
		}
	}
	return out
}

func TestInputHistory(t *testing.T) {
	a, dir := historyApp(t)
	_ = os.WriteFile(filepath.Join(dir, "paste-cache", "ab12.txt"), []byte("long\ntext"), 0o600)
	claudeEnters(t, dir, 1000, "look: [Pasted text #1 +2 lines] and [Pasted text #2]",
		map[string]claudePaste{"1": {Hash: "ab12"}, "2": {Hash: "../../etc"}})
	a.RecordInput(InputShell, "t", "make <all> & run", "/src", time.Now())
	a.RecordInput(InputShell, "t", "  ", "/src", time.Now())
	want := []string{"make <all> & run", "look: long\ntext and [Pasted text #2]"}
	for range 2 { // nothing is copied twice
		if got := texts(t, a); fmt.Sprint(got) != fmt.Sprint(want) {
			t.Fatalf("%q", got)
		}
	}
	if fi, _ := os.Stat(filepath.Join(os.Getenv("HOME"), ".tiramisu", "history.jsonl")); fi == nil || fi.Mode().Perm() != 0o600 {
		t.Errorf("others can read it: %v", fi)
	}

	claudeEnters(t, dir, 2000, "second", nil)
	list, _ := a.InputHistory()
	for _, e := range list {
		if e.Text == "second" {
			if err := a.DeleteInput(e); err != nil {
				t.Fatal(err)
			}
		}
	}
	if got := texts(t, a); len(got) != 2 {
		t.Fatalf("after removing one: %q", got)
	}

	// The CLI rewrote its file, shorter.
	_ = os.Remove(filepath.Join(dir, "history.jsonl"))
	claudeEnters(t, dir, 2000, "second", nil)
	claudeEnters(t, dir, 3000, "3", nil)
	if got := texts(t, a); len(got) != 3 || got[1] != "3" {
		t.Fatalf("after a rewrite: %q", got)
	}

	if err := a.ClearInputHistory(); err != nil {
		t.Fatal(err)
	}
	if got := texts(t, a); len(got) != 0 {
		t.Fatalf("after clearing: %q", got)
	}
}

func TestInputHistoryOff(t *testing.T) {
	a, dir := historyApp(t)
	a.globalConfig.DisableInputHistory = true
	claudeEnters(t, dir, 1000, "private", nil)
	a.RecordInput(InputShell, "t", "private", "", time.Now())
	a.CopyClaudeHistory()
	a.globalConfig.DisableInputHistory = false
	claudeEnters(t, dir, 2000, "public", nil)
	if got := texts(t, a); len(got) != 1 || got[0] != "public" {
		t.Fatalf("%q", got)
	}
}

func TestInputHistoryHidesSecrets(t *testing.T) {
	a, _ := historyApp(t)
	a.SessionOf = func(string) string { return "s" }
	if err := a.SetSessionSecrets("s", []SessionSecret{{Name: "key", Value: "hunter22"}}); err != nil {
		t.Fatal(err)
	}
	a.RecordInput(InputShell, "term", "curl -H hunter22", "", time.Now())
	if got := texts(t, a); len(got) != 1 || got[0] != "curl -H [secret key]" {
		t.Fatalf("%q", got)
	}
}

func TestInputHistoryFromSeveralWindows(t *testing.T) {
	a, dir := historyApp(t)
	b := NewApp()
	b.KeepSecretsInMemory()
	for i := range 20 {
		claudeEnters(t, dir, int64(1000+i), "c", nil)
	}
	var wg sync.WaitGroup
	for _, x := range []*App{a, b} {
		for range 20 {
			wg.Add(1)
			go func() {
				defer wg.Done()
				x.RecordInput(InputShell, "t", "s", "", time.Now())
				x.CopyClaudeHistory()
			}()
		}
	}
	wg.Wait()
	if got := texts(t, a); len(got) != 60 {
		t.Fatalf("%d entries, want 60", len(got))
	}
}

func TestInputHistorySessions(t *testing.T) {
	a, dir := historyApp(t)
	a.SessionOf = func(id string) string { return "of-" + id[:1] }
	enter := func(at int64, text, claude string) {
		line, _ := json.Marshal(map[string]any{"display": text, "timestamp": at, "project": "/p", "sessionId": claude})
		f, err := os.OpenFile(filepath.Join(dir, "history.jsonl"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
		if err != nil {
			t.Fatal(err)
		}
		defer f.Close()
		fmt.Fprintf(f, "%s\n", line)
	}
	check := func(want map[string]string) {
		t.Helper()
		list, err := a.InputHistory()
		if err != nil {
			t.Fatal(err)
		}
		for _, e := range list {
			if e.Kind == InputClaude && e.Dir != "/p" {
				continue // of a Claude running on this computer
			}
			got := strings.Trim(e.Session+" "+e.Tab, " ")
			if w, ok := want[e.Text]; ok && got != w {
				t.Errorf("%q is of %q, want %q", e.Text, got, w)
			}
			delete(want, e.Text)
		}
		if len(want) > 0 {
			t.Errorf("missing: %v", want)
		}
	}
	enter(1000, "old", "aaaa-1111")
	enter(1001, "older, in no tab", "bbbb-2222")
	a.LinkClaudeSession("cccc-3333", "x/p2")
	enter(1002, "now", "cccc-3333")
	a.RecordInput(InputShell, "y/p3", "ls", "", time.Now())
	check(map[string]string{"old": "", "older, in no tab": "", "now": "of-x x", "ls": "of-y y"})

	// A tab turns out to have the old conversation.
	ws := WindowSession{ID: "shop", Tabs: []TabConfig{{ID: "t", ResumeCommand: "env 'HOME=/h' claude --resume aaaa-1111"}}}
	if err := a.SaveWindowSessionFile(ws); err != nil {
		t.Fatal(err)
	}
	check(map[string]string{"old": "shop t", "older, in no tab": "", "now": "of-x x"})

	// Which session was filled in doesn't get in the way of removing it.
	list, _ := a.InputHistory()
	for _, e := range list {
		if e.Text == "old" && e.Dir == "/p" {
			_ = a.DeleteInput(e)
		}
	}
	list, _ = a.InputHistory()
	for _, e := range list {
		if e.Text == "old" && e.Dir == "/p" {
			t.Error("not removed")
		}
	}
}
