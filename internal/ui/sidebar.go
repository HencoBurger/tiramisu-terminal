package ui

import (
	"hash/fnv"
	"image/color"
	"maps"
	"math"
	"sort"
	"strings"
	"time"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/canvas"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/driver/desktop"
	"fyne.io/fyne/v2/theme"
	"fyne.io/fyne/v2/widget"

	"tiramisu/internal/app"
)

const (
	sidebarWidth     = 240
	drawerSlideTime  = 140 * time.Millisecond
	drawerScrimAlpha = 110 // the dimming beside the open drawer, of 255
	// How often the open drawer re-reads each running session's memory.
	drawerMemInterval = 3 * time.Second
	sessionDotSize    = 8
	sessionStripeW    = 4
	sessionRowPadX    = 10
	sessionCountW     = 14 // room kept for the tab count, right of the memory
	// Stored colour codes besides a palette name: "" derives the colour from
	// the session's name, sessionColorNone switches the colour off.
	sessionColorAuto = ""
	sessionColorNone = "none"
)

// sessionColors is the colour-code palette, in menu order. Sessions store the
// name, so the shades can be tuned without touching saved sessions.
var sessionColors = []struct {
	Name  string
	Color color.NRGBA
}{
	{"Red", color.NRGBA{R: 0xe5, G: 0x48, B: 0x4d, A: 0xff}},
	{"Orange", color.NRGBA{R: 0xf7, G: 0x8c, B: 0x3a, A: 0xff}},
	{"Yellow", color.NRGBA{R: 0xe6, G: 0xc2, B: 0x2e, A: 0xff}},
	{"Green", color.NRGBA{R: 0x46, G: 0xb8, B: 0x5a, A: 0xff}},
	{"Teal", color.NRGBA{R: 0x2b, G: 0xb5, B: 0xa8, A: 0xff}},
	{"Blue", color.NRGBA{R: 0x4c, G: 0x8d, B: 0xf6, A: 0xff}},
	{"Purple", color.NRGBA{R: 0x9b, G: 0x6c, B: 0xf2, A: 0xff}},
	{"Pink", color.NRGBA{R: 0xe8, G: 0x6a, B: 0xb0, A: 0xff}},
}

// sessionColor resolves a palette name; ok is false for anything else.
func sessionColor(name string) (c color.Color, ok bool) {
	for _, p := range sessionColors {
		if p.Name == name {
			return p.Color, true
		}
	}
	return color.Transparent, false
}

// resolveSessionColor turns a session's stored colour code into the colour to
// draw: a picked palette colour, none, or — the default — one generated from
// the session's name. ok is false when nothing should be drawn.
func resolveSessionColor(stored, sessionName string) (c color.Color, ok bool) {
	switch stored {
	case sessionColorAuto:
		return autoSessionColor(sessionName), true
	case sessionColorNone:
		return color.Transparent, false
	}
	return sessionColor(stored)
}

// autoSessionColor generates a session's colour from its name: the name's hash
// picks the hue, at a fixed saturation and lightness that reads on both the
// dark and the light theme. The same name always gives the same colour
// (ignoring case and surrounding space), on every machine.
func autoSessionColor(sessionName string) color.NRGBA {
	h := fnv.New32a()
	h.Write([]byte(strings.ToLower(strings.TrimSpace(sessionName))))
	// Spread by the golden angle so near-identical hashes land far apart.
	hue := math.Mod(float64(h.Sum32())*137.50776405, 360)
	return hslColor(hue, 0.62, 0.58)
}

// hslColor converts hue (degrees), saturation and lightness (0..1) to RGB.
func hslColor(h, s, l float64) color.NRGBA {
	c := (1 - math.Abs(2*l-1)) * s
	x := c * (1 - math.Abs(math.Mod(h/60, 2)-1))
	m := l - c/2
	var r, g, b float64
	switch {
	case h < 60:
		r, g = c, x
	case h < 120:
		r, g = x, c
	case h < 180:
		g, b = c, x
	case h < 240:
		g, b = x, c
	case h < 300:
		r, b = x, c
	default:
		r, b = c, x
	}
	to8 := func(v float64) uint8 { return uint8(math.Round((v + m) * 255)) }
	return color.NRGBA{R: to8(r), G: to8(g), B: to8(b), A: 0xff}
}

