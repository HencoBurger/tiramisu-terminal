package app

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"tiramisu/internal/stage"
)

// checkFixture is an app with a project that has the reminder on.
type checkFixture struct {
	*testing.T
	a   *App
	dir string
}

func newCheck(t *testing.T) checkFixture {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
	t.Setenv("HOME", t.TempDir())
	t.Setenv("GIT_CONFIG_GLOBAL", "/dev/null")
	for _, v := range []string{"GIT_AUTHOR_NAME", "GIT_COMMITTER_NAME", "GIT_AUTHOR_EMAIL", "GIT_COMMITTER_EMAIL"} {
		t.Setenv(v, "test")
	}
	a := NewApp()
	c := checkFixture{t, a, t.TempDir()}
	t.Cleanup(a.closeStages)
	for _, kv := range a.StageEnv("pane") {
		k, v, _ := strings.Cut(kv, "=")
		t.Setenv(k, v)
	}
	c.git("init", "-q", "-b", "main")
	c.write("old.js", time.Hour)
	c.git("add", ".")
	t.Setenv("GIT_COMMITTER_DATE", time.Now().Add(-time.Hour).Format(time.RFC3339))
	c.git("commit", "-qm", "start")
	os.Unsetenv("GIT_COMMITTER_DATE")
	if err := a.SetStageChecks(c.dir, true); err != nil {
		t.Fatal(err)
	}
	return c
}

func (c checkFixture) git(args ...string) {
	c.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = c.dir
	if out, err := cmd.CombinedOutput(); err != nil {
		c.Fatalf("git %v: %s", args, out)
	}
}

// write saves a file, as if that was some time ago.
func (c checkFixture) write(name string, ago time.Duration) string {
	c.Helper()
	p := filepath.Join(c.dir, name)
	_ = os.MkdirAll(filepath.Dir(p), 0o755)
	if err := os.WriteFile(p, []byte(time.Now().String()), 0o644); err != nil {
		c.Fatal(err)
	}
	at := time.Now().Add(-ago)
	if err := os.Chtimes(p, at, at); err != nil {
		c.Fatal(err)
	}
	return p
}

// hook runs `tiramisu hook` and returns the reason not to stop, if any.
func (c checkFixture) hook(event string, more map[string]any) string {
	c.Helper()
	ev := map[string]any{"hook_event_name": event, "cwd": c.dir, "session_id": "s"}
	for k, v := range more {
		ev[k] = v
	}
	in, _ := json.Marshal(ev)
	var out bytes.Buffer
	if err := stage.ServeHook(bytes.NewReader(in), &out); err != nil {
		c.Fatal(err)
	}
	if out.Len() == 0 {
		return ""
	}
	var rep struct{ Decision, Reason string }
	if err := json.Unmarshal(out.Bytes(), &rep); err != nil || rep.Decision != "block" {
		c.Fatalf("%s: %v", &out, err)
	}
	return rep.Reason
}

func (c checkFixture) bash() { c.hook("PostToolUse", map[string]any{"tool_name": "Bash"}) }
func (c checkFixture) stop() string {
	return c.hook("Stop", nil)
}

func TestCheckReminder(t *testing.T) {
	c := newCheck(t)
	if got := c.stop(); got != "" {
		t.Fatalf("nothing happened, yet: %s", got)
	}

	c.write("src/app.js", 0)
	c.bash()
	if got := c.stop(); !strings.Contains(got, `"app.js"`) {
		t.Fatalf("no reminder: %q", got)
	}
	// Once, whatever Claude makes of it.
	c.write("src/app.js", 0)
	c.bash()
	if got := c.hook("Stop", map[string]any{"stop_hook_active": true}); got != "" {
		t.Fatalf("a second reminder: %s", got)
	}
	// But again after the next change, also when that command failed.
	c.write("src/app.js", 0)
	c.hook("PostToolUseFailure", nil)
	if c.stop() == "" {
		t.Fatal("no reminder about the next change")
	}
	// The user interrupted, and Claude is at work on something new.
	c.write("src/app.js", 0)
	c.bash()
	if c.stop() == "" {
		t.Fatal("no reminder in the next turn")
	}
}

