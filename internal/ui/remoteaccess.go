package ui

import (
	"context"
	"errors"
	"image/color"
	"net"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/canvas"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/dialog"
	"fyne.io/fyne/v2/theme"
	"fyne.io/fyne/v2/widget"

	"tiramisu/internal/remote"
)

// remoteAccess is both ends of remote access in this window: sharing its
// sessions with paired devices, and using those of other computers. UI
// goroutine only, except where noted.
type remoteAccess struct {
	ui     *UI
	store  *remote.Store
	server *remote.Server
	links  []*remote.Link

	banner  *fyne.Container // one line per connected device, above everything
	shown   string          // who it names
	panel   *fyne.Container // the settings, as last opened
	open    string          // id of a session to show once it is there
	pending atomic.Bool
	closed  bool
}

func newRemoteAccess(u *UI) *remoteAccess {
	dir, err := u.app.ConfigDir()
	if err != nil {
		debugf("remote access: %v", err)
	}
	r := &remoteAccess{ui: u, store: remote.NewStore(dir), banner: container.NewVBox()}
	r.banner.Hide()
	r.server = remote.NewServer(u.app, remoteHost{u}, r.store, r.changed)
	return r
}

// start turns on what was on when the window was closed.
func (r *remoteAccess) start() {
	conf, err := r.store.Load()
	if err != nil {
		debugf("remote access: %v", err)
		return
	}
	if conf.Enabled {
		if err := r.server.Start(listenAddr); err != nil {
			debugf("remote access: %v", err)
		}
	}
	for _, c := range conf.Computers {
		r.links = append(r.links, remote.NewLink(r.store, c, r.changed))
	}
	r.refresh()
}

func (r *remoteAccess) close() {
	r.closed = true
	r.server.Stop()
	for _, l := range r.links {
		l.Close()
	}
}

// listenAddr is where the server listens: the Tailscale address.
// TIRAMISU_REMOTE_ADDR can name a loopback address instead, for development.
func listenAddr() string {
	if addr := os.Getenv("TIRAMISU_REMOTE_ADDR"); addr != "" {
		if host, _, err := net.SplitHostPort(addr); err == nil && net.ParseIP(host).IsLoopback() {
			return addr
		}
	}
	return remote.TailscaleAddr()
}

// changed has the window follow what happened on a connection, soon. Safe from
// any goroutine; many at once cost one refresh.
func (r *remoteAccess) changed() {
	if r.pending.CompareAndSwap(false, true) {
		time.AfterFunc(150*time.Millisecond, func() {
			r.pending.Store(false)
			r.ui.do(r.refresh)
		})
	}
}

func (r *remoteAccess) refresh() {
	if r.closed {
		return
	}
	u := r.ui
	r.drawBanner()
	if r.panel != nil {
		r.fillSettings()
	}
	u.mu.Lock()
	views := append([]*sessionView{}, u.views...)
	u.mu.Unlock()
	for _, v := range views {
		if v.remote != nil {
			v.remote.sync()
		}
	}
	if link, _ := r.find(r.open); link != nil {
		id := r.open
		r.open = ""
		u.selectSession(id)
	}
	u.sidebar.rebuild()
}

// drawBanner says who is connected to this computer, whatever is on screen.
func (r *remoteAccess) drawBanner() {
	var on []remote.Connected
	keys := ""
	for _, d := range r.server.Connected() {
		if !d.Blocked {
			on = append(on, d)
			keys += d.Key + d.Name + "\n"
		}
	}
	if keys == r.shown {
		return // laying out the window again would resize the terminals
	}
	r.shown = keys
	r.banner.RemoveAll()
	for _, d := range on {
		text := canvas.NewText(d.Name+" is connected to this computer", color.White)
		text.TextStyle.Bold = true
		end := widget.NewButton("Disconnect", func() { r.server.Disconnect(d.Key) })
		ground := canvas.NewRectangle(color.NRGBA{R: 0x9a, G: 0x4a, B: 0x12, A: 0xff})
		r.banner.Add(container.NewStack(ground, container.NewPadded(
			container.NewHBox(text, end))))
	}
	if len(r.banner.Objects) > 0 {
		r.banner.Show()
	} else {
		r.banner.Hide()
	}
	if c := r.ui.win.Content(); c != nil {
		c.Refresh()
	}
}

// --- the drawer ---

