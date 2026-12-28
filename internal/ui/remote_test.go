package ui

import (
	"context"
	"encoding/json"
	"image/png"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"fyne.io/fyne/v2"

	"tiramisu/internal/app"
	"tiramisu/internal/remote"
	"tiramisu/internal/stage"
)

// newPairForTest builds two windows, a main computer with the named sessions
// and a laptop that is connected to it. What they do on the UI goroutine, and
// their refreshes, happen in waitFor and pump, on the goroutine of the test.
func newPairForTest(t *testing.T, names ...string) (home, laptop *UI, ids map[string]string) {
	t.Helper()
	laptop, _ = newShellForTest(t)
	home, ids = newShellForTest(t, names...)
	queue := make(chan func(), 10000)
	for _, u := range []*UI{home, laptop} {
		u.queue = queue
		u.remotes.pending.Store(true) // no refreshes of its own
		t.Cleanup(u.remotes.close)
	}
	if err := home.remotes.server.Start(func() string { return "127.0.0.1:0" }); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "listening", home, func() bool { a, _ := home.remotes.server.Status(); return a != "" })
	addr, _ := home.remotes.server.Status()
	code, err := home.remotes.server.PairingCode()
	if err != nil {
		t.Fatal(err)
	}
	comp, err := remote.Pair(context.Background(), laptop.remotes.store, addr, code)
	if err != nil {
		t.Fatal(err)
	}
	laptop.remotes.links = []*remote.Link{remote.NewLink(laptop.remotes.store, comp, func() {})}
	waitFor(t, "connected", laptop, func() bool { _, on, _ := laptop.remotes.links[0].State(); return on })
	return home, laptop, ids
}

func waitFor(t *testing.T, what string, u *UI, ok func() bool) {
	t.Helper()
	for end := time.Now().Add(8 * time.Second); time.Now().Before(end); time.Sleep(30 * time.Millisecond) {
		u.remotes.refresh()
		u.pump()
		if ok() {
			return
		}
	}
	t.Fatalf("timed out: %s", what)
}

// pump runs what waits for the UI goroutine.
func (u *UI) pump() {
	for {
		select {
		case fn := <-u.queue:
			fn()
		default:
			return
		}
	}
}

func saveShot(t *testing.T, u *UI, path string) {
	t.Helper()
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if err := png.Encode(f, u.win.Canvas().Capture()); err != nil {
		t.Fatal(err)
	}
}

func screenText(v *termView) string {
	v.emMu.Lock()
	defer v.emMu.Unlock()
	return v.em.String()
}

