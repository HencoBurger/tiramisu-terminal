package app

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"syscall"
	"time"
)

// Self-made project tools: the agent (or the user) drops a JSON manifest plus
// a script under <workDir>/.tiramisu/tools/, and each manifest registers as a
// first-class tool at run start. Registration is gated by an app-level trust
// hash (see resolveProjectToolset) so cloning a repo can never silently import
// executable tools; each invocation is additionally permission-gated like bash
// (Tool.Exec).

const (
	tiramisuDir         = ".tiramisu"
	maxProjectTools     = 32
	maxManifestBytes    = 32 << 10
	maxInstructionBytes = 16 << 10
	maxToolScriptBytes  = 64 << 10
)

// ProjectToolManifest is one .tiramisu/tools/<name>.json.
type ProjectToolManifest struct {
	Name        string                 `json:"name"`
	Description string                 `json:"description"`
	Parameters  map[string]interface{} `json:"parameters,omitempty"`
	Command     []string               `json:"command"`

	file string // manifest filename, for error reporting
}

// ProjectToolset is everything .tiramisu contributes to a run.
type ProjectToolset struct {
	Tools        []ProjectToolManifest
	Skills       []Skill
	Instructions string
	Hash         string
	Errors       []string
}

// loadProjectToolset reads a project's .tiramisu tool manifests and
// instructions. Returns (nil, nil) when the project defines neither. Invalid
// manifests are skipped and reported in Errors, never fatal. Strictly
// read-only: opening a cloned repo must not write to it.
func loadProjectToolset(workDir string) (*ProjectToolset, error) {
	if workDir == "" {
		return nil, nil
	}
	toolsDir := filepath.Join(workDir, tiramisuDir, "tools")
	instrPath := filepath.Join(workDir, tiramisuDir, "instructions.md")

	entries, _ := os.ReadDir(toolsDir)
	var manifests []string
	for _, e := range entries {
		if !e.IsDir() && strings.HasSuffix(e.Name(), ".json") {
			manifests = append(manifests, e.Name())
		}
	}
	sort.Strings(manifests)

	instr, _ := os.ReadFile(instrPath)
	skills := loadSkillsDir(filepath.Join(workDir, tiramisuDir, "skills"), "project")
	if len(manifests) == 0 && len(instr) == 0 && len(skills) == 0 {
		return nil, nil
	}

	ts := &ProjectToolset{Skills: skills}
	if len(instr) > maxInstructionBytes {
		instr = append(instr[:maxInstructionBytes], []byte("\n…[instructions truncated]")...)
	}
	ts.Instructions = string(instr)

	seen := map[string]bool{}
	for _, name := range manifests {
		if len(ts.Tools) >= maxProjectTools {
			ts.Errors = append(ts.Errors, fmt.Sprintf("%s: skipped (max %d tools)", name, maxProjectTools))
			continue
		}
		data, err := os.ReadFile(filepath.Join(toolsDir, name))
		if err != nil {
			ts.Errors = append(ts.Errors, name+": "+err.Error())
			continue
		}
		if len(data) > maxManifestBytes {
			ts.Errors = append(ts.Errors, name+": manifest too large")
			continue
		}
		var m ProjectToolManifest
		if err := json.Unmarshal(data, &m); err != nil {
			ts.Errors = append(ts.Errors, name+": invalid JSON: "+err.Error())
			continue
		}
		m.file = name
		if err := validateManifest(m); err != nil {
			ts.Errors = append(ts.Errors, name+": "+err.Error())
			continue
		}
		if seen[m.Name] {
			ts.Errors = append(ts.Errors, name+": duplicate tool name "+m.Name)
			continue
		}
		seen[m.Name] = true
		ts.Tools = append(ts.Tools, m)
	}

	h, err := projectToolsetHash(workDir)
	if err != nil {
		return nil, err
	}
	ts.Hash = h
	return ts, nil
}

