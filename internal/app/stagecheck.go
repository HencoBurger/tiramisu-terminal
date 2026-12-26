package app

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"tiramisu/internal/stage"
)

// "Did you check it?" In projects where the user wants it, Claude is reminded,
// once, when it is about to finish after changing the app without having looked
// at it on a stage since.
//
// The Claude CLI runs `tiramisu hook` after each edit and command, and when it
// is about to stop. The former only notes when Claude was at work; which files
// changed in those times is found out at the end. That also catches what a
// command wrote, and leaves out what the user saved in between.

type stageChecks struct {
	mu    sync.Mutex
	work  map[string]*claudeWork // by terminal pane
	looks map[string]time.Time   // when Claude last saw a stage; likewise
}

// claudeWork is what Claude did since it last finished.
type claudeWork struct {
	spans    []workSpan
	files    []string // edited by name
	dirs     []string // it worked from
	commands string   // it ran, for the paths in them
	reminded bool
}

type workSpan struct{ from, to time.Time }

const (
	maxSpans    = 2000
	maxCommands = 256 << 10 // bytes
	// spanSlack is for what a tool's duration leaves out.
	spanSlack = time.Second
	// checkWait bounds the search for changes; without a result there is no
	// reminder.
	checkWait = 6 * time.Second
)

func (w *claudeWork) add(from, to time.Time) {
	if n := len(w.spans); n > 0 && !from.After(w.spans[n-1].to) && !from.Before(w.spans[n-1].from) {
		if to.After(w.spans[n-1].to) {
			w.spans[n-1].to = to
		}
		return
	}
	w.spans = append(w.spans, workSpan{from, to})
	if len(w.spans) > maxSpans {
		w.spans = slices.Delete(w.spans, 0, 1)
	}
}

func (w *claudeWork) during(t time.Time) bool {
	return slices.ContainsFunc(w.spans, func(s workSpan) bool {
		return !t.Before(s.from) && !t.After(s.to)
	})
}

// sawStage notes that Claude got to see a stage as it was at the time at.
func (c *stageChecks) sawStage(pane string, at time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.looks == nil {
		c.looks = map[string]time.Time{}
	}
	if at.After(c.looks[pane]) {
		c.looks[pane] = at
	}
}

func (c *stageChecks) forget(pane string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	delete(c.work, pane)
	delete(c.looks, pane)
}

// claudeHook handles an event of the Claude CLI in a terminal. A reply with a
// text keeps Claude from finishing.
func (a *App) claudeHook(req stage.Request) (stage.Reply, error) {
	var ev stage.HookEvent
	if err := json.Unmarshal(req.Args, &ev); err != nil {
		return stage.Reply{}, err
	}
	pane := stagePane(req.Owner)
	switch ev.Event {
	case "PostToolUse", "PostToolUseFailure":
		if a.anyStageChecks() {
			a.checks.worked(pane, ev, time.Now())
		}
	case "Stop":
		return stage.Reply{Text: a.checkReminder(pane, ev)}, nil
	}
	return stage.Reply{}, nil
}

func (c *stageChecks) worked(pane string, ev stage.HookEvent, now time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.work == nil {
		c.work = map[string]*claudeWork{}
	}
	w := c.work[pane]
	if w == nil {
		w = &claudeWork{}
		c.work[pane] = w
	}
	w.add(now.Add(-time.Duration(max(0, ev.Duration))*time.Millisecond-spanSlack), now)
	if f := cmp.Or(ev.Input.File, ev.Input.Notebook); filepath.IsAbs(f) && !slices.Contains(w.files, f) {
		w.files = append(w.files, f)
	}
	if ev.Cwd != "" && !slices.Contains(w.dirs, ev.Cwd) {
		w.dirs = append(w.dirs, ev.Cwd)
	}
	if len(w.commands) < maxCommands {
		w.commands += ev.Input.Command + "\n"
	}
}

