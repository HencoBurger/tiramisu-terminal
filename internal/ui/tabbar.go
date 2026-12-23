package ui

import (
	"image/color"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/canvas"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/driver/desktop"
	"fyne.io/fyne/v2/theme"
	"fyne.io/fyne/v2/widget"
)

// tabBar is a custom horizontal tab strip. DocTabs lacks rename, right-click
// menus and reordering, so we build our own from tappable items plus a "+"
// menu and a session button.
type tabBar struct {
	ui     *UI
	row    *fyne.Container // the scrollable item row
	root   fyne.CanvasObject
	addBtn *widget.Button // the "+" button (menu anchor)
}

func newTabBar(u *UI) *tabBar {
	tb := &tabBar{ui: u}
	tb.row = container.NewHBox()

	add := widget.NewButtonWithIcon("", theme.ContentAddIcon(), func() {
		tb.showAddMenu()
	})
	add.Importance = widget.LowImportance
	tb.addBtn = add

	// Shows / hides the session sidebar.
	sessionBtn := widget.NewButtonWithIcon("", theme.ListIcon(), func() {
		u.sidebar.toggle()
	})
	sessionBtn.Importance = widget.LowImportance

	settingsBtn := widget.NewButtonWithIcon("", theme.SettingsIcon(), func() {
		u.showSettings()
	})
	settingsBtn.Importance = widget.LowImportance

	scroll := container.NewHScroll(tb.row)
	strip := container.NewBorder(nil, widget.NewSeparator(), nil,
		container.NewHBox(add, sessionBtn, settingsBtn),
		scroll,
	)
	// The strip sits on its own darker ground so it reads as the window's
	// chrome, distinct from the panel below (see colorNameTabStrip).
	tb.root = container.NewStack(canvas.NewRectangle(theme.Color(colorNameTabStrip)), strip)
	return tb
}

func (tb *tabBar) object() fyne.CanvasObject { return tb.root }

// rebuild repaints the item row from the current tab list. UI-goroutine only.
func (tb *tabBar) rebuild() {
	tb.ui.mu.Lock()
	tabs := append([]*Tab{}, tb.ui.tabs...)
	active := tb.ui.active
	tb.ui.mu.Unlock()

	tb.row.RemoveAll()
	for i, t := range tabs {
		tb.row.Add(newTabItem(tb.ui, t, i, i == active))
	}
	tb.row.Refresh()
}

func (tb *tabBar) showAddMenu() {
	u := tb.ui
	term := fyne.NewMenuItem("New Terminal", func() { u.addTab("terminal", "", "") })
	// Shell profiles get a submenu: Default plus one entry per profile.
	if profiles := u.app.GetGlobalConfig().ShellProfiles; len(profiles) > 0 {
		sub := []*fyne.MenuItem{
			fyne.NewMenuItem("Default shell", func() { u.addTab("terminal", "", "") }),
		}
		for _, p := range profiles {
			name := p.Name
			sub = append(sub, fyne.NewMenuItem(name, func() {
				u.addTerminalTabWithProfile("", name, name)
			}))
		}
		term.ChildMenu = fyne.NewMenu("", sub...)
	}
	items := []*fyne.MenuItem{
		fyne.NewMenuItem("New Chat", func() { u.addTab("chat", "", "") }),
		term,
		u.newClaudeMenuItem(),
		fyne.NewMenuItem("Open Claude Session…", func() { u.showClaudeSessionPicker() }),
		fyne.NewMenuItem("New Editor", func() { u.addTab("ide", "", "") }),
	}
	pop := widget.NewPopUpMenu(fyne.NewMenu("", items...), u.win.Canvas())
	// Right-align the menu under the "+" button so it drops down from the
	// button (its right edge), not from the far-left of the tab bar.
	btnPos := fyne.CurrentApp().Driver().AbsolutePositionForObject(tb.addBtn)
	x := btnPos.X + tb.addBtn.Size().Width - pop.MinSize().Width
	if x < 0 {
		x = 0
	}
	pop.ShowAtPosition(fyne.NewPos(x, btnPos.Y+tb.addBtn.Size().Height))
}

