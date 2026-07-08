package app

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"html"
	"io"
	"io/fs"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"syscall"
	"time"
)

// Tool is a function the model can call. Mutating tools go through the permission
// gate unless the permission mode auto-approves them.
type Tool struct {
	Name         string
	Description  string
	Parameters   map[string]interface{} // JSON schema
	Mutating     bool
	Summarizable bool // if true, oversized output is summarized (not truncated) before returning
	// Exec marks tools that run arbitrary project-defined code (self-made
	// project tools): permission-gated like bash even in acceptEdits mode.
	Exec bool
	Run  func(ctx context.Context, workDir string, args map[string]interface{}) (string, error)
}

var (
	reHTMLDrop     = regexp.MustCompile(`(?is)<(script|style|head|nav|footer|svg|noscript)\b[^>]*>.*?</\s*(script|style|head|nav|footer|svg|noscript)\s*>`)
	reHTMLComment  = regexp.MustCompile(`(?s)<!--.*?-->`)
	reHTMLBlockEnd = regexp.MustCompile(`(?i)</(p|div|li|h[1-6]|tr|section|article|ul|ol|table|blockquote)\s*>`)
	reHTMLBr       = regexp.MustCompile(`(?i)<br\s*/?>`)
	reHTMLTag      = regexp.MustCompile(`(?s)<[^>]+>`)
	reHTMLSpaces   = regexp.MustCompile(`[ \t\f\v]+`)
	reHTMLBlanks   = regexp.MustCompile(`\n[ \t]*\n[ \t]*(?:\n[ \t]*)+`)
)

// htmlToText strips an HTML document to readable text (drops script/style/nav/etc.).
func htmlToText(s string) string {
	s = reHTMLComment.ReplaceAllString(s, " ")
	s = reHTMLDrop.ReplaceAllString(s, " ")
	s = reHTMLBr.ReplaceAllString(s, "\n")
	s = reHTMLBlockEnd.ReplaceAllString(s, "\n")
	s = reHTMLTag.ReplaceAllString(s, "")
	s = html.UnescapeString(s)
	s = reHTMLSpaces.ReplaceAllString(s, " ")
	s = reHTMLBlanks.ReplaceAllString(s, "\n\n")
	return strings.TrimSpace(s)
}

func resolvePath(workDir, p string) string {
	if p == "" {
		return workDir
	}
	if filepath.IsAbs(p) {
		return p
	}
	return filepath.Join(workDir, p)
}

func argString(args map[string]interface{}, key string) string {
	if v, ok := args[key].(string); ok {
		return v
	}
	return ""
}

const defaultMaxToolOutputChars = 8000

const bashTimeout = 2 * time.Minute

const (
	grepMaxMatches  = 100
	grepMaxFileSize = 1 << 20
	globMaxResults  = 200
)

// skipWalkDir reports whether a directory should be excluded from grep/glob
// walks: hidden directories and common dependency/build output trees.
func skipWalkDir(name string) bool {
	if strings.HasPrefix(name, ".") {
		return true
	}
	switch name {
	case "node_modules", "__pycache__", "dist", "target":
		return true
	}
	return false
}

var errWalkDone = errors.New("walk done")

// grepSearch is a Go-native ripgrep-lite: regex search over text files under
// root, smart-case, bounded output. No external binary required.
func grepSearch(root, pattern, include string) (string, error) {
	if pattern == "" {
		return "", fmt.Errorf("pattern must not be empty")
	}
	// Smart case: all-lowercase patterns search case-insensitively.
	if pattern == strings.ToLower(pattern) {
		pattern = "(?i)" + pattern
	}
	rx, err := regexp.Compile(pattern)
	if err != nil {
		return "", fmt.Errorf("invalid regular expression: %v", err)
	}

	var b strings.Builder
	matches := 0
	truncated := false
	walkErr := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if d.IsDir() {
			if p != root && skipWalkDir(d.Name()) {
				return filepath.SkipDir
			}
			return nil
		}
		if include != "" {
			if ok, _ := filepath.Match(include, d.Name()); !ok {
				return nil
			}
		}
		info, err := d.Info()
		if err != nil || info.Size() > grepMaxFileSize {
			return nil
		}
		data, err := os.ReadFile(p)
		if err != nil {
			return nil
		}
		if bytes.IndexByte(data[:min(len(data), 8192)], 0) >= 0 {
			return nil // binary
		}
		rel, rerr := filepath.Rel(root, p)
		if rerr != nil {
			rel = p
		}
		for i, line := range strings.Split(string(data), "\n") {
			if !rx.MatchString(line) {
				continue
			}
			if matches >= grepMaxMatches {
				truncated = true
				return errWalkDone
			}
			matches++
			fmt.Fprintf(&b, "%s:%d: %s\n", rel, i+1, clip(strings.TrimSpace(line), 250))
		}
		return nil
	})
	if walkErr != nil && !errors.Is(walkErr, errWalkDone) {
		return "", walkErr
	}
	if matches == 0 {
		return "(no matches)", nil
	}
	if truncated {
		fmt.Fprintf(&b, "…[stopped at %d matches — narrow the pattern, path, or include filter]", grepMaxMatches)
	}
	return strings.TrimRight(b.String(), "\n"), nil
}