// applyColor paints the view's colour bar from its session's colour code.
func (v *sessionView) applyColor() {
	if v.colorBar == nil || v.session == nil {
		return
	}
	c, _ := resolveSessionColor(v.session.Color, v.session.Name)
	v.colorBar.FillColor = c
	v.colorBar.Refresh()
}

// sessionSidebar is the session drawer: every saved session in a panel that
// slides in over the left edge of the window, above the session content.
// Clicking a session puts it on screen (starting it if needed) and closes the
// drawer; so do Escape and a click on the dimmed area beside it. Running
// sessions show a status dot summed over their tabs. UI-goroutine only.
type sessionSidebar struct {
	ui        *UI
	rows      *fyne.Container
	root      *fyne.Container // scrim + panel; hidden while closed
	scrim     *tapCatcher
	slide     *drawerLayout
	anim      *fyne.Animation
	open      bool
	summaries []app.WindowSessionSummary
	// mem is each running session's memory, as shown ("1.2 GB"), by session
	// id. Refreshed only while the drawer is open (see watchMemory).
	mem     map[string]string
	memStop chan struct{}
}

func newSessionSidebar(u *UI) *sessionSidebar {
	s := &sessionSidebar{ui: u, rows: container.New(&sidebarRowsLayout{})}

	header := canvas.NewText("SESSIONS", theme.Color(theme.ColorNameDisabled))
	header.TextSize = theme.Size(theme.SizeNameCaptionText)
	header.TextStyle = fyne.TextStyle{Bold: true}

	add := widget.NewButtonWithIcon("New session", theme.ContentAddIcon(), func() {
		s.close()
		u.promptNewSession("", "")
	})
	add.Importance = widget.LowImportance
	add.Alignment = widget.ButtonAlignLeading

	others := widget.NewButtonWithIcon("Remote access", theme.ComputerIcon(), func() {
		s.close()
		u.remotes.showDialog()
	})
	others.Importance = widget.LowImportance
	others.Alignment = widget.ButtonAlignLeading

	body := container.NewBorder(
		container.NewPadded(container.NewPadded(header)),
		container.NewVBox(widget.NewSeparator(), add, others),
		nil, nil,
		container.NewVScroll(s.rows),
	)
	// The panel's ground swallows clicks, so one that misses a row doesn't
	// fall through to the scrim and close the drawer.
	panel := container.NewStack(newTapCatcher(theme.Color(colorNameTabStrip), nil), body)
	s.scrim = newTapCatcher(color.Transparent, s.close)
	s.slide = &drawerLayout{width: sidebarWidth}
	s.root = container.New(s.slide, s.scrim,
		container.NewBorder(nil, nil, nil, widget.NewSeparator(), panel))
	s.root.Hide()
	return s
}

func (s *sessionSidebar) object() fyne.CanvasObject { return s.root }

// reload re-reads the saved sessions from disk, then repaints. For structural
// changes (create, rename, delete, recolour); status changes only rebuild.
func (s *sessionSidebar) reload() {
	summaries, _ := s.ui.app.ListWindowSessions()
	// By name, not last-opened: rows must not jump when one is clicked.
	sort.SliceStable(summaries, func(i, j int) bool {
		a, b := strings.ToLower(summaries[i].Name), strings.ToLower(summaries[j].Name)
		if a != b {
			return a < b
		}
		return summaries[i].ID < summaries[j].ID
	})
	s.summaries = summaries
	s.rebuild()
}

