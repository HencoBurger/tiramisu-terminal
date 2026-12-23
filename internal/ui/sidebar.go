package ui

import (
	"hash/fnv"
	"image/color"
	"math"
	"sort"
	"strings"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/canvas"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/driver/desktop"
	"fyne.io/fyne/v2/theme"
	"fyne.io/fyne/v2/widget"

	"tiramisu/internal/app"
)

const (
	sidebarWidth   = 210
	sessionDotSize = 8
	sessionStripeW = 4
	sessionRowPadX = 10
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

// sessionSidebar lists every saved session down the left edge of the window.
// Clicking one puts it on screen, starting it if needed; running sessions show
// a status dot summed over their tabs. UI-goroutine only.
type sessionSidebar struct {
	ui        *UI
	rows      *fyne.Container
	root      *fyne.Container
	summaries []app.WindowSessionSummary
}

func newSessionSidebar(u *UI) *sessionSidebar {
	s := &sessionSidebar{ui: u, rows: container.New(&sidebarRowsLayout{})}

	header := canvas.NewText("SESSIONS", theme.Color(theme.ColorNameDisabled))
	header.TextSize = theme.Size(theme.SizeNameCaptionText)
	header.TextStyle = fyne.TextStyle{Bold: true}

	add := widget.NewButtonWithIcon("New session", theme.ContentAddIcon(), func() {
		u.promptNewSession("", "")
	})
	add.Importance = widget.LowImportance
	add.Alignment = widget.ButtonAlignLeading

	body := container.NewBorder(
		container.NewPadded(container.NewPadded(header)),
		container.NewVBox(widget.NewSeparator(), add),
		nil, nil,
		container.NewVScroll(s.rows),
	)
	panel := container.NewStack(canvas.NewRectangle(theme.Color(colorNameTabStrip)), body)
	s.root = container.New(&sidebarWidthLayout{width: sidebarWidth},
		container.NewBorder(nil, nil, nil, widget.NewSeparator(), panel))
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
			it.running, it.current = true, l.current
			it.name, it.color, it.tabCount = l.name, l.color, len(l.tabs)
			it.status = sessionStatus(l.tabs)
		}
		it.ExtendBaseWidget(it)
		s.rows.Add(it)
	}
	s.rows.Refresh()
}

func (s *sessionSidebar) show() {
	if !s.root.Visible() {
		s.toggle()
	}
}

// toggle shows / hides the sidebar (the list button in the tab bar).
func (s *sessionSidebar) toggle() {
	if s.root.Visible() {
		s.root.Hide()
	} else {
		s.root.Show()
	}
	if c := s.ui.win.Content(); c != nil {
		c.Refresh()
	}
}

// sessionStatus sums a session's tabs into one dot: an error anywhere wins,
// then anything still working, then anything finished.
func sessionStatus(tabs []*Tab) SessionStatus {
	rank := func(st SessionStatus) int {
		switch st {
		case StatusError:
			return 3
		case StatusThink, StatusToolUse:
			return 2
		case StatusDone:
			return 1
		}
		return 0
	}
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

// sessionItem is one sidebar row: colour stripe, status dot, name, tab count.
// Click selects the session; right-click opens its menu.
type sessionItem struct {
	widget.BaseWidget
	ui       *UI
	id       string
	name     string
	color    string
	tabCount int
	running  bool
	current  bool
	status   SessionStatus
	hovered  bool
}

var _ desktop.Hoverable = (*sessionItem)(nil)

func (it *sessionItem) Tapped(*fyne.PointEvent) { it.ui.selectSession(it.id) }

func (it *sessionItem) TappedSecondary(e *fyne.PointEvent) {
	u := it.ui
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

	r.objects = []fyne.CanvasObject{r.bg, r.stripe, r.dot, r.name, r.count}
	r.Refresh()
	return r
}

type sessionItemRenderer struct {
	item    *sessionItem
	bg      *canvas.Rectangle
	stripe  *canvas.Rectangle
	dot     *canvas.Circle
	name    *widget.Label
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

	nameW := countX - x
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

// sidebarWidthLayout gives its children a fixed width and all the height.
type sidebarWidthLayout struct{ width float32 }

func (l *sidebarWidthLayout) MinSize(objects []fyne.CanvasObject) fyne.Size {
	var h float32
	for _, o := range objects {
		if m := o.MinSize().Height; m > h {
			h = m
		}
	}
	return fyne.NewSize(l.width, h)
}

func (l *sidebarWidthLayout) Layout(objects []fyne.CanvasObject, size fyne.Size) {
	for _, o := range objects {
		o.Resize(size)
		o.Move(fyne.NewPos(0, 0))
	}
}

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