// globToRegexp translates a glob pattern (*, ?, **) into an anchored regexp
// matched against slash-separated paths relative to the search root.
func globToRegexp(pattern string) (*regexp.Regexp, error) {
	var b strings.Builder
	b.WriteString("^")
	for i := 0; i < len(pattern); i++ {
		switch c := pattern[i]; c {
		case '*':
			if i+1 < len(pattern) && pattern[i+1] == '*' {
				i++
				if i+1 < len(pattern) && pattern[i+1] == '/' {
					i++
					b.WriteString(`(?:.*/)?`) // **/x also matches x at the root
				} else {
					b.WriteString(`.*`)
				}
			} else {
				b.WriteString(`[^/]*`)
			}
		case '?':
			b.WriteString(`[^/]`)
		default:
			b.WriteString(regexp.QuoteMeta(string(c)))
		}
	}
	b.WriteString("$")
	return regexp.Compile(b.String())
}

func globSearch(root, pattern string) (string, error) {
	if pattern == "" {
		return "", fmt.Errorf("pattern must not be empty")
	}
	rx, err := globToRegexp(pattern)
	if err != nil {
		return "", fmt.Errorf("invalid glob pattern: %v", err)
	}
	var out []string
	truncated := false
	walkErr := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if d.IsDir() {
			if p != root && skipWalkDir(d.Name()) {
				return filepath.SkipDir
			}
			return nil
		}
		rel, rerr := filepath.Rel(root, p)
		if rerr != nil {
			return nil
		}
		if rx.MatchString(filepath.ToSlash(rel)) {
			if len(out) >= globMaxResults {
				truncated = true
				return errWalkDone
			}
			out = append(out, rel)
		}
		return nil
	})
	if walkErr != nil && !errors.Is(walkErr, errWalkDone) {
		return "", walkErr
	}
	if len(out) == 0 {
		return "(no matches)", nil
	}
	sort.Strings(out)
	s := strings.Join(out, "\n")
	if truncated {
		s += fmt.Sprintf("\n…[stopped at %d results — narrow the pattern or path]", globMaxResults)
	}
	return s, nil
}

// capToolOutput truncates an oversized tool result (e.g. a curl/cat of a large page)
// before it enters the conversation, keeping the head and tail with a marker — so one
// tool call can't blow the context window.
func capToolOutput(s string, max int) string {
	if max <= 0 || len(s) <= max {
		return s
	}
	head := max * 2 / 3
	tail := max - head
	return s[:head] +
		fmt.Sprintf("\n\n…[truncated %d characters — tool output too large for the context window; read a specific file/section or use a narrower command]…\n\n", len(s)-max) +
		s[len(s)-tail:]
}

func isRegularFile(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.Mode().IsRegular()
}

func isDir(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.IsDir()
}

var bashRedirectRe = regexp.MustCompile(`(>>?)\s*("?)([^\s"';|&<>]+)`)