// rebuild repaints the rows from the cached list plus the live views.
func (s *sessionSidebar) rebuild() {
	u := s.ui
	type live struct {
		tabs    []*Tab
		current bool
		name    string
		color   string
	}
	u.mu.Lock()
	running := make(map[string]live, len(u.views))
	for _, v := range u.views {
		running[v.session.ID] = live{
			tabs:    append([]*Tab{}, v.tabs...),
			current: v == u.sessionView,
			name:    v.session.Name,
			color:   v.session.Color,
		}
	}
	u.mu.Unlock()

	s.rows.RemoveAll()
	for _, sum := range s.summaries {
		it := &sessionItem{ui: u, id: sum.ID, name: sum.Name, color: sum.Color, tabCount: sum.TabCount}
		if l, ok := running[sum.ID]; ok {
			it.mem = s.mem[sum.ID]
			it.running, it.current = true, l.current
			it.name, it.color, it.tabCount = l.name, l.color, len(l.tabs)
			it.status = sessionStatus(l.tabs)
		}
		it.ExtendBaseWidget(it)
		s.rows.Add(it)
	}
	u.remotes.addRows(s.rows)
	s.rows.Refresh()
}

func (s *sessionSidebar) show()  { s.setOpen(true) }
func (s *sessionSidebar) close() { s.setOpen(false) }

// toggle opens / closes the drawer (the menu button in the tab bar, and the
// toggle-sessions shortcut).
func (s *sessionSidebar) toggle() { s.setOpen(!s.open) }

// setOpen slides the drawer in or out. While it is open the keyboard belongs
// to it (Escape closes); closing hands focus back to the active tab.
func (s *sessionSidebar) setOpen(open bool) {
	if s.open == open {
		return
	}
	s.open = open
	if s.anim != nil {
		s.anim.Stop()
	}
	c := s.ui.win.Canvas()
	if open {
		s.root.Show()
		c.Unfocus() // so Escape reaches the canvas, not a terminal
		c.SetOnTypedKey(func(e *fyne.KeyEvent) {
			if e.Name == fyne.KeyEscape {
				s.close()
			}
		})
		s.watchMemory()
	} else {
		if s.memStop != nil {
			close(s.memStop)
			s.memStop = nil
		}
		c.SetOnTypedKey(nil)
		if t := s.ui.activeTab(); t != nil {
			t.content.focus()
		}
	}

	from, to := s.slide.shown, float32(0)
	if open {
		to = 1
	}
	s.anim = fyne.NewAnimation(drawerSlideTime, func(p float32) {
		s.setShown(from + (to-from)*p)
		if p == 1 && !s.open {
			s.root.Hide()
		}
	})
	s.anim.Curve = fyne.AnimationEaseOut
	s.anim.Start()
}

// watchMemory keeps the rows' memory figures fresh for as long as the drawer
// is open: one read now, then one every drawerMemInterval. Nothing is read
// while the drawer is closed.
func (s *sessionSidebar) watchMemory() {
	s.applyMemory(s.readMemory())
	stop := make(chan struct{})
	s.memStop = stop
	go func() {
		tick := time.NewTicker(drawerMemInterval)
		defer tick.Stop()
		for {
			select {
			case <-stop:
				return
			case <-tick.C:
				mem := s.readMemory()
				s.ui.do(func() {
					select {
					case <-stop: // closed meanwhile
					default:
						s.applyMemory(mem)
					}
				})
			}
		}
	}()
}

// readMemory measures every running session: the memory held by the process
// trees of its tabs. Sessions that can't be measured are left out. Safe from
// any goroutine.
func (s *sessionSidebar) readMemory() map[string]string {
	u := s.ui
	u.mu.Lock()
	tabIDs := make(map[string][]string, len(u.views))
	for _, v := range u.views {
		ids := make([]string, 0, len(v.tabs))
		for _, t := range v.tabs {
			ids = append(ids, t.State.ID)
		}
		tabIDs[v.session.ID] = ids
	}
	u.mu.Unlock()

	out := make(map[string]string, len(tabIDs))
	for id, ids := range tabIDs {
		if n, ok := u.app.TabsMemory(ids); ok {
			out[id] = formatMemory(n)
		}
	}
	return out
}

// applyMemory shows new figures, repainting only if one changed. UI goroutine.
func (s *sessionSidebar) applyMemory(mem map[string]string) {
	if maps.Equal(mem, s.mem) {
		return
	}
	s.mem = mem
	s.rebuild()
}