// tabItem is a single clickable tab with type glyph, name, status dot and a
// close button; right-click opens the context menu.
type tabItem struct {
	widget.BaseWidget
	ui       *UI
	tab      *Tab
	index    int
	isActive bool
}

func newTabItem(u *UI, t *Tab, index int, active bool) *tabItem {
	it := &tabItem{ui: u, tab: t, index: index, isActive: active}
	it.ExtendBaseWidget(it)
	return it
}

func (it *tabItem) typeGlyph() string {
	switch it.tab.State.Type {
	case "terminal":
		return "❯ "
	case "ide":
		return "✎ "
	default:
		return "" // chat: no glyph
	}
}

func (it *tabItem) CreateRenderer() fyne.WidgetRenderer {
	// Inactive tabs are flat on the strip; the active one is filled with the
	// content colour and carries an accent bar along its top, so it looks
	// attached to the panel it selects.
	bg := canvas.NewRectangle(color.Transparent)
	accent := canvas.NewRectangle(theme.Color(theme.ColorNamePrimary))
	accent.Hide()
	name := widget.NewLabel(it.typeGlyph() + it.tab.State.Name)
	status := canvas.NewCircle(statusColor(it.tab.State.Status))
	status.Resize(fyne.NewSize(8, 8))
	closeBtn := widget.NewButtonWithIcon("", theme.CancelIcon(), func() {
		it.ui.closeTab(it.index)
	})
	closeBtn.Importance = widget.LowImportance

	content := container.NewHBox(
		container.NewCenter(status),
		name,
		closeBtn,
	)
	if it.isActive {
		bg.FillColor = theme.Color(theme.ColorNameBackground)
		accent.Show()
	}
	if it.ui.dragging == it.tab { // lifted: show it's the one moving
		bg.FillColor = theme.Color(theme.ColorNameHover)
	}
	return &tabItemRenderer{item: it, bg: bg, accent: accent, content: content, status: status,
		objects: []fyne.CanvasObject{bg, accent, content}}
}

func (it *tabItem) Tapped(_ *fyne.PointEvent) { it.ui.setActive(it.index) }

func (it *tabItem) TappedSecondary(e *fyne.PointEvent) {
	u := it.ui
	i := it.index
	items := []*fyne.MenuItem{
		fyne.NewMenuItem("Rename…", func() { u.promptRename(i) }),
		fyne.NewMenuItem("Close", func() { u.closeTab(i) }),
		fyne.NewMenuItem("Close Others", func() { u.closeOthers(i) }),
		fyne.NewMenuItem("Move Left", func() { u.moveTab(i, -1) }),
		fyne.NewMenuItem("Move Right", func() { u.moveTab(i, 1) }),
	}
	// A terminal tab named after a Claude session (and not already running
	// one) can reopen that session in place.
	if e, ok := u.claudeSessionForTab(it.tab.State); ok {
		resume := fyne.NewMenuItem("Resume Claude Session", func() { u.resumeClaudeInTab(it.tab, e) })
		items = append([]*fyne.MenuItem{resume, fyne.NewMenuItemSeparator()}, items...)
	}
	widget.ShowPopUpMenuAtPosition(fyne.NewMenu("", items...), u.win.Canvas(), e.AbsolutePosition)
}

type tabItemRenderer struct {
	item    *tabItem
	bg      *canvas.Rectangle
	accent  *canvas.Rectangle // active-tab bar along the top edge
	content *fyne.Container
	status  *canvas.Circle
	objects []fyne.CanvasObject
}

func (r *tabItemRenderer) Layout(size fyne.Size) {
	r.bg.Resize(size)
	r.accent.Resize(fyne.NewSize(size.Width, 2))
	r.content.Resize(size)
}
func (r *tabItemRenderer) MinSize() fyne.Size {
	m := r.content.MinSize()
	return fyne.NewSize(m.Width, m.Height)
}
func (r *tabItemRenderer) Refresh() {
	r.status.FillColor = statusColor(r.item.tab.State.Status)
	canvas.Refresh(r.status)
	canvas.Refresh(r.bg)
}
func (r *tabItemRenderer) Objects() []fyne.CanvasObject { return r.objects }
func (r *tabItemRenderer) Destroy()                     {}