var projectToolNameRe = regexp.MustCompile(`^[a-z][a-z0-9_]{0,39}$`)

func validateManifest(m ProjectToolManifest) error {
	if !projectToolNameRe.MatchString(m.Name) {
		return fmt.Errorf("invalid name %q (want ^[a-z][a-z0-9_]{0,39}$)", m.Name)
	}
	if reservedToolNames()[m.Name] {
		return fmt.Errorf("name %q collides with a built-in tool", m.Name)
	}
	if strings.TrimSpace(m.Description) == "" {
		return errors.New("description is required")
	}
	if m.Parameters != nil {
		if t, _ := m.Parameters["type"].(string); t != "object" {
			return errors.New(`parameters schema must have "type":"object"`)
		}
	}
	if len(m.Command) == 0 {
		return errors.New("command is required")
	}
	return nil
}

// reservedToolNames is every name the runtime itself may register.
func reservedToolNames() map[string]bool {
	names := map[string]bool{
		"update_doc": true, "delegate": true, "ask_user": true,
		"generate_image": true, "generate_video": true, "save_tool": true,
	}
	for _, t := range defaultTools() {
		names[t.Name] = true
	}
	return names
}

// projectToolsetHash fingerprints everything .tiramisu contributes: raw bytes
// of every file under tools/ and skills/ plus instructions.md, sorted by
// name. Scripts and skills are included so editing one (or a git pull)
// re-prompts trust.
func projectToolsetHash(workDir string) (string, error) {
	h := sha256.New()
	for _, sub := range []string{"tools", "skills"} {
		dir := filepath.Join(workDir, tiramisuDir, sub)
		entries, _ := os.ReadDir(dir)
		names := make([]string, 0, len(entries))
		for _, e := range entries {
			if !e.IsDir() {
				names = append(names, e.Name())
			}
		}
		sort.Strings(names)
		for _, name := range names {
			data, err := os.ReadFile(filepath.Join(dir, name))
			if err != nil {
				continue
			}
			fmt.Fprintf(h, "%s/%s\x00%d\x00", sub, name, len(data))
			h.Write(data)
		}
	}
	if data, err := os.ReadFile(filepath.Join(workDir, tiramisuDir, "instructions.md")); err == nil {
		fmt.Fprintf(h, "instructions.md\x00%d\x00", len(data))
		h.Write(data)
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// projectTool wraps a manifest as a runtime Tool. Exec marks it for bash-like
// permission gating on every call, in every permission mode.
func projectTool(m ProjectToolManifest) Tool {
	params := m.Parameters
	if params == nil {
		params = map[string]interface{}{"type": "object", "properties": map[string]interface{}{}}
	}
	return Tool{
		Name:        m.Name,
		Description: m.Description + " [project tool]",
		Parameters:  params,
		Mutating:    true,
		Exec:        true,
		Run: func(ctx context.Context, workDir string, args map[string]interface{}) (string, error) {
			return runProjectTool(ctx, workDir, m, args, bashTimeout)
		},
	}
}

// runProjectTool executes a manifest's command in workDir with the tool args
// as JSON on stdin (the contract scripts are written against).
func runProjectTool(ctx context.Context, workDir string, m ProjectToolManifest, args map[string]interface{}, timeout time.Duration) (string, error) {
	argsJSON, err := json.Marshal(args)
	if err != nil {
		return "", err
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	// cmd.Dir does not affect binary lookup: a command path with a separator
	// must be resolved against the project explicitly.
	argv0 := m.Command[0]
	if strings.ContainsRune(argv0, os.PathSeparator) && !filepath.IsAbs(argv0) {
		argv0 = filepath.Join(workDir, argv0)
	}
	cmd := exec.CommandContext(ctx, argv0, m.Command[1:]...)
	cmd.Dir = workDir
	cmd.Stdin = strings.NewReader(string(argsJSON))
	env := append(os.Environ(),
		"TIRAMISU_TOOL="+m.Name,
		"TIRAMISU_SCRATCH="+filepath.Join(workDir, tiramisuDir, "scratch"),
	)
	if len(argsJSON) <= 100<<10 { // convenience duplicate; stdin is authoritative
		env = append(env, "TOOL_ARGS="+string(argsJSON))
	}
	cmd.Env = env
	// Own process group + group kill on cancel (same pattern as the bash tool)
	// so script children can't outlive the call.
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
	switch {
	case errors.Is(ctx.Err(), context.DeadlineExceeded):
		return s, fmt.Errorf("project tool %q timed out after %s", m.Name, timeout)
	case errors.Is(err, exec.ErrNotFound), err != nil && strings.Contains(err.Error(), "no such file"):
		return s, fmt.Errorf("command %q not found — interpreter missing or script path wrong; fix %s/tools/%s or re-save the tool", m.Command[0], tiramisuDir, m.file)
	case err != nil:
		return s, fmt.Errorf("project tool failed: %v", err)
	}
	if strings.TrimSpace(s) == "" {
		return "(no output)", nil
	}
	return s, nil
}

// ensureTiramisuScaffold creates the .tiramisu skeleton. Called only from
// save_tool's Run (permission-gated) — loading never writes.
func ensureTiramisuScaffold(workDir string) error {
	for _, d := range []string{
		filepath.Join(workDir, tiramisuDir, "tools"),
		filepath.Join(workDir, tiramisuDir, "scratch"),
	} {
		if err := os.MkdirAll(d, 0755); err != nil {
			return err
		}
	}
	gi := filepath.Join(workDir, tiramisuDir, ".gitignore")
	if _, err := os.Stat(gi); os.IsNotExist(err) {
		return os.WriteFile(gi, []byte("scratch/\n"), 0644)
	}
	return nil
}

var toolInterpreters = map[string]string{
	"bash": ".sh", "sh": ".sh", "python3": ".py", "node": ".js",
}

var toolFilenameRe = regexp.MustCompile(`^[A-Za-z0-9._-]+$`)

// saveToolTool lets the agent register a script as a reusable project tool.
// Mutating (the permission card shows the full script before anything is
// written) but not Exec — it writes files, it doesn't run them.
func (a *App) saveToolTool(session *AgentSession) Tool {
	return Tool{
		Name: "save_tool",
		Description: "Save a script as a reusable project tool under .tiramisu/tools/. The tool becomes a first-class tool call at the start of your next run (this session: run the script directly with bash). At invocation the script receives its arguments as a JSON object on stdin. Use this when you build a capability worth keeping: prefer one well-described tool over re-pasting bash one-liners.",
		Parameters: map[string]interface{}{
			"type": "object",
			"properties": map[string]interface{}{
				"name":        map[string]interface{}{"type": "string", "description": "Tool name, ^[a-z][a-z0-9_]{0,39}$. Saving an existing name updates it."},
				"description": map[string]interface{}{"type": "string", "description": "What the tool does and when to use it (max 500 chars)."},
				"parameters": map[string]interface{}{
					"type":        "object",
					"description": `JSON schema for the tool's arguments (must be {"type":"object",...}); omit for a no-argument tool.`,
				},
				"interpreter": map[string]interface{}{
					"type": "string",
					"enum": []string{"bash", "sh", "python3", "node"},
				},
				"script": map[string]interface{}{"type": "string", "description": "Full script content. Read args as JSON from stdin."},
				"script_filename": map[string]interface{}{
					"type":        "string",
					"description": "Optional file name (no path separators); defaults to <name> plus the interpreter's extension.",
				},
			},
			"required": []string{"name", "description", "interpreter", "script"},
		},
		Mutating: true,
		Run: func(ctx context.Context, workDir string, args map[string]interface{}) (string, error) {
			name := argString(args, "name")
			desc := argString(args, "description")
			interp := argString(args, "interpreter")
			script := argString(args, "script")
			if !projectToolNameRe.MatchString(name) {
				return "", fmt.Errorf("invalid name %q (want ^[a-z][a-z0-9_]{0,39}$)", name)
			}
			if reservedToolNames()[name] {
				return "", fmt.Errorf("name %q collides with a built-in tool", name)
			}
			if strings.TrimSpace(desc) == "" || len(desc) > 500 {
				return "", errors.New("description is required (max 500 chars)")
			}
			ext, ok := toolInterpreters[interp]
			if !ok {
				return "", fmt.Errorf("interpreter must be one of bash, sh, python3, node")
			}
			if strings.TrimSpace(script) == "" || len(script) > maxToolScriptBytes {
				return "", fmt.Errorf("script is required (max %d bytes)", maxToolScriptBytes)
			}
			var params map[string]interface{}
			if p, ok := args["parameters"].(map[string]interface{}); ok && len(p) > 0 {
				if t, _ := p["type"].(string); t != "object" {
					return "", errors.New(`parameters schema must have "type":"object"`)
				}
				params = p
			}
			fname := argString(args, "script_filename")
			if fname == "" {
				fname = name + ext
			}
			if !toolFilenameRe.MatchString(fname) {
				return "", fmt.Errorf("invalid script_filename %q", fname)
			}

			if err := ensureTiramisuScaffold(workDir); err != nil {
				return "", err
			}
			toolsDir := filepath.Join(workDir, tiramisuDir, "tools")
			if err := os.WriteFile(filepath.Join(toolsDir, fname), []byte(script), 0755); err != nil {
				return "", err
			}
			manifest := ProjectToolManifest{
				Name:        name,
				Description: desc,
				Parameters:  params,
				Command:     []string{interp, filepath.Join(tiramisuDir, "tools", fname)},
			}
			mdata, err := json.MarshalIndent(manifest, "", "  ")
			if err != nil {
				return "", err
			}
			verb := "Saved"
			manifestPath := filepath.Join(toolsDir, name+".json")
			if _, err := os.Stat(manifestPath); err == nil {
				verb = "Updated"
			}
			if err := os.WriteFile(manifestPath, mdata, 0644); err != nil {
				return "", err
			}

			// The agent's own creations are trusted: the user just approved
			// this exact script via the save_tool permission card.
			if hash, err := projectToolsetHash(workDir); err == nil {
				_ = a.trustProjectTools(workDir, hash)
			}
			return fmt.Sprintf("%s project tool %q. It becomes a first-class tool call at the start of your next run. To use it right now: echo '<args-json>' | %s %s",
				verb, name, interp, filepath.Join(tiramisuDir, "tools", fname)), nil
		},
	}
}

// --- trust ---

// canonicalWorkDir normalizes a workdir for trust-map keying.
func canonicalWorkDir(workDir string) string {
	abs, err := filepath.Abs(workDir)
	if err != nil {
		return workDir
	}
	if resolved, err := filepath.EvalSymlinks(abs); err == nil {
		return resolved
	}
	return abs
}

// projectToolsTrusted reports whether this exact toolset hash is approved.
func (a *App) projectToolsTrusted(workDir, hash string) bool {
	a.configMu.Lock()
	defer a.configMu.Unlock()
	return a.globalConfig.TrustedProjectTools[canonicalWorkDir(workDir)] == hash
}

// trustProjectTools records approval for a project's current toolset.
func (a *App) trustProjectTools(workDir, hash string) error {
	key := canonicalWorkDir(workDir)
	a.configMu.Lock()
	defer a.configMu.Unlock()
	if a.globalConfig.TrustedProjectTools == nil {
		a.globalConfig.TrustedProjectTools = map[string]string{}
	}
	a.globalConfig.TrustedProjectTools[key] = hash
	a.declinedMu.Lock()
	for k := range a.declinedToolsets {
		if strings.HasPrefix(k, key+"\x00") {
			delete(a.declinedToolsets, k)
		}
	}
	a.declinedMu.Unlock()
	return a.saveGlobalConfigFile()
}

// resolveProjectToolset loads and trust-gates the project's tools for a run:
// nil when the project defines none, trust is declined, or the prompt is
// cancelled. Blocks on the trust prompt (call from the run goroutine only).
func (a *App) resolveProjectToolset(ctx context.Context, session *AgentSession) *ProjectToolset {
	ts, err := loadProjectToolset(session.WorkDir)
	if err != nil || ts == nil {
		return nil
	}
	if a.projectToolsTrusted(session.WorkDir, ts.Hash) {
		return ts
	}
	declineKey := canonicalWorkDir(session.WorkDir) + "\x00" + ts.Hash
	a.declinedMu.Lock()
	declined := a.declinedToolsets[declineKey]
	a.declinedMu.Unlock()
	if declined {
		return nil
	}

	if !a.promptProjectTrust(ctx, session, trustSummary(session.WorkDir, ts, a.hasStoredTrust(session.WorkDir))) {
		a.declinedMu.Lock()
		if a.declinedToolsets == nil {
			a.declinedToolsets = map[string]bool{}
		}
		a.declinedToolsets[declineKey] = true
		a.declinedMu.Unlock()
		a.safeEmit("agent:event", session.TabID, AgentEvent{Type: "notice",
			Text: "Project tools present but not trusted — running with built-in tools only. They'll be offered again next app start, or when edited."})
		return nil
	}
	_ = a.trustProjectTools(session.WorkDir, ts.Hash)
	return ts
}

func (a *App) hasStoredTrust(workDir string) bool {
	a.configMu.Lock()
	defer a.configMu.Unlock()
	_, ok := a.globalConfig.TrustedProjectTools[canonicalWorkDir(workDir)]
	return ok
}

// trustSummary is the human-readable body of the trust prompt.
func trustSummary(workDir string, ts *ProjectToolset, changed bool) string {
	var b strings.Builder
	if changed {
		b.WriteString("This project's .tiramisu tools have CHANGED since you last trusted them.\n\n")
	} else {
		b.WriteString("This project ships executable tools in .tiramisu/tools — they run as commands when the AI calls them.\n\n")
	}
	for _, t := range ts.Tools {
		fmt.Fprintf(&b, "• %s — %s\n", t.Name, clip(t.Description, 100))
	}
	for _, s := range ts.Skills {
		fmt.Fprintf(&b, "• skill %s — %s\n", s.Name, clip(s.Description, 100))
	}
	if ts.Instructions != "" {
		b.WriteString("• instructions.md — appended to the AI's system prompt\n")
	}
	if n := len(ts.Errors); n > 0 {
		fmt.Fprintf(&b, "(%d invalid manifest(s) skipped)\n", n)
	}
	b.WriteString("\nEach invocation still asks permission like a bash command. Trust only if you know this project.")
	return b.String()
}

// ProjectToolInfo is the /tools listing entry.
type ProjectToolInfo struct {
	Name        string `json:"name"`
	Description string `json:"description"`
	Trusted     bool   `json:"trusted"`
	Err         string `json:"err,omitempty"`
}

// ListProjectTools reports a project's tools and their trust state for the UI.
func (a *App) ListProjectTools(workDir string) []ProjectToolInfo {
	ts, err := loadProjectToolset(workDir)
	if err != nil || ts == nil {
		return nil
	}
	trusted := a.projectToolsTrusted(workDir, ts.Hash)
	var out []ProjectToolInfo
	for _, t := range ts.Tools {
		out = append(out, ProjectToolInfo{Name: t.Name, Description: t.Description, Trusted: trusted})
	}
	for _, e := range ts.Errors {
		out = append(out, ProjectToolInfo{Err: e})
	}
	return out
}
