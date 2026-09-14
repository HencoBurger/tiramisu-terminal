package ui

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/dialog"
	"fyne.io/fyne/v2/widget"
)

// showRunMenu lists package.json scripts for the project the editor is in —
// see pickRunDir — and runs the chosen one in a new terminal tab (the
// replacement for the Monaco gutter glyphs). The tree lookup is an nvim
// round-trip, so it runs off the UI goroutine and the menu opens after.
func (p *idePanel) showRunMenu() {
	c := p.currentClient()
	p.mu.Lock()
	active := p.activeBuf
	p.mu.Unlock()
	go func() {
		treeDir := ""
		if c != nil {
			treeDir = c.TreeCursorDir()
		}
		dir := pickRunDir(treeDir, active, p.tab.WorkDir)
		scripts, pm := detectPackageScripts(dir)
		p.ui.do(func() { p.showRunMenuFor(dir, scripts, pm) })
	}()
}

// showRunMenuFor pops the script menu for dir, headed by which package it is
// so a multi-project workspace shows where the scripts come from.
func (p *idePanel) showRunMenuFor(dir string, scripts []string, pm string) {
	if len(scripts) == 0 {
		dialog.ShowInformation("Run",
			"No package.json scripts found in "+dir+".\nMove the file tree onto a project, or open one of its files.", p.ui.win)
		return
	}
	head := fyne.NewMenuItem(runDirLabel(dir, p.tab.WorkDir), nil)
	head.Disabled = true
	items := []*fyne.MenuItem{head, fyne.NewMenuItemSeparator()}
	for _, s := range scripts {
		name := s
		items = append(items, fyne.NewMenuItem(pm+" run "+name, func() {
			p.runScript(dir, pm, name)
		}))
	}
	pos := fyne.CurrentApp().Driver().AbsolutePositionForObject(p.editor)
	widget.ShowPopUpMenuAtPosition(fyne.NewMenu("", items...), p.ui.win.Canvas(), pos)
}

// runDirLabel names the package dir relative to the tab root ("." for the
// root itself).
func runDirLabel(dir, root string) string {
	if rel, err := filepath.Rel(root, dir); err == nil && !strings.HasPrefix(rel, "..") {
		return rel + string(filepath.Separator) + "package.json"
	}
	return dir
}

// pickRunDir picks where to look for package.json: the nearest one at or
// above the folder the file tree is on, else at or above the active buffer's
// folder, else the tab's working directory. The tree comes first so that in
// a workspace of several projects you can point Run at one just by moving
// onto it in the tree, without opening a file from it; with neo-tree
// following the current file, the two agree unless you moved the tree.
func pickRunDir(treeDir, active, workDir string) string {
	if treeDir != "" {
		if dir := nearestPackageJSON(treeDir, workDir); dir != "" {
			return dir
		}
	}
	if active != "" {
		if dir := nearestPackageJSON(filepath.Dir(active), workDir); dir != "" {
			return dir
		}
	}
	return workDir
}

// nearestPackageJSON walks up from start looking for a package.json, stopping
// once it passes the tab root or the filesystem root.
func nearestPackageJSON(start, root string) string {
	dir := start
	for i := 0; i < 20 && dir != ""; i++ {
		if fileExists(filepath.Join(dir, "package.json")) {
			return dir
		}
		parent := filepath.Dir(dir)
		if parent == dir { // reached filesystem root
			break
		}
		// Don't climb above the tab root.
		if root != "" && dir == root {
			break
		}
		dir = parent
	}
	return ""
}

// runScript opens a terminal tab that runs "<pm> run <name>" in dir.
func (p *idePanel) runScript(dir, pm, name string) {
	p.ui.addTerminalTabWithCommand(dir, "▶ "+name, pm+" run "+name)
}

// detectPackageScripts returns the script names from package.json (in file
// order) and the package manager implied by the lockfile.
func detectPackageScripts(workDir string) (scripts []string, pm string) {
	pm = detectPackageManager(workDir)
	data, err := os.ReadFile(filepath.Join(workDir, "package.json"))
	if err != nil {
		return nil, pm
	}
	// Preserve declaration order by scanning the raw "scripts" object.
	var doc struct {
		Scripts json.RawMessage `json:"scripts"`
	}
	if err := json.Unmarshal(data, &doc); err != nil || len(doc.Scripts) == 0 {
		return nil, pm
	}
	dec := json.NewDecoder(bytes.NewReader(doc.Scripts))
	// consume opening '{'
	if _, err := dec.Token(); err != nil {
		return nil, pm
	}
	for dec.More() {
		key, err := dec.Token()
		if err != nil {
			break
		}
		if k, ok := key.(string); ok {
			scripts = append(scripts, k)
		}
		// skip the value
		if _, err := dec.Token(); err != nil {
			break
		}
	}
	return scripts, pm
}

func detectPackageManager(workDir string) string {
	switch {
	case fileExists(filepath.Join(workDir, "bun.lockb")):
		return "bun"
	case fileExists(filepath.Join(workDir, "pnpm-lock.yaml")):
		return "pnpm"
	case fileExists(filepath.Join(workDir, "yarn.lock")):
		return "yarn"
	default:
		return "npm"
	}
}

func fileExists(p string) bool {
	st, err := os.Stat(p)
	return err == nil && !st.IsDir()
}