// checkReminder returns what to tell Claude, which is about to stop, or "".
func (a *App) checkReminder(pane string, ev stage.HookEvent) string {
	// It only pauses while agents go on: what they change counts as well.
	for _, t := range ev.Tasks {
		if (t.Type == "subagent" || t.Type == "workflow") && !slices.Contains([]string{"completed", "failed", "killed", "stopped"}, t.Status) {
			return ""
		}
	}
	// The user is on the stage, seeing for themselves.
	if a.stageTaken(pane) {
		return ""
	}

	c := &a.checks
	c.mu.Lock()
	w := c.work[pane]
	delete(c.work, pane)
	look := c.looks[pane]
	c.mu.Unlock()
	if w == nil || len(w.spans) == 0 || w.reminded && ev.Again {
		return ""
	}
	ctx, cancel := context.WithTimeout(context.Background(), checkWait)
	defer cancel()
	changed := a.unchecked(ctx, w, ev.Cwd, look)
	if len(changed) == 0 {
		return ""
	}
	c.mu.Lock()
	if c.work[pane] == nil {
		c.work[pane] = &claudeWork{}
	}
	c.work[pane].reminded = true
	c.mu.Unlock()

	names := make([]string, 0, 4)
	for i, f := range changed {
		if i == 3 {
			names = append(names, fmt.Sprintf("%d more", len(changed)-i))
			break
		}
		names = append(names, strconv.Quote(shorten(filepath.Base(f), 60)))
	}
	return "You changed the app (" + strings.Join(names, ", ") + ") but haven't looked at it on a stage since. " +
		"Open it with stage_open, or reload it if it is a web page that is already open, and check that what you changed works. Then finish your answer. " +
		"If there is nothing to see on a screen, or you can't test it here, don't: tell the user in a sentence that you haven't tested it on a stage, and why. " +
		"(The user turned this reminder on for this project in Tiramisu. It comes once.)"
}

func (a *App) stageTaken(pane string) bool {
	a.stages.mu.Lock()
	defer a.stages.mu.Unlock()
	for id, s := range a.stages.open {
		if stagePane(id) == pane && s.taken {
			return true
		}
	}
	return false
}

// unchecked lists the app's files that Claude changed after it last looked, in
// projects with the reminder on.
func (a *App) unchecked(ctx context.Context, w *claudeWork, cwd string, look time.Time) []string {
	counts := func(t time.Time) bool { return t.After(look) && w.during(t) }

	// The repositories to search: Claude's own, those next to each other in its
	// folder if that isn't one, and those of the files it edited.
	dirs := []string{cwd}
	add := func(d string) {
		if !slices.Contains(dirs, d) {
			dirs = append(dirs, d)
		}
	}
	if repoOf(ctx, cwd) == "" {
		subs, _ := filepath.Glob(filepath.Join(globQuote(cwd), "*", ".git"))
		for _, s := range subs {
			add(filepath.Dir(s))
		}
	}
	for _, d := range w.dirs {
		add(d)
	}
	for _, f := range w.files {
		add(filepath.Dir(f))
	}
	var trees []string
	loose := map[string]bool{} // folders outside any repository
	for _, d := range dirs {
		if !a.StageChecks(d) {
			continue
		}
		top := strings.TrimSuffix(git(ctx, d, "rev-parse", "--show-toplevel"), "\n")
		if top == "" {
			loose[d] = true
			continue
		}
		if slices.Contains(trees, top) {
			continue
		}
		trees = append(trees, top)
		// Its other working trees may be those of other Claudes. They count if a
		// command named them.
		for _, l := range strings.Split(git(ctx, d, "worktree", "list", "--porcelain"), "\n") {
			if t, ok := strings.CutPrefix(l, "worktree "); ok && !slices.Contains(trees, t) && namesPath(w.commands, t) {
				trees = append(trees, t)
			}
		}
	}
	var out []string
	for _, t := range trees {
		out = append(out, changedInTree(ctx, t, w.spans[0].from, counts)...)
	}
	for _, f := range w.files {
		if fi, err := os.Stat(f); err == nil && loose[filepath.Dir(f)] && isAppFile(filepath.Base(f)) && counts(fi.ModTime()) {
			out = append(out, f)
		}
	}
	if ctx.Err() != nil {
		return nil
	}
	return out
}