func TestRemoteSession(t *testing.T) {
	home, laptop, ids := newPairForTest(t, "api", "web")
	t.Setenv("SHELL", "/bin/sh")
	link := laptop.remotes.links[0]
	home.selectSession(ids["web"])
	settle()
	home.pump()

	// Made from the laptop, in a folder over there.
	dir := t.TempDir()
	id, err := link.CreateSession("made", dir)
	if err != nil {
		t.Fatal(err)
	}
	home.pump()
	if home.session.ID != ids["web"] || home.viewFor(id) != nil {
		t.Error("creating a session changed the main computer's screen")
	}
	if n := len(home.sidebar.summaries); n != 3 {
		t.Errorf("the main computer's drawer has %d sessions", n)
	}
	laptop.remotes.open = remoteViewID(link, id)
	waitFor(t, "opened", laptop, func() bool { return laptop.session != nil })
	if laptop.session.Name != "made" || len(laptop.tabs) != 1 {
		t.Fatalf("laptop shows %q with %d tabs", laptop.session.Name, len(laptop.tabs))
	}
	waitFor(t, "its terminal", laptop, func() bool { return home.app.TerminalOutput(laptop.tabs[0].State.ID) != nil })
	if home.session.ID != ids["web"] {
		t.Error("opening it changed the main computer's screen")
	}
	there := home.viewFor(id).tabs[0].content.(*terminalPanel).panes[0].view
	here := laptop.tabs[0].content.(*remotePanel).view
	waitFor(t, "a prompt", laptop, func() bool { return strings.TrimSpace(screenText(here)) != "" })

	here.write([]byte("pwd; printf '\\033[6nas''ked'\r"))
	waitFor(t, "output on both", laptop, func() bool {
		return strings.Contains(screenText(here), dir) && strings.Contains(screenText(there), "asked")
	})
	waitFor(t, "the laptop's size", laptop, func() bool {
		here.mu.Lock()
		cols, rows := here.lastCols, here.lastRows
		here.mu.Unlock()
		c, r, mine, _ := home.app.TerminalSize(there.id)
		there.emMu.Lock()
		defer there.emMu.Unlock()
		return c == cols && r == rows && !mine && there.em.Width() == cols && there.em.Height() == rows
	})
	// Typing at home takes control back, and the laptop follows that size.
	there.write([]byte("\x15echo at ho''me\r"))
	_ = home.app.TerminalResize(there.id, 60, 20)
	waitFor(t, "home's size on the laptop", laptop, func() bool {
		here.emMu.Lock()
		defer here.emMu.Unlock()
		return here.em.Width() == 60 && here.em.Height() == 20
	})
	waitFor(t, "home's text", laptop, func() bool { return strings.Contains(screenText(here), "at home") })
	here.render() // larger or smaller than the view: must not fail

	// "+" gives another terminal over there, and selects it.
	laptop.addTab("chat", "", "")
	waitFor(t, "a second tab", laptop, func() bool { return len(laptop.tabs) == 2 && laptop.active == 1 })
	if len(home.viewFor(id).tabs) != 2 {
		t.Error("it isn't on the main computer")
	}

	// Closing it here leaves it running there; opening the session brings it back.
	second := laptop.tabs[1].State.ID
	waitFor(t, "its shell", laptop, func() bool { return home.app.TerminalOutput(second) != nil })
	laptop.closeTab(1)
	laptop.remotes.refresh()
	if len(laptop.tabs) != 1 || laptop.active != 0 {
		t.Errorf("%d tabs, active %d", len(laptop.tabs), laptop.active)
	}
	if home.app.TerminalOutput(second) == nil {
		t.Error("closing the tab on the laptop ended the shell")
	}
	laptop.selectSession(laptop.session.ID)
	if len(laptop.tabs) != 2 {
		t.Error("the tab didn't come back")
	}

	// Kept out by the main computer, and let back in.
	key := home.remotes.server.Connected()[0].Key
	home.remotes.server.Disconnect(key)
	waitFor(t, "refusal", laptop, func() bool { return laptop.tabs[0].content.(*remotePanel).refused })
	home.remotes.server.Allow(key)
	waitFor(t, "its text again", laptop, func() bool {
		link.Retry()
		p := laptop.tabs[0].content.(*remotePanel)
		return !p.refused && strings.Contains(screenText(p.view), "at home")
	})

	// Nothing of it is stored on the laptop, nor does it look like its own.
	laptop.flushSave()
	saved, _ := home.app.ListWindowSessions() // both windows share HOME by now
	for _, s := range saved {
		if strings.HasPrefix(s.ID, remoteIDPrefix) {
			t.Error("the laptop saved a session of the main computer")
		}
	}
	laptop.stopSession(laptop.sessionView)
	if home.app.TerminalOutput(there.id) == nil {
		t.Error("closing the session on the laptop ended it")
	}
	if path := os.Getenv("TIRAMISU_TEST_SHOT"); path != "" {
		saveShot(t, laptop, path)
	}
	home.stopSession(home.viewFor(id))
}

// A tab that was closed on the main computer goes from the laptop too, and one
// that isn't a terminal says so.
func TestRemoteTabsFollow(t *testing.T) {
	home, laptop, ids := newPairForTest(t, "api")
	home.selectSession(ids["api"])
	home.addTab("chat", "", "")
	home.doCloseTab(home.tabs[0])
	settle()
	home.pump()
	link := laptop.remotes.links[0]
	term := ""
	go func() {
		id, _ := link.NewTab(ids["api"], "terminal")
		home.do(func() { term = id })
	}()
	waitFor(t, "a terminal", home, func() bool { return term != "" })
	waitFor(t, "both tabs", laptop, func() bool {
		_, s := laptop.remotes.find(remoteViewID(link, ids["api"]))
		return len(s.Tabs) == 2
	})
	laptop.selectSession(remoteViewID(link, ids["api"]))
	if len(laptop.tabs) != 2 || laptop.tabs[0].content.(*remotePanel).view != nil || laptop.tabs[1].content.(*remotePanel).view == nil {
		t.Fatal("wrong tabs")
	}
	if home.app.TerminalOutput(term) != nil {
		t.Error("a terminal was started before it was shown")
	}
	home.hostedTab(term).State.setStatus(StatusWaiting)
	laptop.app.SaveGlobalConfig(app.GlobalConfig{DisableTermNotify: true})
	waitFor(t, "status", laptop, func() bool { return laptop.tabs[1].State.Status == StatusWaiting })
	home.doCloseTab(home.hostedTab(term))
	waitFor(t, "closed", laptop, func() bool { return len(laptop.tabs) == 1 })
	home.stopSession(home.sessionView)
	if err := home.app.DeleteWindowSession(ids["api"]); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "deleted", laptop, func() bool { return laptop.session == nil })
}

