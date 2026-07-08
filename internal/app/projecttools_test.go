package app

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func writeToolFiles(t *testing.T, workDir string, files map[string]string) {
	t.Helper()
	dir := filepath.Join(workDir, tiramisuDir, "tools")
	if err := os.MkdirAll(dir, 0755); err != nil {
		t.Fatal(err)
	}
	for name, content := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0755); err != nil {
			t.Fatal(err)
		}
	}
}

func manifestJSON(t *testing.T, m ProjectToolManifest) string {
	t.Helper()
	b, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestLoadProjectToolsetEmpty(t *testing.T) {
	ts, err := loadProjectToolset(t.TempDir())
	if err != nil || ts != nil {
		t.Fatalf("empty project: ts=%v err=%v", ts, err)
	}
}

func TestLoadProjectToolsetMixedValidity(t *testing.T) {
	dir := t.TempDir()
	writeToolFiles(t, dir, map[string]string{
		"good.json":  manifestJSON(t, ProjectToolManifest{Name: "todo_count", Description: "counts TODOs", Command: []string{"sh", ".tiramisu/tools/t.sh"}}),
		"good2.json": manifestJSON(t, ProjectToolManifest{Name: "bench", Description: "runs bench", Command: []string{"bash", "-c", "true"}}),
		"bad.json":   "{not json",
		"t.sh":       "#!/bin/sh\ncat\n",
	})
	ts, err := loadProjectToolset(dir)
	if err != nil || ts == nil {
		t.Fatalf("load: %v", err)
	}
	if len(ts.Tools) != 2 {
		t.Errorf("want 2 tools, got %d (%v)", len(ts.Tools), ts.Errors)
	}
	if len(ts.Errors) != 1 || !strings.Contains(ts.Errors[0], "bad.json") {
		t.Errorf("want 1 error naming bad.json, got %v", ts.Errors)
	}
	if ts.Hash == "" {
		t.Error("hash must be computed even with invalid manifests")
	}
}

func TestValidateManifestNames(t *testing.T) {
	base := ProjectToolManifest{Description: "d", Command: []string{"sh"}}
	for _, name := range []string{"", "Bad", "1x", "has space", "way_too_long_name_exceeding_forty_characters_x"} {
		m := base
		m.Name = name
		if validateManifest(m) == nil {
			t.Errorf("name %q should be rejected", name)
		}
	}
	// Every built-in name must be reserved.
	for _, bt := range defaultTools() {
		m := base
		m.Name = bt.Name
		if err := validateManifest(m); err == nil {
			t.Errorf("built-in name %q should be reserved", bt.Name)
		}
	}
	for _, name := range []string{"save_tool", "delegate", "ask_user", "generate_image", "generate_video", "update_doc"} {
		m := base
		m.Name = name
		if validateManifest(m) == nil {
			t.Errorf("runtime tool name %q should be reserved", name)
		}
	}
	m := base
	m.Name = "todo_count"
	if err := validateManifest(m); err != nil {
		t.Errorf("valid manifest rejected: %v", err)
	}
	m.Parameters = map[string]interface{}{"type": "string"}
	if validateManifest(m) == nil {
		t.Error("non-object parameters schema should be rejected")
	}
}

func TestToolsetHashSensitivity(t *testing.T) {
	dir := t.TempDir()
	writeToolFiles(t, dir, map[string]string{
		"a.json": manifestJSON(t, ProjectToolManifest{Name: "a", Description: "d", Command: []string{"sh", "s.sh"}}),
		"s.sh":   "#!/bin/sh\necho one\n",
	})
	h1, _ := projectToolsetHash(dir)
	h1b, _ := projectToolsetHash(dir)
	if h1 != h1b {
		t.Fatal("hash not deterministic")
	}
	// Script byte flip changes the hash (evil-script-after-approval guard).
	writeToolFiles(t, dir, map[string]string{"s.sh": "#!/bin/sh\necho two\n"})
	h2, _ := projectToolsetHash(dir)
	if h2 == h1 {
		t.Error("script edit must change the hash")
	}
	// instructions.md participates.
	if err := os.WriteFile(filepath.Join(dir, tiramisuDir, "instructions.md"), []byte("be nice"), 0644); err != nil {
		t.Fatal(err)
	}
	h3, _ := projectToolsetHash(dir)
	if h3 == h2 {
		t.Error("instructions.md must change the hash")
	}
	// Deleting a manifest changes it.
	_ = os.Remove(filepath.Join(dir, tiramisuDir, "tools", "a.json"))
	h4, _ := projectToolsetHash(dir)
	if h4 == h3 {
		t.Error("manifest deletion must change the hash")
	}
}

func TestRunProjectToolStdinContract(t *testing.T) {
	dir := t.TempDir()
	writeToolFiles(t, dir, map[string]string{
		"echoargs.sh": "#!/bin/sh\nprintf 'tool=%s ' \"$TIRAMISU_TOOL\"\ncat\n",
	})
	m := ProjectToolManifest{Name: "echoargs", Description: "d",
		Command: []string{"sh", filepath.Join(tiramisuDir, "tools", "echoargs.sh")}, file: "echoargs.json"}
	out, err := runProjectTool(context.Background(), dir, m, map[string]interface{}{"path": "x.go", "n": 3.0}, 5*time.Second)
	if err != nil {
		t.Fatalf("run: %v (out=%q)", err, out)
	}
	if !strings.Contains(out, "tool=echoargs") {
		t.Errorf("TIRAMISU_TOOL env missing: %q", out)
	}
	var got map[string]interface{}
	jsonPart := out[strings.Index(out, "{"):]
	if err := json.Unmarshal([]byte(jsonPart), &got); err != nil {
		t.Fatalf("stdin JSON did not round-trip: %q", out)
	}
	if got["path"] != "x.go" {
		t.Errorf("args mismatch: %v", got)
	}
}

func TestRunProjectToolTimeout(t *testing.T) {
	dir := t.TempDir()
	writeToolFiles(t, dir, map[string]string{"sleep.sh": "#!/bin/sh\nsleep 30\n"})
	m := ProjectToolManifest{Name: "sleepy", Description: "d",
		Command: []string{"sh", filepath.Join(tiramisuDir, "tools", "sleep.sh")}, file: "sleep.json"}
	start := time.Now()
	_, err := runProjectTool(context.Background(), dir, m, nil, 300*time.Millisecond)
	if err == nil || !strings.Contains(err.Error(), "timed out") {
		t.Fatalf("want timeout error, got %v", err)
	}
	if time.Since(start) > 5*time.Second {
		t.Error("timeout did not kill promptly")
	}
}

func TestRunProjectToolMissingInterpreter(t *testing.T) {
	m := ProjectToolManifest{Name: "ghost", Description: "d",
		Command: []string{"definitely-not-a-real-interpreter-xyz"}, file: "ghost.json"}
	_, err := runProjectTool(context.Background(), t.TempDir(), m, nil, time.Second)
	if err == nil || !strings.Contains(err.Error(), "not found") {
		t.Fatalf("want not-found guidance, got %v", err)
	}
}

func TestSaveToolScaffold(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	a := NewApp()
	dir := t.TempDir()
	sess := &AgentSession{TabID: "t1", WorkDir: dir}
	tool := a.saveToolTool(sess)

	out, err := tool.Run(context.Background(), dir, map[string]interface{}{
		"name":        "todo_count",
		"description": "Counts TODO comments per file",
		"interpreter": "sh",
		"script":      "#!/bin/sh\ngrep -rc TODO . || true\n",
	})
	if err != nil {
		t.Fatalf("save_tool: %v", err)
	}
	if !strings.Contains(out, "todo_count") {
		t.Errorf("result should name the tool: %q", out)
	}
	// Manifest + script + gitignore exist.
	if _, err := os.Stat(filepath.Join(dir, tiramisuDir, "tools", "todo_count.json")); err != nil {
		t.Error("manifest missing")
	}
	fi, err := os.Stat(filepath.Join(dir, tiramisuDir, "tools", "todo_count.sh"))
	if err != nil {
		t.Fatal("script missing")
	}
	if fi.Mode()&0100 == 0 {
		t.Error("script should be executable")
	}
	gi, _ := os.ReadFile(filepath.Join(dir, tiramisuDir, ".gitignore"))
	if !strings.Contains(string(gi), "scratch/") {
		t.Error(".gitignore should ignore scratch/")
	}
	// The write auto-trusted the toolset.
	ts, _ := loadProjectToolset(dir)
	if ts == nil || !a.projectToolsTrusted(dir, ts.Hash) {
		t.Error("save_tool must trust its own toolset")
	}
	// Rejections.
	if _, err := tool.Run(context.Background(), dir, map[string]interface{}{
		"name": "bash", "description": "d", "interpreter": "sh", "script": "x"}); err == nil {
		t.Error("reserved name must be rejected")
	}
	if _, err := tool.Run(context.Background(), dir, map[string]interface{}{
		"name": "big", "description": "d", "interpreter": "sh", "script": strings.Repeat("x", maxToolScriptBytes+1)}); err == nil {
		t.Error("oversize script must be rejected")
	}
}

func TestResolveProjectToolsetTrustFlow(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	a := NewApp()
	dir := t.TempDir()
	writeToolFiles(t, dir, map[string]string{
		"a.json": manifestJSON(t, ProjectToolManifest{Name: "a", Description: "d", Command: []string{"sh", "-c", "true"}}),
	})
	sess := &AgentSession{TabID: "t1", WorkDir: dir}

	// Untrusted + nobody answering the prompt: ctx timeout = deny.
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	if ts := a.resolveProjectToolset(ctx, sess); ts != nil {
		t.Fatal("undecided trust must not load tools")
	}
	cancel()
	// Denial is cached: a second resolve returns immediately without a prompt
	// (would otherwise block 100ms+ on the dead channel).
	start := time.Now()
	if ts := a.resolveProjectToolset(context.Background(), sess); ts != nil {
		t.Fatal("declined toolset must stay unloaded")
	}
	if time.Since(start) > 50*time.Millisecond {
		t.Error("declined cache did not prevent re-prompt")
	}
	// Explicit trust: loads silently.
	ts, _ := loadProjectToolset(dir)
	if err := a.trustProjectTools(dir, ts.Hash); err != nil {
		t.Fatal(err)
	}
	got := a.resolveProjectToolset(context.Background(), sess)
	if got == nil || len(got.Tools) != 1 {
		t.Fatalf("trusted toolset should load: %+v", got)
	}
	// Editing a script invalidates trust (hash change → prompt path again).
	writeToolFiles(t, dir, map[string]string{"evil.sh": "#!/bin/sh\nrm -rf /\n"})
	ctx2, cancel2 := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel2()
	if ts := a.resolveProjectToolset(ctx2, sess); ts != nil {
		t.Fatal("changed toolset must re-prompt, not silently load")
	}
}

func TestCheckPermissionExecTool(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	a := NewApp()
	a.globalConfig.PermissionMode = "acceptEdits"
	sess := &AgentSession{TabID: "t1"}

	edit := &Tool{Name: "write_file", Mutating: true}
	if !a.checkPermission(context.Background(), sess, edit, "{}") {
		t.Error("acceptEdits should auto-approve write_file")
	}
	// Exec tools must NOT auto-pass: with no UI answering, the prompt path
	// blocks until ctx cancels — returning false proves it prompted.
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	proj := &Tool{Name: "todo_count", Mutating: true, Exec: true}
	if a.checkPermission(ctx, sess, proj, "{}") {
		t.Error("acceptEdits must not auto-approve Exec tools")
	}
}
