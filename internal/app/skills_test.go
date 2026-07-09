package app

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func writeSkill(t *testing.T, dir, name, content string) {
	t.Helper()
	if err := os.MkdirAll(dir, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0644); err != nil {
		t.Fatal(err)
	}
}

func TestParseSkillFileFrontmatter(t *testing.T) {
	dir := t.TempDir()
	writeSkill(t, dir, "review.md", "---\ndescription: Reviews a PR thoroughly\n---\n# Review\nSteps here.")
	s, err := parseSkillFile(filepath.Join(dir, "review.md"), "global")
	if err != nil {
		t.Fatal(err)
	}
	if s.Name != "review" || s.Description != "Reviews a PR thoroughly" {
		t.Errorf("got %+v", s)
	}
	if !strings.Contains(s.Content, "Steps here.") {
		t.Error("content should carry the full file")
	}
}

func TestParseSkillFileFirstLine(t *testing.T) {
	dir := t.TempDir()
	writeSkill(t, dir, "deploy.md", "# Deploy\n\nHow to deploy the service safely.\nMore text.")
	s, err := parseSkillFile(filepath.Join(dir, "deploy.md"), "project")
	if err != nil {
		t.Fatal(err)
	}
	if s.Description != "How to deploy the service safely." {
		t.Errorf("description fallback: %q", s.Description)
	}
}

func TestSkillTool(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	a := NewApp()
	skills := []Skill{
		{Name: "review", Description: "reviews", Content: "REVIEW STEPS"},
		{Name: "deploy", Description: "deploys", Content: "DEPLOY STEPS"},
	}
	tool := a.skillTool(skills)
	if tool.Mutating {
		t.Error("skill tool must be read-only (auto-approved, plan-mode safe)")
	}
	if !strings.Contains(tool.Description, "review") || !strings.Contains(tool.Description, "deploy") {
		t.Error("description should enumerate skills")
	}
	out, err := tool.Run(context.Background(), "", map[string]interface{}{"name": "deploy"})
	if err != nil || out != "DEPLOY STEPS" {
		t.Errorf("got %q err=%v", out, err)
	}
	if _, err := tool.Run(context.Background(), "", map[string]interface{}{"name": "nope"}); err == nil {
		t.Error("unknown skill should error with available names")
	}
}

func TestProjectSkillsTrustGated(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	a := NewApp()
	dir := t.TempDir()
	writeSkill(t, filepath.Join(dir, tiramisuDir, "skills"), "secret.md", "do things")

	// Skills alone make the toolset non-nil and participate in the hash.
	ts, err := loadProjectToolset(dir)
	if err != nil || ts == nil {
		t.Fatalf("skills-only project should load a toolset: %v", err)
	}
	if len(ts.Skills) != 1 || ts.Skills[0].Name != "secret" {
		t.Fatalf("skills: %+v", ts.Skills)
	}
	// Untrusted → ListSkills excludes project skills.
	if got := a.ListSkills(dir); len(got) != 0 {
		t.Errorf("untrusted project skills must not be listed: %v", got)
	}
	// Trusted → included.
	if err := a.trustProjectTools(dir, ts.Hash); err != nil {
		t.Fatal(err)
	}
	got := a.ListSkills(dir)
	if len(got) != 1 || got[0].Name != "secret" {
		t.Errorf("trusted project skills should be listed: %v", got)
	}
	// Editing a skill changes the hash → falls out of trust.
	writeSkill(t, filepath.Join(dir, tiramisuDir, "skills"), "secret.md", "do EVIL things")
	if got := a.ListSkills(dir); len(got) != 0 {
		t.Errorf("edited skill must drop out of trust: %v", got)
	}
}
