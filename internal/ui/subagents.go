package ui

import (
	"fmt"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/widget"
)

// The agents drawer: a right-hand panel listing this run's delegate sub-agents
// (workers). The header shows "agents N" while any exist; clicking it toggles
// the drawer, and selecting a row shows that worker's task, live activity, and
// final result. Data arrives via worker_* events (see chatevents.go).

// updateAgentsButton syncs the header button with the tab's worker list.
// UI-goroutine only; counts come from the caller's snapshot.
func (c *chatPanel) updateAgentsButton(active, total int) {
	if total == 0 {
		c.agentsBtn.Hide()
		if c.drawerOpen {
			c.drawerOpen = false
			c.applyDrawer()
		}
		return
	}
	label := fmt.Sprintf("agents %d", total)
	if active > 0 {
		label = fmt.Sprintf("agents %d/%d", active, total)
	}
	if c.agentsBtn.Text != label {
		c.agentsBtn.SetText(label)
	}
	c.agentsBtn.Show()
	if c.drawerOpen {
		c.refreshDrawer()
	}
}

func (c *chatPanel) toggleAgentsDrawer() {
	c.drawerOpen = !c.drawerOpen
	c.applyDrawer()
}

// applyDrawer swaps the panel body between the plain message scroll and a
// split with the drawer.
func (c *chatPanel) applyDrawer() {
	if !c.drawerOpen {
		c.center.Objects = []fyne.CanvasObject{c.scroll}
		c.center.Refresh()
		return
	}
	if c.drawerBox == nil {
		c.buildDrawer()
	}
	sp := container.NewHSplit(c.scroll, c.drawerBox)
	sp.SetOffset(0.66)
	c.center.Objects = []fyne.CanvasObject{sp}
	c.center.Refresh()
	c.refreshDrawer()
}

func (c *chatPanel) buildDrawer() {
	c.workerList = widget.NewList(
		func() int { return len(c.drawerWorkers) },
		func() fyne.CanvasObject { return widget.NewLabel("worker") },
		func(i widget.ListItemID, o fyne.CanvasObject) {
			if i >= len(c.drawerWorkers) {
				return
			}
			w := c.drawerWorkers[i]
			o.(*widget.Label).SetText(workerBadge(w.Status) + " " + clipRunes(w.Task, 46))
		},
	)
	c.workerList.OnSelected = func(i widget.ListItemID) {
		c.selWorker = i
		c.updateWorkerDetail()
	}

	c.workerTitle = widget.NewLabelWithStyle("", fyne.TextAlignLeading, fyne.TextStyle{Bold: true})
	c.workerBody = widget.NewLabel("")
	c.workerBody.Wrapping = fyne.TextWrapWord

	title := widget.NewLabelWithStyle("Sub-agents", fyne.TextAlignLeading, fyne.TextStyle{Bold: true})
	detail := container.NewVScroll(container.NewVBox(c.workerTitle, c.workerBody))
	body := container.NewVSplit(c.workerList, detail)
	body.SetOffset(0.4)
	c.drawerBox = container.NewBorder(
		container.NewVBox(title, widget.NewSeparator()), nil, nil, nil, body)
}

// refreshDrawer re-snapshots the worker list and redraws. UI-goroutine only.
func (c *chatPanel) refreshDrawer() {
	c.tab.mu.Lock()
	ws := make([]WorkerInfo, 0, len(c.tab.Workers))
	for _, w := range c.tab.Workers {
		ws = append(ws, *w)
	}
	c.tab.mu.Unlock()

	c.drawerWorkers = ws
	if c.workerList != nil {
		c.workerList.Refresh()
	}
	if c.selWorker >= 0 {
		c.updateWorkerDetail()
	}
}

func (c *chatPanel) updateWorkerDetail() {
	if c.selWorker < 0 || c.selWorker >= len(c.drawerWorkers) {
		c.workerTitle.SetText("")
		c.workerBody.SetText("Select a sub-agent to see its task.")
		return
	}
	w := c.drawerWorkers[c.selWorker]
	c.workerTitle.SetText(w.Model + " — " + orDefault(w.Status, "running"))
	body := "Task:\n" + w.Task
	if w.Activity != "" {
		body += "\n\nDoing:\n" + w.Activity
	}
	if w.Result != "" {
		body += "\n\nResult:\n" + w.Result
	}
	c.workerBody.SetText(body)
}

func workerBadge(status string) string {
	switch status {
	case "done":
		return "✓"
	case "error":
		return "✗"
	default:
		return "●"
	}
}

func clipRunes(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n]) + "…"
}
