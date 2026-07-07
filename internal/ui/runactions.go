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

// showRunMenu lists package.json scripts for the tab's workDir and runs the
// chosen one in a new terminal tab (replacing the Monaco gutter glyphs).
func (p *idePanel) showRunMenu() {
	scripts, pm := detectPackageScripts(p.tab.WorkDir)
	if len(scripts) == 0 {
		dialog.ShowInformation("Run", "No package.json scripts found in\n"+p.tab.WorkDir, p.ui.win)
		return
	}
	items := make([]*fyne.MenuItem, 0, len(scripts))
	for _, s := range scripts {
		name := s
		items = append(items, fyne.NewMenuItem(pm+" run "+name, func() {
			p.runScript(pm, name)
		}))
	}
	pos := fyne.CurrentApp().Driver().AbsolutePositionForObject(p.editor)
	widget.ShowPopUpMenuAtPosition(fyne.NewMenu("", items...), p.ui.win.Canvas(), pos)
}

// runScript opens a terminal tab that runs "<pm> run <name>" in the workDir.
func (p *idePanel) runScript(pm, name string) {
	tab := p.ui.addTab("terminal", p.tab.WorkDir, "▶ "+name)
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