// formatMemory renders a byte count the way the rows show it: whole megabytes
// below a gigabyte, one decimal of gigabytes above.
func formatMemory(n int64) string {
	const mb, gb = 1 << 20, 1 << 30
	if n < gb {
		return itoa(int(n/mb)) + " MB"
	}
	tenths := (n*10 + gb/2) / gb
	return itoa(int(tenths/10)) + "." + itoa(int(tenths%10)) + " GB"
}

// setShown places the drawer at a point of its slide: 0 closed, 1 fully open.
func (s *sessionSidebar) setShown(p float32) {
	s.slide.shown = p
	s.scrim.rect.FillColor = color.NRGBA{A: uint8(p * drawerScrimAlpha)}
	s.scrim.rect.Refresh()
	s.slide.Layout(s.root.Objects, s.root.Size())
}

// statusRank orders statuses by how much they want the user: a tab waiting on
// them first, then a failure, then something finished and not yet looked at,
// then work still running.
func statusRank(st SessionStatus) int {
	switch st {
	case StatusWaiting:
		return 4
	case StatusError:
		return 3
	case StatusDone:
		return 2
	case StatusThink, StatusToolUse:
		return 1
	}
	return 0
}

// sessionStatus sums a session's tabs into one dot: the highest-ranking tab
// status (see statusRank).
func sessionStatus(tabs []*Tab) SessionStatus {
	rank := statusRank
	best := StatusIdle
	for _, t := range tabs {
		t.State.mu.Lock()
		st := t.State.Status
		t.State.mu.Unlock()
		if rank(st) > rank(best) {
			best = st
		}
	}
	return best
}

// setSessionColor colour-codes a session, running or not.
func (u *UI) setSessionColor(id, name string) {
	if v := u.viewFor(id); v != nil {
		u.mu.Lock()
		v.session.Color = name
		u.mu.Unlock()
		v.applyColor()
	}
	_ = u.app.SetWindowSessionColor(id, name)
	u.sidebar.reload()
}

// sessionItem is one drawer row: colour stripe, status dot, name, the memory
// its tabs hold (running sessions, where it can be measured) and tab count.
// Click selects the session; right-click opens its menu.
type sessionItem struct {
	widget.BaseWidget
	ui       *UI
	id       string
	name     string
	color    string
	tabCount int
	mem      string // "" when not running or not measurable
	running  bool
	current  bool
	status   SessionStatus
	hovered  bool
	menu     func() []*fyne.MenuItem // in place of the usual one
}

var _ desktop.Hoverable = (*sessionItem)(nil)

func (it *sessionItem) Tapped(*fyne.PointEvent) { it.ui.selectSession(it.id) }

func (it *sessionItem) TappedSecondary(e *fyne.PointEvent) {
	u := it.ui
	if it.menu != nil {
		widget.ShowPopUpMenuAtPosition(fyne.NewMenu("", it.menu()...), u.win.Canvas(), e.AbsolutePosition)
		return
	}
	id, name := it.id, it.name
	open := fyne.NewMenuItem("Open", func() { u.selectSession(id) })
	open.Disabled = it.current
	items := []*fyne.MenuItem{open}
	if it.running {
		items = append(items, fyne.NewMenuItem("Stop…", func() {
			if v := u.viewFor(id); v != nil {
				u.confirmStopSession(v)
			}
		}))
	}

	auto := fyne.NewMenuItem("Auto (from name)", func() { u.setSessionColor(id, sessionColorAuto) })
	auto.Checked = it.color == sessionColorAuto
	auto.Icon = swatchResource(autoSessionColor(name))
	none := fyne.NewMenuItem("None", func() { u.setSessionColor(id, sessionColorNone) })
	none.Checked = it.color == sessionColorNone
	colours := []*fyne.MenuItem{auto, none, fyne.NewMenuItemSeparator()}
	for _, p := range sessionColors {
		pick := p.Name
		mi := fyne.NewMenuItem(pick, func() { u.setSessionColor(id, pick) })
		mi.Checked = pick == it.color
		mi.Icon = swatchResource(p.Color)
		colours = append(colours, mi)
	}
	colourItem := fyne.NewMenuItem("Colour", nil)
	colourItem.ChildMenu = fyne.NewMenu("", colours...)

	items = append(items,
		fyne.NewMenuItemSeparator(),
		colourItem,
		fyne.NewMenuItem("Secrets…", func() { u.showSecrets(id, name) }),
		fyne.NewMenuItem("Rename…", func() { u.promptRenameSession(id, name, nil) }),
		fyne.NewMenuItem("Delete…", func() { u.confirmDeleteSession(id, name) }),
	)
	widget.ShowPopUpMenuAtPosition(fyne.NewMenu("", items...), u.win.Canvas(), e.AbsolutePosition)
}

