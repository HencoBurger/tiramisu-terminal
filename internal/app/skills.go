package app

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// Skills are reusable instruction packages (markdown files) the model loads
// on demand via the "skill" tool, or the user invokes as /<name> in chat.
// Global skills live in ~/.tiramisu/skills/*.md and are always available;
// project skills live in <workDir>/.tiramisu/skills/*.md and ride the same
// trust gate as project tools (they are injectable instructions — a cloned
// repo must not get to feed the model text without approval).

const maxSkillBytes = 32 << 10

// Skill is one loadable instruction package.
type Skill struct {
	Name        string `json:"name"`
	Description string `json:"description"`
	Content     string `json:"content"`
	Source      string `json:"source"` // "global" | "project"
}

// parseSkillFile reads one skill markdown file. The description comes from a
// leading "---" frontmatter block's description: line when present, else the
// first non-empty, non-heading line.
func parseSkillFile(path, source string) (Skill, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return Skill{}, err
	}
	if len(data) > maxSkillBytes {
		data = append(data[:maxSkillBytes], []byte("\n…[skill truncated]")...)
	}
	name := strings.TrimSuffix(filepath.Base(path), ".md")
	content := string(data)

	desc := ""
	lines := strings.Split(content, "\n")
	body := lines
	if len(lines) > 0 && strings.TrimSpace(lines[0]) == "---" {
		for i, ln := range lines[1:] {
			if strings.TrimSpace(ln) == "---" {
				body = lines[i+2:]
				break
			}
			if v, ok := strings.CutPrefix(strings.TrimSpace(ln), "description:"); ok {
				desc = strings.TrimSpace(v)
			}
		}
	}
	if desc == "" {
		for _, ln := range body {
			t := strings.TrimSpace(ln)
			if t == "" || strings.HasPrefix(t, "#") {
				continue
			}
			desc = clip(t, 140)
			break
		}
	}
	if desc == "" {
		desc = "(no description)"
	}
	return Skill{Name: name, Description: desc, Content: content, Source: source}, nil
}

// loadSkillsDir reads every *.md in dir as a skill (missing dir = none).
func loadSkillsDir(dir, source string) []Skill {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}
	var names []string
	for _, e := range entries {
		if !e.IsDir() && strings.HasSuffix(e.Name(), ".md") {
			names = append(names, e.Name())
		}
	}
	sort.Strings(names)
	var out []Skill
	for _, n := range names {
		if s, err := parseSkillFile(filepath.Join(dir, n), source); err == nil {
			out = append(out, s)
		}
	}
	return out
}

// globalSkills loads the user's cross-project skills.
func (a *App) globalSkills() []Skill {
	dir, err := a.configDir()
	if err != nil {
		return nil
	}
	return loadSkillsDir(filepath.Join(dir, "skills"), "global")
}

// ListSkills returns the skills available to a tab: global always, project
// ones only when the project's .tiramisu content is currently trusted.
func (a *App) ListSkills(workDir string) []Skill {
	skills := a.globalSkills()
	if workDir != "" {
		if ts, err := loadProjectToolset(workDir); err == nil && ts != nil && a.projectToolsTrusted(workDir, ts.Hash) {
			skills = append(skills, ts.Skills...)
		}
	}
	return skills
}

// skillTool is the model-side selector: its description enumerates the
// available skills; calling it returns the skill's full instructions.
// Read-only, so it is auto-approved and survives plan/brainstorm filtering.
func (a *App) skillTool(skills []Skill) Tool {
	var list strings.Builder
	for _, s := range skills {
		fmt.Fprintf(&list, "\n- %s: %s", s.Name, s.Description)
	}
	return Tool{
		Name:        "skill",
		Description: "Load a skill — a package of detailed instructions for a specific kind of task. Call it BEFORE starting work that matches a skill's description, then follow the returned instructions. Available skills:" + list.String(),
		Parameters: map[string]interface{}{
			"type": "object",
			"properties": map[string]interface{}{
				"name": map[string]interface{}{"type": "string", "description": "Name of the skill to load."},
			},
			"required": []string{"name"},
		},
		Run: func(ctx context.Context, workDir string, args map[string]interface{}) (string, error) {
			name := argString(args, "name")
			for _, s := range skills {
				if s.Name == name {
					return s.Content, nil
				}
			}
			return "", fmt.Errorf("unknown skill %q — available: %s", name, skillNames(skills))
		},
	}
}

func skillNames(skills []Skill) string {
	names := make([]string, 0, len(skills))
	for _, s := range skills {
		names = append(names, s.Name)
	}
	return strings.Join(names, ", ")
}

// skillPromptSection is the system-prompt line advertising available skills.
func skillPromptSection(skills []Skill) string {
	if len(skills) == 0 {
		return ""
	}
	return "\n\n## Skills\nDetailed task instructions are available via the skill tool. Load the matching skill before starting such a task: " + skillNames(skills) + "."
}
