package ui

import (
	"os"
	"path/filepath"
	"testing"
)

// Run looks for package.json starting from the folder the file tree is on,
// then the active file's folder, then the tab root — so in a workspace of
// several projects, moving in the tree is enough to pick which one runs.
func TestPickRunDirPrefersTreeThenFile(t *testing.T) {
	root := t.TempDir()
	mk := func(rel string) string {
		dir := filepath.Join(root, rel)
		if err := os.MkdirAll(filepath.Join(dir, "src"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "package.json"), []byte(`{"scripts":{"dev":"x"}}`), 0o644); err != nil {
			t.Fatal(err)
		}
		return dir
	}
	appA, appB := mk("web-app"), mk("web-app-v2")
	fileInA := filepath.Join(appA, "src", "main.ts")

	cases := []struct {
		name, tree, active, want string
	}{
		{"tree on B's src, file in A", filepath.Join(appB, "src"), fileInA, appB},
		{"tree on B itself", appB, fileInA, appB},
		{"tree on the root (no package.json there) falls back to the file", root, fileInA, appA},
		{"no tree, file in A", "", fileInA, appA},
		{"nothing", "", "", root},
		{"tree outside the root is ignored", "/", fileInA, appA},
	}
	for _, c := range cases {
		if got := pickRunDir(c.tree, c.active, root); got != c.want {
			t.Errorf("%s: pickRunDir = %q, want %q", c.name, got, c.want)
		}
	}
}

func TestRunDirLabel(t *testing.T) {
	root := "/w"
	if got := runDirLabel("/w/web-app-v2", root); got != "web-app-v2/package.json" {
		t.Errorf("sub: %q", got)
	}
	if got := runDirLabel("/w", root); got != "./package.json" {
		t.Errorf("root: %q", got)
	}
	if got := runDirLabel("/elsewhere", root); got != "/elsewhere" {
		t.Errorf("outside: %q", got)
	}
}