// addRows adds the other computers and their sessions to the drawer.
func (r *remoteAccess) addRows(rows *fyne.Container) {
	if r == nil {
		return
	}
	u := r.ui
	for _, l := range r.links {
		st, connected, problem := l.State()
		text := strings.ToUpper(l.Computer().Name)
		if problem != "" {
			text = "OFFLINE · " + text
		} else if !connected {
			text = "CONNECTING · " + text
		}
		name := widget.NewLabelWithStyle(text, fyne.TextAlignLeading, fyne.TextStyle{Bold: true})
		name.SizeName = theme.SizeNameCaptionText
		name.Importance = widget.LowImportance
		name.Truncation = fyne.TextTruncateEllipsis
		add := widget.NewButtonWithIcon("", theme.ContentAddIcon(), func() {
			u.sidebar.close()
			r.promptSession(l, "", "")
		})
		if !connected {
			add.Disable()
		}
		var more *widget.Button
		more = widget.NewButtonWithIcon("", theme.MoreHorizontalIcon(), func() {
			at := fyne.CurrentApp().Driver().AbsolutePositionForObject(more)
			widget.ShowPopUpMenuAtPosition(fyne.NewMenu("", r.computerMenu(l)...), u.win.Canvas(),
				at.AddXY(0, more.Size().Height))
		})
		add.Importance, more.Importance = widget.LowImportance, widget.LowImportance
		rows.Add(container.NewVBox(widget.NewSeparator(), container.NewBorder(nil, nil, nil, container.NewHBox(add, more), name)))

		for _, s := range st.Sessions {
			id := remoteViewID(l, s.ID)
			it := &sessionItem{ui: u, id: id, name: s.Name, color: s.Color, tabCount: len(s.Tabs), running: s.Running && connected}
			v := u.viewFor(id)
			it.current = v != nil && v == u.sessionView
			if v != nil {
				it.status = sessionStatus(v.tabs)
			} else {
				for _, t := range s.Tabs {
					if statusRank(t.Status) > statusRank(it.status) {
						it.status = t.Status
					}
				}
			}
			it.menu = func() []*fyne.MenuItem {
				items := []*fyne.MenuItem{fyne.NewMenuItem("Open", func() { u.selectSession(id) })}
				if v := u.viewFor(id); v != nil {
					items = append(items, fyne.NewMenuItem("Close here (keeps running)", func() { u.stopSession(v) }))
				}
				return items
			}
			it.ExtendBaseWidget(it)
			rows.Add(it)
		}
	}
}

func (r *remoteAccess) computerMenu(l *remote.Link) []*fyne.MenuItem {
	u := r.ui
	_, connected, problem := l.State()
	add := fyne.NewMenuItem("New session…", func() { u.sidebar.close(); r.promptSession(l, "", "") })
	add.Disabled = !connected
	items := []*fyne.MenuItem{add,
		fyne.NewMenuItem("Websites…", func() { u.sidebar.close(); r.showPorts(l) })}
	if problem != "" {
		items = append(items, fyne.NewMenuItem("Try again now", l.Retry), fyne.NewMenuItem("Why isn't it connected?", func() {
			showText(u, l.Computer().Name+" isn't connected", problem+"\n\nTiramisu keeps trying.")
		}))
	}
	return append(items, fyne.NewMenuItemSeparator(),
		fyne.NewMenuItem("Remove…", func() { r.confirmRemove(l) }))
}

// showText is an information dialog that wraps its text.
func showText(u *UI, title, text string) {
	l := widget.NewLabel(text)
	l.Wrapping = fyne.TextWrapWord
	d := dialog.NewCustom(title, "Close", l, u.win)
	d.Resize(fyne.NewSize(460, 200))
	d.Show()
}

// --- sessions on another computer ---

