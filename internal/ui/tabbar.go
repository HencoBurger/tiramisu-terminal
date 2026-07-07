package ui

import (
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

	sessionBtn := widget.NewButtonWithIcon("", theme.ListIcon(), func() {
		u.showSessionSwitcher()
	})
	sessionBtn.Importance = widget.LowImportance

	settingsBtn := widget.NewButtonWithIcon("", theme.SettingsIcon(), func() {
		u.showSettings()
	})
	settingsBtn.Importance = widget.LowImportance

	scroll := container.NewHScroll(tb.row)
	tb.root = container.NewBorder(nil, nil, nil,
		container.NewHBox(add, sessionBtn, settingsBtn),
		scroll,
	)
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
	bg := canvas.NewRectangle(theme.Color(theme.ColorNameBackground))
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
		bg.FillColor = theme.Color(theme.ColorNameInputBackground)
		bg.StrokeColor = theme.Color(theme.ColorNamePrimary)
		bg.StrokeWidth = 2
	}
	return &tabItemRenderer{item: it, bg: bg, content: content, status: status, objects: []fyne.CanvasObject{bg, content}}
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
	widget.ShowPopUpMenuAtPosition(fyne.NewMenu("", items...), u.win.Canvas(), e.AbsolutePosition)
}

type tabItemRenderer struct {
	item    *tabItem
	bg      *canvas.Rectangle
	content *fyne.Container
	status  *canvas.Circle
	objects []fyne.CanvasObject
}

func (r *tabItemRenderer) Layout(size fyne.Size) {
	r.bg.Resize(size)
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

// MouseDown/MouseUp satisfy desktop.Mouseable so middle-click could close later;
// currently no-ops beyond enabling secondary-tap detection reliability.
func (it *tabItem) MouseDown(*desktop.MouseEvent) {}
func (it *tabItem) MouseUp(*desktop.MouseEvent)   {}