// bashOverwriteTargets returns resolved paths a command appears to TRUNCATE-overwrite
// via `>` redirection and that exist as regular files. Best-effort: append (>>) is
// allowed (doesn't clobber); /dev/* and fd dups (>&) are skipped; other write
// mechanisms (sed -i, tee, cp/mv, scripts) aren't detected here and rely on the
// permission gate. A `>` inside a quoted string can cause a spurious match — that
// only ever errs toward requiring a read, never toward an unguarded overwrite.
func bashOverwriteTargets(cmd, workDir string) []string {
	var out []string
	for _, m := range bashRedirectRe.FindAllStringSubmatch(cmd, -1) {
		op, tok := m[1], m[3]
		if op != ">" {
			continue // append (>>) doesn't overwrite existing content
		}
		if tok == "" || strings.HasPrefix(tok, "&") || strings.HasPrefix(tok, "/dev/") {
			continue
		}
		p := resolvePath(workDir, tok)
		if isRegularFile(p) {
			out = append(out, p)
		}
	}
	return out
}

// mutatingToolNames lets the harness recognize a mutating tool by name even when
// it has been filtered out of the active set (plan/brainstorm mode).
var mutatingToolNames = map[string]bool{"write_file": true, "edit_file": true, "bash": true, "update_doc": true}

// updateDocTool writes design/spec documents. It is deliberately hard-scoped to
// the docs/ folder so it can stay available (and auto-approved) in brainstorm
// mode, where every other mutating tool is disabled.
func updateDocTool() Tool {
	return Tool{
		Name:        "update_doc",
		Description: "Create or update a design/spec document under the working directory's docs/ folder (e.g. docs/design/my-feature.md). Replaces the full file content. Cannot write anywhere outside docs/. Use for maintaining design docs and tech specs.",
		Parameters: map[string]interface{}{
			"type": "object",
			"properties": map[string]interface{}{
				"path":    map[string]interface{}{"type": "string", "description": "Document path under docs/, including the filename (e.g. docs/design/my-feature.md)."},
				"content": map[string]interface{}{"type": "string", "description": "Full Markdown content of the document."},
			},
			"required": []string{"path", "content"},
		},
		Mutating: true,
		Run: func(ctx context.Context, workDir string, args map[string]interface{}) (string, error) {
			path := resolvePath(workDir, argString(args, "path"))
			docsRoot := filepath.Join(workDir, "docs")
			if path == docsRoot || !pathWithin(docsRoot, path) {
				return "", fmt.Errorf("update_doc can only write inside %s — pass a path like docs/design/my-feature.md", docsRoot)
			}
			if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
				return "", err
			}
			if err := os.WriteFile(path, []byte(argString(args, "content")), 0644); err != nil {
				return "", err
			}
			return "Wrote " + path, nil
		},
	}
}

// readOnlyTools filters a tool set down to non-mutating tools (plan mode).
func readOnlyTools(tools []Tool) []Tool {
	out := make([]Tool, 0, len(tools))
	for _, t := range tools {
		if !t.Mutating {
			out = append(out, t)
		}
	}
	return out
}

func findTool(tools []Tool, name string) *Tool {
	for i := range tools {
		if tools[i].Name == name {
			return &tools[i]
		}
	}
	return nil
}