func (r *remoteAccess) promptSession(l *remote.Link, name, folder string) {
	u := r.ui
	nameEntry := widget.NewEntry()
	nameEntry.SetPlaceHolder("Session name")
	nameEntry.SetText(name)
	dir := widget.NewEntry()
	dir.SetPlaceHolder("Its home folder")
	dir.SetText(folder)
	browse := widget.NewButtonWithIcon("Browse…", theme.FolderOpenIcon(), func() {
		r.pickRemoteFolder(l, dir.Text, dir.SetText)
	})
	form := labeledForm(formRow{"Name", nameEntry},
		formRow{"Folder", container.NewBorder(nil, nil, nil, browse, dir)})
	d := dialog.NewCustomConfirm("New session on "+l.Computer().Name, "Create", "Cancel", form, func(ok bool) {
		if !ok {
			return
		}
		name, folder := orDefault(strings.TrimSpace(nameEntry.Text), "Session"), dir.Text
		go func() {
			id, err := l.CreateSession(name, folder)
			u.do(func() {
				if err != nil {
					r.promptSession(l, name, folder)
					dialog.ShowError(err, u.win)
					return
				}
				r.open = remoteViewID(l, id)
				r.refresh()
			})
		}()
	}, u.win)
	d.Resize(fyne.NewSize(560, 200))
	d.Show()
	u.win.Canvas().Focus(nameEntry)
}

// pickRemoteFolder browses the folders of another computer.
func (r *remoteAccess) pickRemoteFolder(l *remote.Link, start string, onPick func(string)) {
	u := r.ui
	var now remote.Folders
	path := widget.NewLabel("Loading…")
	path.Truncation = fyne.TextTruncateEllipsis
	var load func(dir string)
	up := widget.NewButtonWithIcon("", theme.MoveUpIcon(), func() { load(now.Parent) })
	up.Disable()
	list := widget.NewList(
		func() int { return len(now.Names) },
		func() fyne.CanvasObject {
			return container.NewHBox(widget.NewIcon(theme.FolderIcon()), widget.NewLabel(""))
		},
		func(i widget.ListItemID, o fyne.CanvasObject) {
			o.(*fyne.Container).Objects[1].(*widget.Label).SetText(now.Names[i])
		})
	load = func(dir string) {
		go func() {
			f, err := l.Folders(dir)
			u.do(func() {
				if err != nil {
					if now.Path == "" && dir != "" {
						load("") // what was typed isn't a folder: begin at home
						return
					}
					dialog.ShowError(err, u.win)
					return
				}
				now = *f
				path.SetText(now.Path)
				if now.Parent == "" {
					up.Disable()
				} else {
					up.Enable()
				}
				list.UnselectAll()
				list.ScrollToTop()
				list.Refresh()
			})
		}()
	}
	list.OnSelected = func(i widget.ListItemID) {
		load(strings.TrimSuffix(now.Path, "/") + "/" + now.Names[i])
	}
	d := dialog.NewCustomConfirm("Folder on "+l.Computer().Name, "Use this folder", "Cancel",
		container.NewBorder(container.NewBorder(nil, nil, up, nil, path), nil, nil, nil, list),
		func(ok bool) {
			if ok && now.Path != "" {
				onPick(now.Path)
			}
		}, u.win)
	d.Resize(fyne.NewSize(560, 440))
	d.Show()
	load(start)
}

// showPorts manages which ports of another computer are available here.
func (r *remoteAccess) showPorts(l *remote.Link) {
	u := r.ui
	name := l.Computer().Name
	box := container.NewVBox()
	var fill func()
	fill = func() {
		box.RemoveAll()
		for _, f := range l.Forwards() {
			text := "Port " + strconv.Itoa(f.Port) + " is at localhost:" + strconv.Itoa(f.Local)
			if f.Local != f.Port {
				text += "  (" + strconv.Itoa(f.Port) + " is in use here)"
			}
			visit := widget.NewButton("Open", func() {
				_ = u.fyneApp.OpenURL(&url.URL{Scheme: "http", Host: "localhost:" + strconv.Itoa(f.Local)})
			})
			if f.Local == 0 {
				text = "Port " + strconv.Itoa(f.Port) + ": " + f.Problem
				visit.Disable()
			}
			del := widget.NewButtonWithIcon("", theme.DeleteIcon(), func() {
				if err := l.Unforward(f.Port); err != nil {
					dialog.ShowError(err, u.win)
				}
				fill()
			})
			label := widget.NewLabel(text)
			label.Truncation = fyne.TextTruncateEllipsis
			box.Add(container.NewBorder(nil, nil, nil, container.NewHBox(visit, del), label))
		}
		box.Refresh()
	}
	fill()
	port := widget.NewEntry()
	port.SetPlaceHolder("Port, such as 3000")
	add := func() {
		n, err := strconv.Atoi(strings.TrimSpace(port.Text))
		if err != nil {
			err = errors.New("Enter the number of the port the site runs on.")
		} else {
			err = l.Forward(n)
		}
		if err != nil {
			dialog.ShowError(err, u.win)
			return
		}
		port.SetText("")
		fill()
	}
	port.OnSubmitted = func(string) { add() }
	hint := widget.NewLabel("Open a website that runs on " + name + " in this computer's browser. " +
		"The ports in this list stay available here, and are again after a restart.")
	hint.Wrapping = fyne.TextWrapWord
	d := dialog.NewCustom("Websites on "+name, "Close", container.NewBorder(hint,
		container.NewBorder(nil, nil, nil, widget.NewButtonWithIcon("Add", theme.ContentAddIcon(), add), port),
		nil, nil, container.NewVScroll(box)), u.win)
	d.Resize(fyne.NewSize(560, 380))
	d.Show()
	u.win.Canvas().Focus(port)
}