func (it *sessionItem) MouseIn(*desktop.MouseEvent)    { it.hovered = true; it.Refresh() }
func (it *sessionItem) MouseMoved(*desktop.MouseEvent) {}
func (it *sessionItem) MouseOut()                      { it.hovered = false; it.Refresh() }

func (it *sessionItem) CreateRenderer() fyne.WidgetRenderer {
	r := &sessionItemRenderer{item: it}
	r.bg = canvas.NewRectangle(color.Transparent)
	stripeColor, _ := resolveSessionColor(it.color, it.name)
	r.stripe = canvas.NewRectangle(stripeColor)

	r.dot = canvas.NewCircle(color.Transparent)
	if it.running {
		r.dot.FillColor = statusColor(it.status)
	} else { // not started: a hollow ring
		r.dot.StrokeColor = theme.Color(theme.ColorNameDisabled)
		r.dot.StrokeWidth = 1
	}

	r.name = widget.NewLabel(it.name)
	r.name.Truncation = fyne.TextTruncateEllipsis
	if it.current {
		r.name.TextStyle = fyne.TextStyle{Bold: true}
	}
	if !it.running {
		r.name.Importance = widget.LowImportance
	}
	r.count = canvas.NewText(itoa(it.tabCount), theme.Color(theme.ColorNameDisabled))
	r.count.TextSize = theme.Size(theme.SizeNameCaptionText)
	r.mem = canvas.NewText(it.mem, theme.Color(theme.ColorNameDisabled))
	r.mem.TextSize = theme.Size(theme.SizeNameCaptionText)

	r.objects = []fyne.CanvasObject{r.bg, r.stripe, r.dot, r.name, r.mem, r.count}
	r.Refresh()
	return r
}

type sessionItemRenderer struct {
	item    *sessionItem
	bg      *canvas.Rectangle
	stripe  *canvas.Rectangle
	dot     *canvas.Circle
	name    *widget.Label
	mem     *canvas.Text
	count   *canvas.Text
	objects []fyne.CanvasObject
}

func (r *sessionItemRenderer) Layout(size fyne.Size) {
	r.bg.Resize(size)
	r.stripe.Resize(fyne.NewSize(sessionStripeW, size.Height))

	x := float32(sessionStripeW + sessionRowPadX)
	r.dot.Resize(fyne.NewSize(sessionDotSize, sessionDotSize))
	r.dot.Move(fyne.NewPos(x, (size.Height-sessionDotSize)/2))
	x += sessionDotSize

	cm := r.count.MinSize()
	countX := size.Width - sessionRowPadX - cm.Width
	r.count.Resize(cm)
	r.count.Move(fyne.NewPos(countX, (size.Height-cm.Height)/2))

	// The count column is as wide as two digits, so the memory figures line
	// up down the list whatever each row's count is.
	memRight := size.Width - sessionRowPadX - fyne.Max(cm.Width, sessionCountW) - sessionRowPadX
	nameEnd := countX
	if r.item.mem != "" {
		mm := r.mem.MinSize()
		r.mem.Resize(mm)
		r.mem.Move(fyne.NewPos(memRight-mm.Width, (size.Height-mm.Height)/2))
		nameEnd = memRight - mm.Width
	}

	nameW := nameEnd - x
	if nameW < 0 {
		nameW = 0
	}
	r.name.Resize(fyne.NewSize(nameW, size.Height))
	r.name.Move(fyne.NewPos(x, 0))
}

func (r *sessionItemRenderer) MinSize() fyne.Size {
	return fyne.NewSize(sidebarWidth/2, r.name.MinSize().Height)
}

