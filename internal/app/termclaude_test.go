package app

import (
	"os"
	"path/filepath"
	"testing"
)

func TestParseStatPPID(t *testing.T) {
	ppid, ok := parseStatPPID([]byte("4242 (tmux: server (1)) S 17 4242 4242 0 -1"))
	if !ok || ppid != 17 {
		t.Fatalf("got %d %v, want 17 true", ppid, ok)
	}
	if _, ok := parseStatPPID([]byte("garbage")); ok {
		t.Fatal("garbage parsed")
	}
}

func TestReadClaudeSessionFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "77.json")
	rec := `{"pid":77,"sessionId":"368b9ac6-434e-484c-8b5d-be4c17240c3d","name":"fix tabs","nameSource":"user","status":"waiting","waitingFor":"approve Bash"}`
	if err := os.WriteFile(path, []byte(rec), 0644); err != nil {
		t.Fatal(err)
	}
	info, ok := readClaudeSessionFile(path, 77)
	if !ok || info.Name != "fix tabs" || info.NameSource != "user" || info.Status != ClaudeWaiting {
		t.Fatalf("got %+v %v", info, ok)
	}
	if _, ok := readClaudeSessionFile(path, 78); ok {
		t.Fatal("record for another pid accepted")
	}
}

func TestResumeCommand(t *testing.T) {
	i := TermClaudeInfo{SessionID: "368b9ac6-434e-484c-8b5d-be4c17240c3d"}
	if got := i.ResumeCommand(); got != "claude --resume 368b9ac6-434e-484c-8b5d-be4c17240c3d" {
		t.Fatalf("got %q", got)
	}
	i.Env = []string{"HOME=/home/o'neil/alt"}
	want := `env 'HOME=/home/o'\''neil/alt' claude --resume 368b9ac6-434e-484c-8b5d-be4c17240c3d`
	if got := i.ResumeCommand(); got != want {
		t.Fatalf("got %q, want %q", got, want)
	}
	if got := (TermClaudeInfo{SessionID: "x; rm -rf ~"}).ResumeCommand(); got != "" {
		t.Fatalf("unsafe id produced %q", got)
	}
}

func TestReadClaudeTranscriptMeta(t *testing.T) {
	path := filepath.Join(t.TempDir(), "s.jsonl")
	body := `{"type":"custom-title","customTitle":"old name","sessionId":"s"}
{"type":"user","cwd":"/home/u/my \"proj\"","message":{"content":"hi"}}
{"type":"ai-title","aiTitle":"Generated title","sessionId":"s"}
{"type":"last-prompt","lastPrompt":"do the\nthing","sessionId":"s"}
{"type":"custom-title","customTitle":"new name","sessionId":"s"}
`
	if err := os.WriteFile(path, []byte(body), 0644); err != nil {
		t.Fatal(err)
	}
	m := readClaudeTranscriptMeta(path)
	if m.custom != "new name" || m.ai != "Generated title" || m.lastPrompt != "do the thing" || m.cwd != `/home/u/my "proj"` {
		t.Fatalf("got %+v", m)
	}
}

func TestSharedProcChildren(t *testing.T) {
	a := sharedProcChildren()
	if a == nil {
		t.Skip("no /proc")
	}
	if len(a[os.Getppid()]) == 0 {
		t.Errorf("this process is missing from its parent's children")
	}
	// A second caller inside the window reuses the scan instead of walking
	// /proc again.
	b := sharedProcChildren()
	a[-1] = []int{1}
	if _, same := b[-1]; !same {
		t.Error("the scan was repeated instead of shared")
	}
	delete(a, -1)
}
