package ui

import (
	"path/filepath"
	"strings"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/dialog"

	"tiramisu/internal/app"
)

// stageCheckItem is the menu item that turns the reminder to test changes on a
// stage on or off, for the project a terminal is in.
func (u *UI) stageCheckItem(tab *Tab) *fyne.MenuItem {
	dir := ""
	if t, ok := tab.content.(*terminalPanel); ok {
		if p := t.activePane(); p != nil {
			dir = u.app.TerminalDir(p.id)
		}
	}
	if dir == "" {
		dir = tab.State.WorkDir
	}
	project := app.StageCheckProject(dir)
	if project == "" {
		item := fyne.NewMenuItem("Remind Claude to Test (open a project first)", nil)
		item.Disabled = true
		return item
	}
	on := u.app.StageChecks(dir)
	item := fyne.NewMenuItem("Remind Claude to Test "+filepath.Base(project), func() { u.setStageChecks(dir, !on) })
	item.Checked = on
	return item
}

func (u *UI) setStageChecks(dir string, on bool) {
	if err := u.app.SetStageChecks(dir, on); err != nil {
		dialog.ShowError(err, u.win)
		return
	}
	if !on {
		return
	}
	if missing := u.app.StageCheckUnconnected(); len(missing) > 0 {
		dialog.ShowInformation("Remind Claude to Test",
			"It is on for this project, but does nothing yet in these Claude accounts:\n"+strings.Join(missing, ", ")+
				"\n\nThey need the hooks described in the README,\nunder \"Did you check it?\".", u.win)
	}
}