// Opening the app on a real stage is what the reminder asks for.
func TestCheckReminderAfterStage(t *testing.T) {
	for _, tool := range []string{"Xvfb", "xmessage"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skip(tool + " not installed")
		}
	}
	c := newCheck(t)
	c.write("app.js", 0)
	c.bash()
	open := func(cmd string) error {
		args, _ := json.Marshal(map[string]any{"command": cmd, "stage": "rider"})
		_, err := c.a.stageCall(context.Background(), stage.Request{Owner: "pane", Tool: "stage_open", Args: args, Env: os.Environ()})
		return err
	}
	if err := open("false"); err != nil {
		t.Fatal(err)
	}
	if c.stop() == "" {
		t.Fatal("an app that crashed passes for tested")
	}
	c.write("app.js", 0)
	c.bash()
	if err := open("xmessage hi"); err != nil {
		t.Fatal(err)
	}
	if got := c.stop(); got != "" {
		t.Fatalf("a reminder although it was opened: %s", got)
	}
	c.write("app.js", 0)
	c.bash()
	if err := c.a.StageTakeOver("pane#rider"); err != nil {
		t.Fatal(err)
	}
	if got := c.stop(); got != "" {
		t.Fatalf("a reminder while the user has the stage: %s", got)
	}
	c.a.StageHandBack("pane#rider")
	if c.stop() == "" {
		t.Fatal("no reminder after the user handed it back")
	}
}

func TestCheckReminderNotNeeded(t *testing.T) {
	for name, do := range map[string]func(c checkFixture){
		"looked since": func(c checkFixture) {
			c.write("app.js", 500*time.Millisecond)
			c.bash()
			c.a.checks.sawStage("pane", time.Now().Add(-200*time.Millisecond))
		},
		"docs and tests": func(c checkFixture) {
			c.write("README.md", 0)
			c.write("app_test.go", 0)
			c.write("docs/pic.png", 0)
			c.bash()
		},
		"ignored by git": func(c checkFixture) {
			c.write("build/out.js", 0)
			c.write(".gitignore", 0)
			_ = os.WriteFile(filepath.Join(c.dir, ".gitignore"), []byte("build\n"), 0o644)
			c.bash()
		},
		"changed by the user before": func(c checkFixture) {
			c.write("app.js", time.Minute)
			c.bash()
		},
		"merged": func(c checkFixture) {
			c.git("checkout", "-q", "-b", "other")
			c.write("app.js", 0)
			c.git("add", ".")
			c.git("commit", "-qm", "theirs")
			c.git("checkout", "-q", "main")
			time.Sleep(1100 * time.Millisecond)
			c.git("merge", "-q", "--ff-only", "other")
			c.bash()
		},
		"another Claude in another working tree": func(c checkFixture) {
			tree := filepath.Join(c.TempDir(), "tree")
			c.git("worktree", "add", "-q", tree)
			checkFixture{c.T, c.a, tree}.write("app.js", 0)
			c.hook("PostToolUse", map[string]any{"tool_input": map[string]any{"command": "cat " + tree + "-2/x"}})
		},
		"undone": func(c checkFixture) {
			c.write("old.js", 0)
			c.bash()
			c.git("checkout", "-q", "old.js")
		},
		"turned off": func(c checkFixture) {
			c.write("app.js", 0)
			c.bash()
			_ = c.a.SetStageChecks(c.dir, false)
		},
	} {
		t.Run(name, func(t *testing.T) {
			c := newCheck(t)
			do(c)
			if got := c.stop(); got != "" {
				t.Errorf("a reminder: %s", got)
			}
		})
	}
}

func TestCheckReminderFinds(t *testing.T) {
	for name, do := range map[string]func(c checkFixture) map[string]any{
		"committed": func(c checkFixture) map[string]any {
			c.write("app.js", 0)
			c.git("add", ".")
			c.git("commit", "-qm", "mine")
			c.bash()
			return nil
		},
		"another working tree": func(c checkFixture) map[string]any {
			tree := filepath.Join(c.TempDir(), "tree")
			c.git("worktree", "add", "-q", tree)
			checkFixture{c.T, c.a, tree}.write("app.js", 0)
			c.hook("PostToolUse", map[string]any{"tool_input": map[string]any{"command": "cd " + tree + " && make"}})
			return nil
		},
		"changed after a look": func(c checkFixture) map[string]any {
			c.a.checks.sawStage("pane", time.Now().Add(-300*time.Millisecond))
			c.write("app.js", 0)
			c.bash()
			return nil
		},
		"a long command": func(c checkFixture) map[string]any {
			c.write("app.js", 20*time.Second)
			c.hook("PostToolUse", map[string]any{"duration_ms": 30000})
			return nil
		},
		"from the folder around it": func(c checkFixture) map[string]any {
			c.write("app.js", 0)
			c.bash()
			return map[string]any{"cwd": filepath.Dir(c.dir)}
		},
		"edited from elsewhere": func(c checkFixture) map[string]any {
			f := c.write("app.js", 0)
			c.hook("PostToolUse", map[string]any{"tool_input": map[string]any{"file_path": f}})
			return map[string]any{"cwd": c.TempDir()}
		},
	} {
		t.Run(name, func(t *testing.T) {
			c := newCheck(t)
			if got := c.hook("Stop", do(c)); !strings.Contains(got, `"app.js"`) {
				t.Errorf("no reminder: %q", got)
			}
		})
	}
}