// namesPath reports whether a text has a path in it, and not just a longer one
// that starts the same.
func namesPath(text, path string) bool {
	for {
		i := strings.Index(text, path)
		if i < 0 {
			return false
		}
		text = text[i+len(path):]
		if text == "" || !strings.ContainsAny(text[:1], "-_.") && !(text[0] >= '0' && text[0] <= '9' || text[0]|0x20 >= 'a' && text[0]|0x20 <= 'z') {
			return true
		}
	}
}

// globQuote makes a path match itself.
func globQuote(p string) string {
	return strings.NewReplacer(`\`, `\\`, `*`, `\*`, `?`, `\?`, `[`, `\[`).Replace(p)
}

// changedInTree lists the app's files in a working tree that differ from the
// last commit, or were committed since, and whose time of change counts.
func changedInTree(ctx context.Context, tree string, since time.Time, counts func(time.Time) bool) []string {
	var out []string
	found := map[string]bool{}
	// before is when the file was committed. A file written after that got there
	// by a merge or a checkout, which isn't a change to the app.
	check := func(name string, before time.Time) {
		if name == "" || found[name] || !isAppFile(name) {
			return
		}
		path := filepath.Join(tree, name)
		fi, err := os.Lstat(path)
		if err != nil || fi.IsDir() || !before.IsZero() && !fi.ModTime().Before(before) || !counts(fi.ModTime()) {
			return
		}
		found[name] = true
		out = append(out, path)
	}
	status := git(ctx, tree, "status", "--porcelain", "-z", "--untracked-files=all", "--no-renames")
	for _, s := range strings.Split(status, "\x00") {
		if len(s) > 3 {
			check(s[3:], time.Time{})
		}
	}
	log := git(ctx, tree, "log", "--since=@"+strconv.FormatInt(since.Unix(), 10), "--format=%x01%ct", "--name-only", "--no-renames", "-z")
	var at time.Time
	for _, s := range strings.FieldsFunc(log, func(r rune) bool { return r == 0 || r == '\n' }) {
		if ct, ok := strings.CutPrefix(s, "\x01"); ok {
			n, _ := strconv.ParseInt(ct, 10, 64)
			at = time.Unix(n+1, 0) // commit times are in whole seconds
		} else {
			check(s, at)
		}
	}
	slices.Sort(out)
	return out
}

// git returns the output of a git command that only reads, "" if it failed. It
// takes no locks, so it can't get in the way of Claude's own.
func git(ctx context.Context, dir string, args ...string) string {
	cmd := exec.CommandContext(ctx, "git", append([]string{"-c", "core.fsmonitor=false"}, args...)...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GIT_OPTIONAL_LOCKS=0", "LC_ALL=C")
	cmd.WaitDelay = time.Second
	out, err := cmd.Output()
	if err != nil {
		return ""
	}
	return string(out)
}

// repoOf identifies the repository a folder is in, the same for all of its
// working trees: the main one's folder. "" if it isn't in one.
func repoOf(ctx context.Context, dir string) string {
	common := strings.TrimSuffix(git(ctx, dir, "rev-parse", "--path-format=absolute", "--git-common-dir"), "\n")
	if filepath.Base(common) == ".git" {
		common = filepath.Dir(common)
	}
	return common
}

// notAppDirs and notAppExts are what a user of the app doesn't get to see.
var (
	notAppDirs = []string{"docs", "doc", "test", "tests", "testdata", "__tests__", "__mocks__", "spec", "specs", "e2e", "androidtest"}
	notAppExts = []string{".md", ".mdx", ".txt", ".rst", ".adoc", ".log", ".patch", ".diff"}
	notAppName = []string{"license", "changelog", "readme", "codeowners", "authors", "notice", "makefile", "dockerfile"}
)

// isAppFile tells an app's code and assets from documentation, tests and the
// like by a file's path in the project. In doubt it is the app's.
func isAppFile(path string) bool {
	parts := strings.Split(strings.ToLower(filepath.ToSlash(path)), "/")
	name := parts[len(parts)-1]
	for _, d := range parts[:len(parts)-1] {
		if strings.HasPrefix(d, ".") || slices.Contains(notAppDirs, d) {
			return false
		}
	}
	ext := filepath.Ext(name)
	base := strings.TrimSuffix(name, ext)
	if strings.HasPrefix(name, ".") && !strings.HasPrefix(name, ".env") || slices.Contains(notAppExts, ext) || slices.Contains(notAppName, base) {
		return false
	}
	// main_test.go, app.test.tsx, app.spec.ts, test_app.py, AppTest.kt
	if strings.HasSuffix(base, "_test") || strings.HasSuffix(base, ".test") || strings.HasSuffix(base, ".spec") || strings.HasPrefix(name, "test_") {
		return false
	}
	orig := strings.TrimSuffix(filepath.Base(path), filepath.Ext(path))
	return !strings.HasSuffix(orig, "Test") && !strings.HasSuffix(orig, "Tests")
}

func (a *App) anyStageChecks() bool {
	a.configMu.Lock()
	defer a.configMu.Unlock()
	return len(a.globalConfig.StageChecks) > 0
}

// StageCheckProject is the project a folder is in, as far as the reminder goes:
// its repository, or itself. "" if it is too broad to be one.
func StageCheckProject(dir string) string {
	if dir == "" {
		return ""
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	p := canonicalWorkDir(cmp.Or(repoOf(ctx, dir), dir))
	if home, err := os.UserHomeDir(); err == nil && within(canonicalWorkDir(home), p) {
		return ""
	}
	return p
}

// within reports whether path is dir or in it.
func within(path, dir string) bool {
	rel, err := filepath.Rel(dir, path)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, "../")
}

// StageChecks reports whether the reminder is on for the project a folder is
// in, or for a folder around that.
func (a *App) StageChecks(dir string) bool {
	p := StageCheckProject(dir)
	if p == "" {
		return false
	}
	a.configMu.Lock()
	defer a.configMu.Unlock()
	for on := range a.globalConfig.StageChecks {
		if within(p, on) {
			return true
		}
	}
	return false
}

// SetStageChecks turns the reminder on or off for the project a folder is in.
func (a *App) SetStageChecks(dir string, on bool) error {
	p := StageCheckProject(dir)
	if p == "" {
		return fmt.Errorf("%s is not a project", dir)
	}
	a.configMu.Lock()
	defer a.configMu.Unlock()
	if on {
		if a.globalConfig.StageChecks == nil {
			a.globalConfig.StageChecks = map[string]bool{}
		}
		a.globalConfig.StageChecks[p] = true
	} else {
		for q := range a.globalConfig.StageChecks {
			if within(p, q) {
				delete(a.globalConfig.StageChecks, q)
			}
		}
	}
	return a.saveGlobalConfigFile()
}

// StageCheckUnconnected names the Claude accounts whose settings don't have the
// hooks, without which there are no reminders.
func (a *App) StageCheckUnconnected() []string {
	var out []string
	for _, s := range a.claudeStores() {
		if !hasStageHooks(filepath.Join(s.dir(), "settings.json")) {
			out = append(out, s.Name)
		}
	}
	return out
}

func hasStageHooks(settings string) bool {
	data, err := os.ReadFile(settings)
	if err != nil {
		return false
	}
	var cfg struct {
		Hooks map[string][]struct {
			Hooks []struct {
				Command string   `json:"command"`
				Args    []string `json:"args"`
			} `json:"hooks"`
		} `json:"hooks"`
	}
	if json.Unmarshal(data, &cfg) != nil {
		return false
	}
	for _, event := range []string{"PostToolUse", "PostToolUseFailure", "Stop"} {
		found := false
		for _, m := range cfg.Hooks[event] {
			for _, h := range m.Hooks {
				line := strings.Join(append([]string{h.Command}, h.Args...), " ")
				found = found || strings.Contains(line, "tiramisu") && strings.HasSuffix(line, " hook")
			}
		}
		if !found {
			return false
		}
	}
	return true
}
