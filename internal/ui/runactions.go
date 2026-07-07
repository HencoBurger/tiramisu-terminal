package ui

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/dialog"
	"fyne.io/fyne/v2/widget"
)

// showRunMenu lists package.json scripts for the nearest package.json to the
// currently-open file (falling back to the tab root) and runs the chosen one in
// a new terminal tab — the replacement for the Monaco gutter glyphs.
func (p *idePanel) showRunMenu() {
	dir := p.runDir()
	scripts, pm := detectPackageScripts(dir)
	if len(scripts) == 0 {
		dialog.ShowInformation("Run",
			"No package.json scripts found.\nOpen a file inside a package, or check "+dir+".", p.ui.win)
		return
	}
	items := make([]*fyne.MenuItem, 0, len(scripts))
	for _, s := range scripts {
		name := s
		items = append(items, fyne.NewMenuItem(pm+" run "+name, func() {
			p.runScript(dir, pm, name)
		}))
	}
	pos := fyne.CurrentApp().Driver().AbsolutePositionForObject(p.editor)
	widget.ShowPopUpMenuAtPosition(fyne.NewMenu("", items...), p.ui.win.Canvas(), pos)
}

// runDir picks where to look for package.json: the nearest one at or above the
// active buffer's directory, else the tab's working directory.
func (p *idePanel) runDir() string {
	p.mu.Lock()
	active := p.activeBuf
	p.mu.Unlock()
	if active != "" {
		if dir := nearestPackageJSON(filepath.Dir(active), p.tab.WorkDir); dir != "" {
			return dir
		}
	}
	return p.tab.WorkDir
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
	tab := p.ui.addTab("terminal", dir, "▶ "+name)
	tab.State.InitialCommand = pm + " run " + name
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