// --- settings: sharing and pairing ---

func (r *remoteAccess) showDialog() {
	d := dialog.NewCustom("Remote access", "Close", r.settings(), r.ui.win)
	d.Resize(fyne.NewSize(600, 460))
	d.Show()
}

// settings builds the controls. They take effect at once.
func (r *remoteAccess) settings() fyne.CanvasObject {
	r.panel = container.NewVBox()
	r.fillSettings()
	return container.NewVScroll(r.panel)
}

func (r *remoteAccess) fillSettings() {
	u := r.ui
	conf, err := r.store.Load()
	r.panel.RemoveAll()
	defer r.panel.Refresh()
	if err != nil {
		l := widget.NewLabel("The settings can't be read: " + err.Error())
		l.Wrapping = fyne.TextWrapWord
		r.panel.Add(l)
		return
	}
	heading := func(s string) {
		r.panel.Add(widget.NewLabelWithStyle(s, fyne.TextAlignLeading, fyne.TextStyle{Bold: true}))
	}
	note := func(s string) {
		l := widget.NewLabel(s)
		l.Wrapping = fyne.TextWrapWord
		r.panel.Add(l)
	}

	heading("Use this computer from another")
	allow := widget.NewCheck("Allow remote access", nil)
	allow.SetChecked(conf.Enabled)
	allow.OnChanged = r.setEnabled
	r.panel.Add(allow)
	note("Paired devices get full use of your terminals here, as if they sat at this computer. They connect over Tailscale only.")
	addr, problem := r.server.Status()
	if conf.Enabled {
		if addr != "" {
			note("Ready at " + strings.TrimSuffix(addr, ":"+strconv.Itoa(remote.DefaultPort)))
		} else {
			note(orDefault(problem, "Starting…"))
		}
		pair := widget.NewButtonWithIcon("Pair a device…", theme.ContentAddIcon(), r.showCode)
		if addr == "" {
			pair.Disable()
		}
		r.panel.Add(container.NewHBox(pair))
	}
	state := map[string]remote.Connected{}
	for _, c := range r.server.Connected() {
		state[c.Key] = c
	}
	for _, d := range conf.Devices {
		buttons := container.NewHBox()
		text := d.Name
		if c, ok := state[d.Key]; ok && c.Blocked {
			text += " — kept out"
			buttons.Add(widget.NewButton("Let back in", func() { r.server.Allow(d.Key) }))
		} else if ok {
			text += " — connected"
			buttons.Add(widget.NewButton("Disconnect", func() { r.server.Disconnect(d.Key) }))
		}
		buttons.Add(widget.NewButton("Revoke…", func() {
			dialog.ShowConfirm("Revoke access", d.Name+" won't be able to connect until you pair it again.", func(ok bool) {
				if !ok {
					return
				}
				if err := r.server.Revoke(d.Key); err != nil {
					dialog.ShowError(err, u.win)
				}
			}, u.win)
		}))
		label := widget.NewLabel(text)
		label.Truncation = fyne.TextTruncateEllipsis
		r.panel.Add(container.NewBorder(nil, nil, nil, buttons, label))
	}

	r.panel.Add(widget.NewSeparator())
	heading("Use another computer from here")
	for _, l := range r.links {
		c := l.Computer()
		text := c.Name + " (" + c.Addr + ")"
		if _, connected, problem := l.State(); connected {
			text += " — connected"
		} else if problem != "" {
			text += " — not connected"
		}
		label := widget.NewLabel(text)
		label.Truncation = fyne.TextTruncateEllipsis
		r.panel.Add(container.NewBorder(nil, nil, nil,
			widget.NewButton("Remove…", func() { r.confirmRemove(l) }), label))
	}
	r.panel.Add(container.NewHBox(widget.NewButtonWithIcon("Add remote computer…", theme.ContentAddIcon(), func() {
		r.promptAdd("", "")
	})))
}