// defaultTools returns the M1 tool set. M2 appends the delegate tool.
func defaultTools() []Tool {
	return []Tool{
		{
			Name:        "read_file",
			Description: "Read a file and return its contents.",
			Parameters: map[string]interface{}{
				"type": "object",
				"properties": map[string]interface{}{
					"path": map[string]interface{}{"type": "string", "description": "File path, absolute or relative to the working directory."},
				},
				"required": []string{"path"},
			},
			Run: func(ctx context.Context, workDir string, args map[string]interface{}) (string, error) {
				data, err := os.ReadFile(resolvePath(workDir, argString(args, "path")))
				if err != nil {
					return "", err
				}
				return string(data), nil
			},
		},
		{
			Name:        "list_directory",
			Description: "List the entries in a directory (directories first, with a trailing slash).",
			Parameters: map[string]interface{}{
				"type": "object",
				"properties": map[string]interface{}{
					"path": map[string]interface{}{"type": "string", "description": "Directory path, absolute or relative to the working directory."},
				},
				"required": []string{"path"},
			},
			Run: func(ctx context.Context, workDir string, args map[string]interface{}) (string, error) {
				entries, err := os.ReadDir(resolvePath(workDir, argString(args, "path")))
				if err != nil {
					return "", err
				}
				names := make([]string, 0, len(entries))
				for _, e := range entries {
					if e.IsDir() {
						names = append(names, e.Name()+"/")
					} else {
						names = append(names, e.Name())
					}
				}
				sort.Strings(names)
				if len(names) == 0 {
					return "(empty)", nil
				}
				return strings.Join(names, "\n"), nil
			},
		},
		{
			Name:        "write_file",
			Description: "Create or overwrite a single file with the given content. The path must be a file (including its filename), never a directory.",
			Parameters: map[string]interface{}{
				"type": "object",
				"properties": map[string]interface{}{
					"path":    map[string]interface{}{"type": "string", "description": "Path to a single file INCLUDING its filename (e.g. src/app.go), not a directory. Absolute or relative to the working directory."},
					"content": map[string]interface{}{"type": "string", "description": "Full file content to write."},
				},
				"required": []string{"path", "content"},
			},
			Mutating: true,
			Run: func(ctx context.Context, workDir string, args map[string]interface{}) (string, error) {
				path := resolvePath(workDir, argString(args, "path"))
				if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
					return "", err
				}
				if err := os.WriteFile(path, []byte(argString(args, "content")), 0644); err != nil {
					return "", err
				}
				return "Wrote " + path, nil
			},
		},
		{
			Name:        "bash",
			Description: "Run a non-interactive bash command in the working directory. Returns combined stdout+stderr. Commands are killed after 2 minutes — don't start servers or watch modes with this; long-running processes belong in a terminal tab.",
			Parameters: map[string]interface{}{
				"type": "object",
				"properties": map[string]interface{}{
					"command": map[string]interface{}{"type": "string", "description": "The bash command to run."},
				},
				"required": []string{"command"},
			},
			Mutating: true,
			Run: func(ctx context.Context, workDir string, args map[string]interface{}) (string, error) {
				ctx, cancel := context.WithTimeout(ctx, bashTimeout)
				defer cancel()
				// -l keeps the user's login PATH (nvm, cargo, etc.) — desktop-launched
				// apps often inherit a minimal environment.
				cmd := exec.CommandContext(ctx, "bash", "-lc", argString(args, "command"))
				cmd.Dir = workDir
				// Own process group + group kill on cancel, so children the command
				// spawns can't outlive it; WaitDelay unblocks CombinedOutput if a
				// grandchild keeps the output pipe open after bash itself dies.
				cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
				cmd.Cancel = func() error {
					if cmd.Process == nil {
						return nil
					}
					return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
				}
				cmd.WaitDelay = 3 * time.Second
				out, err := cmd.CombinedOutput()
				s := string(out)
				if errors.Is(ctx.Err(), context.DeadlineExceeded) {
					return s, fmt.Errorf("command timed out after %s. Long-running or interactive commands aren't supported here — run those in a terminal tab", bashTimeout)
				}
				if err != nil {
					return s, fmt.Errorf("command failed: %v", err)
				}
				if strings.TrimSpace(s) == "" {
					return "(no output)", nil
				}
				return s, nil
			},
		},
		{
			Name:        "edit_file",
			Description: "Edit an existing file by replacing one exact text snippet. old_string must match the current file contents exactly (including whitespace/indentation) and appear exactly once — include enough surrounding lines to make it unique. Prefer this over write_file when modifying existing files.",
			Parameters: map[string]interface{}{
				"type": "object",
				"properties": map[string]interface{}{
					"path":       map[string]interface{}{"type": "string", "description": "Path to the file to edit, absolute or relative to the working directory."},
					"old_string": map[string]interface{}{"type": "string", "description": "The exact text to replace. Must occur exactly once in the file."},
					"new_string": map[string]interface{}{"type": "string", "description": "The replacement text (may be empty to delete the snippet)."},
				},
				"required": []string{"path", "old_string", "new_string"},
			},
			Mutating: true,
			Run: func(ctx context.Context, workDir string, args map[string]interface{}) (string, error) {
				path := resolvePath(workDir, argString(args, "path"))
				oldS := argString(args, "old_string")
				if oldS == "" {
					return "", fmt.Errorf("old_string must not be empty")
				}
				info, err := os.Stat(path)
				if err != nil {
					return "", err
				}
				data, err := os.ReadFile(path)
				if err != nil {
					return "", err
				}
				content := string(data)
				switch n := strings.Count(content, oldS); {
				case n == 0:
					return "", fmt.Errorf("old_string not found in %s — the file's current content may differ from what you expect; read_file it again and retry with the exact text", path)
				case n > 1:
					return "", fmt.Errorf("old_string appears %d times in %s — include more surrounding context so it matches exactly once", n, path)
				}
				newS := argString(args, "new_string")
				if err := os.WriteFile(path, []byte(strings.Replace(content, oldS, newS, 1)), info.Mode().Perm()); err != nil {
					return "", err
				}
				return fmt.Sprintf("Edited %s (replaced %d chars with %d chars)", path, len(oldS), len(newS)), nil
			},
		},
		{
			Name:        "grep",
			Description: "Search file contents under a directory for a regular expression. Returns matching lines as path:line: text. Case-insensitive unless the pattern contains an uppercase letter (smart case). Skips hidden and dependency directories (.git, node_modules, …), binaries, and files over 1MB. Use this to locate code instead of reading directories file by file.",
			Parameters: map[string]interface{}{
				"type": "object",
				"properties": map[string]interface{}{
					"pattern": map[string]interface{}{"type": "string", "description": "Go/RE2 regular expression to search for."},
					"path":    map[string]interface{}{"type": "string", "description": "Directory to search, absolute or relative to the working directory (default: the working directory)."},
					"include": map[string]interface{}{"type": "string", "description": "Only search files whose name matches this glob, e.g. *.go or *.vue."},
				},
				"required": []string{"pattern"},
			},
			Run: func(ctx context.Context, workDir string, args map[string]interface{}) (string, error) {
				return grepSearch(resolvePath(workDir, argString(args, "path")), argString(args, "pattern"), argString(args, "include"))
			},
		},
		{
			Name:        "glob",
			Description: "Find files by name pattern. Supports *, ?, and ** for recursive matching (e.g. **/*.go, src/**/test_*.py); a pattern without ** only matches at the top level. Returns paths relative to the searched directory. Skips hidden and dependency directories.",
			Parameters: map[string]interface{}{
				"type": "object",
				"properties": map[string]interface{}{
					"pattern": map[string]interface{}{"type": "string", "description": "Glob pattern, e.g. **/*.ts or cmd/*/main.go."},
					"path":    map[string]interface{}{"type": "string", "description": "Directory to search, absolute or relative to the working directory (default: the working directory)."},
				},
				"required": []string{"pattern"},
			},
			Run: func(ctx context.Context, workDir string, args map[string]interface{}) (string, error) {
				return globSearch(resolvePath(workDir, argString(args, "path")), argString(args, "pattern"))
			},
		},
		{
			Name:        "fetch_url",
			Description: "Fetch a web page or text URL and return its readable text content (HTML is stripped to clean text). Use this instead of curl for reading websites or documentation.",
			Parameters: map[string]interface{}{
				"type": "object",
				"properties": map[string]interface{}{
					"url": map[string]interface{}{"type": "string", "description": "The http(s) URL to fetch."},
				},
				"required": []string{"url"},
			},
			Summarizable: true,
			Run: func(ctx context.Context, workDir string, args map[string]interface{}) (string, error) {
				url := strings.TrimSpace(argString(args, "url"))
				if !strings.HasPrefix(url, "http://") && !strings.HasPrefix(url, "https://") {
					return "", fmt.Errorf("url must start with http:// or https://")
				}
				req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
				if err != nil {
					return "", err
				}
				req.Header.Set("User-Agent", "Mozilla/5.0 (compatible; Tiramisu/1.0)")
				req.Header.Set("Accept", "text/html,application/xhtml+xml,text/plain,*/*")
				resp, err := (&http.Client{Timeout: 30 * time.Second}).Do(req)
				if err != nil {
					return "", err
				}
				defer resp.Body.Close()
				body, err := io.ReadAll(io.LimitReader(resp.Body, 4*1024*1024))
				if err != nil {
					return "", err
				}
				text := string(body)
				ct := strings.ToLower(resp.Header.Get("Content-Type"))
				sniff := text
				if len(sniff) > 256 {
					sniff = sniff[:256]
				}
				if strings.Contains(ct, "html") || strings.Contains(strings.ToLower(sniff), "<html") || strings.Contains(strings.ToLower(sniff), "<!doctype html") {
					text = htmlToText(text)
				}
				if strings.TrimSpace(text) == "" {
					return "(empty page)", nil
				}
				if resp.StatusCode >= 400 {
					return fmt.Sprintf("HTTP %d\n%s", resp.StatusCode, text), nil
				}
				return text, nil
			},
		},
	}
}