func TestCheckReminderWaitsForAgents(t *testing.T) {
	c := newCheck(t)
	c.write("app.js", 0)
	c.bash()
	busy := map[string]any{"background_tasks": []map[string]any{{"type": "subagent", "status": "running"}}}
	if got := c.hook("Stop", busy); got != "" {
		t.Fatalf("a reminder while an agent works: %s", got)
	}
	server := map[string]any{"background_tasks": []map[string]any{{"type": "shell", "status": "running"}}}
	if c.hook("Stop", server) == "" {
		t.Fatal("no reminder after the agent finished")
	}
}

// Outside a repository only files edited by name are known.
func TestCheckReminderWithoutGit(t *testing.T) {
	c := newCheck(t)
	c.dir = t.TempDir()
	if err := c.a.SetStageChecks(c.dir, true); err != nil {
		t.Fatal(err)
	}
	f := c.write("sub/app.js", 0)
	c.hook("PostToolUse", map[string]any{"tool_input": map[string]any{"file_path": f}})
	if got := c.stop(); !strings.Contains(got, `"app.js"`) {
		t.Fatalf("%q", got)
	}
}

// A hook that has no Tiramisu to talk to must stay out of the way.
func TestHookOutsideTiramisu(t *testing.T) {
	var out bytes.Buffer
	t.Setenv(stage.SockEnv, "")
	if err := stage.ServeHook(strings.NewReader("nonsense"), &out); err != nil || out.Len() > 0 {
		t.Errorf("%v %q", err, &out)
	}
	t.Setenv(stage.SockEnv, filepath.Join(t.TempDir(), "gone"))
	t.Setenv(stage.OwnerEnv, "pane")
	if err := stage.ServeHook(strings.NewReader(`{"hook_event_name":"Stop"}`), &out); err == nil || out.Len() > 0 {
		t.Errorf("%v %q", err, &out)
	}
}

func TestStageCheckProjects(t *testing.T) {
	c := newCheck(t)
	home, _ := os.UserHomeDir()
	for _, dir := range []string{"/", home, ""} {
		if c.a.SetStageChecks(dir, true) == nil {
			t.Errorf("%q passes for a project", dir)
		}
	}
	sub := filepath.Join(c.dir, "src")
	_ = os.Mkdir(sub, 0o755)
	if !c.a.StageChecks(sub) || c.a.StageChecks(t.TempDir()) {
		t.Error("wrong project")
	}
	b := NewApp()
	b.loadGlobalConfig()
	if !b.StageChecks(c.dir) {
		t.Error("forgotten after a restart")
	}
}

func TestIsAppFile(t *testing.T) {
	for path, want := range map[string]bool{
		"main.go": true, "src/App.tsx": true, "app/src/main/res/layout/a.xml": true, "logo.svg": true, "latest.js": true, ".env": true,
		"main_test.go": false, "src/App.test.tsx": false, "test_app.py": false, "app/src/test/java/A.kt": false,
		"LoginTest.kt": false, "README.md": false, "LICENSE": false, ".github/ci.yml": false, ".gitignore": false, "docs/a.css": false,
	} {
		if isAppFile(path) != want {
			t.Errorf("%s: %v", path, !want)
		}
	}
}

func TestHasStageHooks(t *testing.T) {
	f := filepath.Join(t.TempDir(), "settings.json")
	hook := `[{"hooks":[{"type":"command","command":"/opt/tiramisu","args":["hook"]}]}]`
	for text, want := range map[string]bool{
		`{}`:                              false,
		`{"hooks":{"Stop":` + hook + `}}`: false,
		`{"hooks":{"Stop":` + hook + `,"PostToolUse":` + hook + `,"PostToolUseFailure":` + hook + `}}`: true,
	} {
		_ = os.WriteFile(f, []byte(text), 0o644)
		if hasStageHooks(f) != want {
			t.Errorf("%s: %v", text, !want)
		}
	}
}