func (r *remoteAccess) setEnabled(on bool) {
	err := r.store.Update(func(c *remote.Config) { c.Enabled = on })
	if err == nil && on {
		err = r.server.Start(listenAddr)
	}
	if !on {
		r.server.Stop() // even if that couldn't be stored
	}
	if err != nil {
		dialog.ShowError(err, r.ui.win)
	}
	r.changed()
}

func (r *remoteAccess) showCode() {
	code, err := r.server.PairingCode()
	if err != nil {
		dialog.ShowError(err, r.ui.win)
		return
	}
	addr, _ := r.server.Status()
	mono := func(s string) *widget.Label {
		l := widget.NewLabelWithStyle(s, fyne.TextAlignLeading, fyne.TextStyle{Monospace: true, Bold: true})
		l.Selectable = true
		return l
	}
	steps := widget.NewLabel("On the other computer, open Remote access in the session drawer, choose Add remote computer, and enter:")
	steps.Wrapping = fyne.TextWrapWord
	d := dialog.NewCustom("Pair a device", "Close", container.NewBorder(steps, nil, nil, nil,
		labeledForm(formRow{"Address", mono(strings.TrimSuffix(addr, ":"+strconv.Itoa(remote.DefaultPort)))},
			formRow{"Code", mono(code)},
			formRow{"", widget.NewLabel("The code works once, within 5 minutes.")})), r.ui.win)
	d.Resize(fyne.NewSize(520, 260))
	d.Show()
}

func (r *remoteAccess) promptAdd(addr, code string) {
	u := r.ui
	addrEntry, codeEntry := widget.NewEntry(), widget.NewEntry()
	addrEntry.SetPlaceHolder("Its Tailscale address or name")
	addrEntry.SetText(addr)
	codeEntry.SetPlaceHolder("XXXX-XXXX-XXXX-XXXX-XXXX")
	codeEntry.SetText(code)
	hint := widget.NewLabel("On the other computer, turn on Allow remote access and choose Pair a device.")
	hint.Wrapping = fyne.TextWrapWord
	d := dialog.NewCustomConfirm("Add remote computer", "Add", "Cancel",
		container.NewBorder(hint, nil, nil, nil, labeledForm(formRow{"Address", addrEntry}, formRow{"Code", codeEntry})),
		func(ok bool) {
			if !ok {
				return
			}
			addr, code := addrEntry.Text, codeEntry.Text
			go func() {
				ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
				defer cancel()
				comp, err := remote.Pair(ctx, r.store, addr, code)
				u.do(func() {
					if err != nil {
						r.promptAdd(addr, code)
						dialog.ShowError(err, u.win)
						return
					}
					r.removeLink(comp.Key) // paired again
					r.links = append(r.links, remote.NewLink(r.store, comp, r.changed))
					r.refresh()
				})
			}()
		}, u.win)
	d.Resize(fyne.NewSize(520, 260))
	d.Show()
	u.win.Canvas().Focus(addrEntry)
}

func (r *remoteAccess) confirmRemove(l *remote.Link) {
	name := l.Computer().Name
	dialog.ShowConfirm("Remove "+name, "Its sessions go on running over there. To use them from here again, you have to pair again.", func(ok bool) {
		if !ok {
			return
		}
		key := l.Computer().Key
		err := r.store.Update(func(c *remote.Config) {
			var left []remote.Computer
			for _, x := range c.Computers {
				if x.Key != key {
					left = append(left, x)
				}
			}
			c.Computers = left
		})
		if err != nil {
			dialog.ShowError(err, r.ui.win)
			return
		}
		r.removeLink(key)
		r.refresh()
	}, r.ui.win)
}

// removeLink ends the connection to a computer and closes its sessions here.
func (r *remoteAccess) removeLink(key string) {
	u := r.ui
	var left []*remote.Link
	for _, l := range r.links {
		if l.Computer().Key != key {
			left = append(left, l)
			continue
		}
		u.mu.Lock()
		views := append([]*sessionView{}, u.views...)
		u.mu.Unlock()
		for _, v := range views {
			if v.remote != nil && v.remote.link == l {
				u.stopSession(v)
			}
		}
		l.Close()
	}
	r.links = left
}