// gridText is what an editor shows.
func gridText(g *grideditor) string {
	var b strings.Builder
	for _, row := range g.cells {
		for _, c := range row {
			b.WriteRune(c.r)
		}
		b.WriteByte('\n')
	}
	return b.String()
}

func gridSize(g *grideditor) (int, int) {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.gridW, g.gridH
}

// An editor opened from the laptop is the main computer's nvim, at the size of
// whoever uses it.
func TestRemoteEditor(t *testing.T) {
	if _, err := exec.LookPath("nvim"); err != nil {
		t.Skip("no nvim")
	}
	home, laptop, _ := newPairForTest(t)
	t.Setenv("SHELL", "/bin/sh")
	t.Setenv("DISPLAY", "") // leave the user's clipboard alone
	t.Setenv("WAYLAND_DISPLAY", "")
	link := laptop.remotes.links[0]
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "a.txt"), []byte("first line\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	id, err := link.CreateSession("code", dir)
	if err != nil {
		t.Fatal(err)
	}
	laptop.remotes.open = remoteViewID(link, id)
	waitFor(t, "opened", laptop, func() bool { return laptop.session != nil })
	laptop.remote.newTab("ide")
	waitFor(t, "an editor", laptop, func() bool { return len(laptop.tabs) == 2 && laptop.active == 1 })
	here := laptop.tabs[1].content.(*remotePanel).body.(*remoteEditor)
	waitFor(t, "connected", laptop, func() bool { return here.currentClient() != nil })
	there := home.hostedTab(laptop.tabs[1].State.ID).content.(*idePanel)

	if err := here.currentClient().OpenFile(filepath.Join(dir, "a.txt"), 1); err != nil {
		t.Fatal(err)
	}
	here.embed.TypedRune('O')
	here.embed.send("from afar<Esc>")
	waitFor(t, "text on both", laptop, func() bool {
		return strings.Contains(gridText(here.embed), "from afar") && strings.Contains(gridText(there.embed), "from afar")
	})
	wide := func(g *grideditor) bool {
		g.mu.Lock()
		cols, rows := g.lastCols, g.lastRows
		g.mu.Unlock()
		w, h := gridSize(g)
		return w == cols && h == rows
	}
	waitFor(t, "the laptop's size", laptop, func() bool { return wide(here.embed) })

	// Copying there arrives on this clipboard, and this one is pasted there.
	here.currentClient().Input("V")
	time.Sleep(100 * time.Millisecond) // sent at once, Ctrl+C would interrupt
	here.embed.TypedShortcut(&fyne.ShortcutCopy{})
	waitFor(t, "clipboard", laptop, func() bool { return fyne.CurrentApp().Clipboard().Content() == "from afar\n" })
	fyne.CurrentApp().Clipboard().SetContent("pasted here")
	here.embed.TypedShortcut(&fyne.ShortcutPaste{})
	waitFor(t, "paste", laptop, func() bool { return strings.Contains(gridText(there.embed), "pasted here") })

	// Keys arrive in the order they were typed, however fast.
	fast := strings.Repeat("abcdefghijklmnopqrstuvwxyz", 4)
	here.embed.TypedKey(&fyne.KeyEvent{Name: fyne.KeyEscape})
	for _, r := range "o" + fast {
		here.embed.TypedRune(r)
	}
	waitFor(t, "keys in order", laptop, func() bool {
		return strings.Contains(strings.ReplaceAll(gridText(there.embed), "\n", ""), fast[:60])
	})

	// Using it at home takes the size back; so does the laptop's leaving.
	there.embed.Resize(fyne.NewSize(500, 300))
	there.embed.send("<Esc>")
	waitFor(t, "home's size", laptop, func() bool { return wide(there.embed) && !wide(here.embed) })
	here.embed.send("<Esc>")
	waitFor(t, "the laptop's size again", laptop, func() bool { return wide(here.embed) && !wide(there.embed) })
	laptop.closeTab(1)
	waitFor(t, "home's size after leaving", laptop, func() bool { return wide(there.embed) })
	if there.currentClient() == nil {
		t.Error("closing the tab on the laptop ended the editor")
	}

	// :q there is no dead end here.
	laptop.selectSession(laptop.session.ID)
	waitFor(t, "back", laptop, func() bool { return len(laptop.tabs) == 2 })
	laptop.setActive(1)
	here = laptop.tabs[1].content.(*remotePanel).body.(*remoteEditor)
	waitFor(t, "connected again", laptop, func() bool { return here.currentClient() != nil })
	old := there.currentClient()
	here.embed.send(":qa!<CR>")
	waitFor(t, "a new nvim", laptop, func() bool {
		c := there.currentClient()
		return c != nil && c != old && here.currentClient() != nil && wide(here.embed)
	})
	laptop.stopSession(laptop.sessionView)
	home.stopSession(home.viewFor(id))
}