// promptRename shows an inline entry dialog to rename a tab.
func (u *UI) promptRename(idx int) {
	u.mu.Lock()
	if idx < 0 || idx >= len(u.tabs) {
		u.mu.Unlock()
		return
	}
	cur := u.tabs[idx].State.Name
	u.mu.Unlock()
	entry := widget.NewEntry()
	entry.SetText(cur)
	showFormDialog(u.win, "Rename tab", entry, func(ok bool) {
		if ok && entry.Text != "" {
			u.renameTab(idx, entry.Text)
		}
	})
}

var _ desktop.Mouseable = (*tabItem)(nil)
var _ fyne.Draggable = (*tabItem)(nil)

// Dragged reorders live: the tab follows the pointer along the strip, swapping
// with a neighbour once the pointer passes that neighbour's middle. The strip
// is rebuilt on every move (new item widgets), but Fyne keeps delivering the
// drag to this item with canvas coordinates, so it stays the handle.
func (it *tabItem) Dragged(e *fyne.DragEvent) { it.ui.dragTab(it.tab, e.AbsolutePosition.X) }
func (it *tabItem) DragEnd()                  { it.ui.endTabDrag(it.tab) }

// dragTab moves t to the slot the pointer (canvas x) is over. The target is
// worked out on the current item widths — see dragTarget — and applied as one
// move, so a fast drag across several tabs lands in one step.
func (u *UI) dragTab(t *Tab, x float32) {
	tb := u.tabBar
	if tb == nil {
		return
	}
	if u.dragging != t {
		u.dragging = t
		tb.rebuild() // lift styling
	}
	items := tb.row.Objects
	u.mu.Lock()
	idx := u.indexOfLocked(t)
	n := len(u.tabs)
	u.mu.Unlock()
	if idx < 0 || n != len(items) || n < 2 {
		return
	}
	widths := make([]float32, n)
	for i, o := range items {
		widths[i] = o.Size().Width
	}
	start := fyne.CurrentApp().Driver().AbsolutePositionForObject(items[0]).X
	if to := dragTarget(widths, theme.Padding(), start, idx, x); to != idx {
		u.moveTabTo(idx, to)
	}
}

func (u *UI) endTabDrag(t *Tab) {
	if u.dragging == t {
		u.dragging = nil
		if u.tabBar != nil {
			u.tabBar.rebuild()
		}
	}
}

// indexOfLocked returns t's position in u.tabs (caller holds u.mu), or -1.
func (u *UI) indexOfLocked(t *Tab) int {
	for i, x := range u.tabs {
		if x == t {
			return i
		}
	}
	return -1
}

// dragTarget picks the slot the tab at idx should occupy for a pointer at x,
// given the strip's item widths (current order), the gap between items and
// the strip's left edge. It walks: while x is past the middle of the tab
// that would be to the right, go right; while before the middle of the one
// to the left, go left. Each hop re-lays the row with the dragged tab in its
// new slot, and the dragged tab then spans the pointer, so the answer is
// stable — no flapping between two slots on tabs of different widths.
func dragTarget(widths []float32, pad, start float32, idx int, x float32) int {
	n := len(widths)
	if idx < 0 || idx >= n {
		return idx
	}
	to := idx
	// mid returns the centre of the tab at slot k when the dragged tab sits
	// at slot to (the other tabs keep their relative order).
	mid := func(k int) float32 {
		pos := start
		for s := 0; s <= k; s++ {
			// original index of the tab at slot s
			var i int
			switch {
			case s == to:
				i = idx
			case s < to:
				i = s
				if i >= idx {
					i++
				}
			default: // s > to
				i = s
				if i <= idx {
					i--
				}
			}
			if s == k {
				return pos + widths[i]/2
			}
			pos += widths[i] + pad
		}
		return pos
	}
	for hops := 0; hops < n; hops++ {
		switch {
		case to+1 < n && x > mid(to+1):
			to++
		case to > 0 && x < mid(to-1):
			to--
		default:
			return to
		}
	}
	return to
}

// MouseDown/MouseUp satisfy desktop.Mouseable so middle-click could close later;
// currently no-ops beyond enabling secondary-tap detection reliability.
func (it *tabItem) MouseDown(*desktop.MouseEvent) {}
func (it *tabItem) MouseUp(*desktop.MouseEvent)   {}