func (r *sessionItemRenderer) Refresh() {
	switch {
	case r.item.current:
		r.bg.FillColor = theme.Color(theme.ColorNameBackground)
	case r.item.hovered:
		r.bg.FillColor = theme.Color(theme.ColorNameHover)
	default:
		r.bg.FillColor = color.Transparent
	}
	canvas.Refresh(r.bg)
}

func (r *sessionItemRenderer) Objects() []fyne.CanvasObject { return r.objects }
func (r *sessionItemRenderer) Destroy()                     {}

// swatchResource is a small filled-circle icon in a palette colour, for the
// colour menu.
func swatchResource(c color.NRGBA) fyne.Resource {
	hex := func(b uint8) string {
		const d = "0123456789abcdef"
		return string([]byte{d[b>>4], d[b&0xf]})
	}
	fill := "#" + hex(c.R) + hex(c.G) + hex(c.B)
	svg := `<svg xmlns="http://www.w3.org/2000/svg" width="24" height="24" viewBox="0 0 24 24">` +
		`<circle cx="12" cy="12" r="8" fill="` + fill + `"/></svg>`
	return fyne.NewStaticResource("swatch-"+fill+".svg", []byte(svg))
}

// drawerLayout lays out the drawer layer: the scrim (first object) over the
// whole window, the panel (second) at a fixed width against the left edge,
// slid off-screen by how far shown is below 1.
type drawerLayout struct {
	width float32
	shown float32
}

func (l *drawerLayout) MinSize([]fyne.CanvasObject) fyne.Size { return fyne.NewSize(0, 0) }

func (l *drawerLayout) Layout(objects []fyne.CanvasObject, size fyne.Size) {
	objects[0].Resize(size)
	objects[0].Move(fyne.NewPos(0, 0))
	objects[1].Resize(fyne.NewSize(l.width, size.Height))
	objects[1].Move(fyne.NewPos(-l.width*(1-l.shown), 0))
}

// tapCatcher is a filled rectangle that takes the pointer events landing on
// it — clicks, scrolls, hovers — so they don't reach whatever lies beneath.
// onTap, if set, runs on a click.
type tapCatcher struct {
	widget.BaseWidget
	rect  *canvas.Rectangle
	onTap func()
}

var (
	_ desktop.Hoverable = (*tapCatcher)(nil)
	_ fyne.Scrollable   = (*tapCatcher)(nil)
)

func newTapCatcher(fill color.Color, onTap func()) *tapCatcher {
	c := &tapCatcher{rect: canvas.NewRectangle(fill), onTap: onTap}
	c.ExtendBaseWidget(c)
	return c
}

func (c *tapCatcher) CreateRenderer() fyne.WidgetRenderer {
	return widget.NewSimpleRenderer(c.rect)
}

func (c *tapCatcher) Tapped(*fyne.PointEvent) {
	if c.onTap != nil {
		c.onTap()
	}
}
func (c *tapCatcher) TappedSecondary(e *fyne.PointEvent) { c.Tapped(e) }
func (c *tapCatcher) Scrolled(*fyne.ScrollEvent)         {}
func (c *tapCatcher) MouseIn(*desktop.MouseEvent)        {}
func (c *tapCatcher) MouseMoved(*desktop.MouseEvent)     {}
func (c *tapCatcher) MouseOut()                          {}

// sidebarRowsLayout stacks rows top to bottom with no gap, each the full
// width, so a row's highlight and colour stripe run edge to edge.
type sidebarRowsLayout struct{}

func (sidebarRowsLayout) MinSize(objects []fyne.CanvasObject) fyne.Size {
	var w, h float32
	for _, o := range objects {
		m := o.MinSize()
		if m.Width > w {
			w = m.Width
		}
		h += m.Height
	}
	return fyne.NewSize(w, h)
}

func (sidebarRowsLayout) Layout(objects []fyne.CanvasObject, size fyne.Size) {
	var y float32
	for _, o := range objects {
		h := o.MinSize().Height
		o.Resize(fyne.NewSize(size.Width, h))
		o.Move(fyne.NewPos(0, y))
		y += h
	}
}