// A stage can be watched and used from the laptop.
func TestRemoteStage(t *testing.T) {
	for _, bin := range []string{"Xvfb", "xmessage"} {
		if _, err := exec.LookPath(bin); err != nil {
			t.Skip("no " + bin)
		}
	}
	home, laptop, ids := newPairForTest(t, "app")
	t.Setenv("SHELL", "/bin/sh")
	t.Setenv("DISPLAY", "")
	link := laptop.remotes.links[0]
	home.selectSession(ids["app"])
	settle()
	home.pump()
	owner := home.tabs[0].State.ID
	sock := strings.TrimPrefix(home.app.StageEnv(owner)[0], stage.SockEnv+"=")
	open := func(command string) {
		t.Helper()
		c, err := net.Dial("unix", sock)
		if err != nil {
			t.Fatal(err)
		}
		defer c.Close()
		args, _ := json.Marshal(map[string]string{"command": command})
		_ = json.NewEncoder(c).Encode(stage.Request{Owner: owner, Tool: "stage_open", Args: args, Env: os.Environ(), Dir: t.TempDir()})
		var rep stage.Reply
		if err := json.NewDecoder(c).Decode(&rep); err != nil || rep.Error != "" {
			t.Fatal(err, rep.Error)
		}
	}
	open("xmessage -default okay -center hello")
	t.Cleanup(func() { home.app.StageClose(owner) })
	home.showStageTab(owner)
	waitFor(t, "its tab", laptop, func() bool {
		_, s := laptop.remotes.find(remoteViewID(link, ids["app"]))
		return len(s.Tabs) == 2 && s.Tabs[1].Type == "stage"
	})
	laptop.selectSession(remoteViewID(link, ids["app"]))
	laptop.setActive(1)
	r := laptop.tabs[1].content.(*remotePanel).body.(*remoteStage)
	waitFor(t, "a picture", laptop, func() bool { return r.screen.img.Image != nil && r.shown != nil })
	if b := r.screen.img.Image.Bounds(); b.Dx() != 1280 || b.Dy() != 800 {
		t.Errorf("the picture is %v", b)
	}

	if err := r.src.StageInput("", stage.Input{Kind: stage.InputKey, Keys: "return"}); err != nil {
		t.Fatal(err)
	}
	r.takeOrHandBack()
	waitFor(t, "control", laptop, func() bool { return r.control.Taken && home.app.StageControl(owner).Taken })
	if home.app.Stage(owner) == nil {
		t.Fatal("a key got through before the user took over")
	}
	r.resize(800, 600)
	waitFor(t, "another size", laptop, func() bool {
		img := r.screen.img.Image
		return img != nil && img.Bounds().Dx() == 800 && r.screen.w == 800
	})
	if path := os.Getenv("TIRAMISU_TEST_SHOT"); path != "" {
		saveShot(t, laptop, path)
	}
	r.takeOrHandBack()
	waitFor(t, "handed back", laptop, func() bool { return !r.control.Taken && !home.app.StageControl(owner).Taken && !r.take.Disabled() })

	// Off screen, nothing is sent.
	laptop.setActive(0)
	waitFor(t, "disconnected", laptop, func() bool { r.src.mu.Lock(); defer r.src.mu.Unlock(); return r.src.ch == nil })
	laptop.setActive(1)
	waitFor(t, "connected", laptop, func() bool { r.src.mu.Lock(); defer r.src.mu.Unlock(); return r.src.ch != nil })
	r.takeOrHandBack()
	waitFor(t, "control again", laptop, func() bool { return r.control.Taken })
	r.screen.push(stage.Input{Kind: stage.InputDown, X: 631, Y: 412, Button: "left"}) // okay, which ends the app
	r.screen.push(stage.Input{Kind: stage.InputUp, X: 631, Y: 412})
	waitFor(t, "the click", laptop, func() bool { return !strings.Contains(home.app.Stage(owner).Status(), "is running") })
	r.stop.OnTapped()
	waitFor(t, "the end", laptop, func() bool { return home.app.Stage(owner) == nil && r.shown == nil })
	laptop.stopSession(laptop.sessionView)
	home.stopSession(home.sessionView)
}

// A saved chat that was never used is a terminal; one with a conversation stays.
func TestChatsAreDeprecated(t *testing.T) {
	for want, c := range map[string]app.TabConfig{
		"terminal": {ID: "a"},
		"chat":     {ID: "b", SessionID: "s"},
	} {
		if got := tabFromConfig(c).Type; got != want {
			t.Errorf("%+v is a %s", c, got)
		}
	}
	if got := tabFromConfig(app.TabConfig{ID: "c", Provider: "ollama"}).Type; got != "chat" {
		t.Error("a chat with a history of its own became a " + got)
	}
}
