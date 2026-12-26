package stage

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"
)

const (
	navigateMax = 30 * time.Second // for a server to answer
	loadMax     = 10 * time.Second // for the page to load after that
)

// web is a stage with a browser on it: a real Chrome window filling a virtual
// display, so that menus, dialogs and file pickers show as they do for a user.
// DevTools adds what a screen can't tell. The profile is new and thrown away.
type web struct {
	*desktop
	url       string
	theme     string
	cdp       *cdp
	chromeLog logBuffer // kept apart: it is mostly noise

	mu    sync.Mutex
	pages []*webPage // and frames and workers, oldest first
	saved map[string]string
}

// webPage is something that DevTools is attached to.
type webPage struct {
	session, target  string
	kind, title, url string
	dialog           string // the alert or question it is showing
	reqs             map[string]webRequest
}

var browsers = []string{"google-chrome-stable", "google-chrome", "chromium", "chromium-browser", "microsoft-edge", "brave-browser"}

func openWeb(ctx context.Context, o Options) (*web, error) {
	var browser string
	for _, name := range browsers {
		if p, err := exec.LookPath(name); err == nil {
			browser = p
			break
		}
	}
	if browser == "" {
		return nil, errors.New("Chrome is not installed (Chromium, Edge and Brave work too)")
	}
	if o.Command != "" {
		// Its own server would fail to start or move to another port, and the
		// stage would show whatever this is.
		if c, err := net.DialTimeout("tcp", hostPort(o.URL), time.Second); err == nil {
			c.Close()
			return nil, fmt.Errorf("something already answers at %s: leave out command to test that, or use another port", o.URL)
		}
	}
	d, err := newDesktop(o)
	if err != nil {
		return nil, err
	}
	s := &web{desktop: d, url: o.URL, theme: "light", saved: map[string]string{}}
	if o.Dark {
		s.theme = "dark"
	}
	stop := context.AfterFunc(ctx, d.cancel) // giving up on the open closes the stage
	if err := s.start(o, browser); err != nil {
		stop()
		s.Close()
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, err
	}
	if !stop() {
		s.Close()
		return nil, ctx.Err()
	}
	return s, nil
}

func (s *web) start(o Options, browser string) error {
	ctx, cancel := context.WithTimeout(s.ctx, o.Timeout)
	defer cancel()
	if err := s.startDisplay(o); err != nil {
		return err
	}
	if o.Command != "" {
		cmd := exec.Command("/bin/sh", "-c", o.Command)
		cmd.Dir = o.WorkDir
		// Development servers like to open the page in the user's browser.
		cmd.Env = append(without(stageEnv(o.Env, s.display, s.auth), "BROWSER"), "BROWSER=none")
		var err error
		if s.service, err = startProc(cmd, s.dir+"/server", &s.logs, true); err != nil {
			return fmt.Errorf("start the command: %w", err)
		}
		if o.OnProcess != nil {
			o.OnProcess(s.service.pid())
		}
		if err := s.awaitServer(ctx); err != nil {
			return fmt.Errorf("%w\n%s", err, s.logs.tail(30))
		}
	}
	if err := s.startBrowser(o, browser); err != nil {
		return err
	}
	if err := s.connect(ctx); err != nil {
		return fmt.Errorf("the browser did not start: %w\n%s", err, s.chromeLog.tail(10))
	}
	s.awaitWindow(ctx, 10*time.Second)
	// If this fails, the browser says so on the screen, and the log has it too.
	_ = s.navigate(ctx, s.url)
	return nil
}

func hostPort(addr string) string {
	u, err := url.Parse(addr)
	if err != nil {
		return ""
	}
	port := u.Port()
	if port == "" {
		port = "80"
		if u.Scheme == "https" {
			port = "443"
		}
	}
	return net.JoinHostPort(u.Hostname(), port)
}

// awaitServer waits until the address gives any answer at all.
func (s *web) awaitServer(ctx context.Context) error {
	client := &http.Client{
		Timeout: navigateMax,
		// Only to see whether it is up: the browser does check certificates.
		Transport:     &http.Transport{TLSClientConfig: &tls.Config{InsecureSkipVerify: true}, DisableKeepAlives: true},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	for {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, s.url, nil)
		if err != nil {
			return err
		}
		if res, err := client.Do(req); err == nil {
			res.Body.Close()
			return nil
		}
		// One that ended well may have left the server running behind it.
		if s.service.exited() && !s.service.cmd.ProcessState.Success() {
			return fmt.Errorf("the command failed (%s) before %s answered", s.service.ending(), s.url)
		}
		if !sleep(ctx, 150*time.Millisecond) {
			return fmt.Errorf("nothing answered at %s in time; is that the address the command serves?", s.url)
		}
	}
}

// Without these, bubbles offering to save things cover the page.
const webPreferences = `{"credentials_enable_service":false,"profile":{"password_manager_enabled":false,"password_manager_leak_detection":false},"autofill":{"profile_enabled":false,"credit_card_enabled":false}}`

func (s *web) startBrowser(o Options, browser string) error {
	profile := filepath.Join(s.dir, "profile")
	if err := os.MkdirAll(filepath.Join(profile, "Default"), 0o700); err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(profile, "Default", "Preferences"), []byte(webPreferences), 0o600); err != nil {
		return err
	}
	args := []string{
		browser, "--remote-debugging-pipe", "--user-data-dir=" + profile,
		"--kiosk", "--window-position=0,0", fmt.Sprintf("--window-size=%d,%d", s.w, s.h), "--force-device-scale-factor=1",
		"--no-first-run", "--no-default-browser-check", "--password-store=basic", "--ozone-platform=x11",
		"--disable-sync", "--disable-background-networking", "--disable-component-update", "--disable-default-apps",
		"--disable-extensions", "--disable-breakpad", "--disable-search-engine-choice-screen",
		"--disable-features=Translate,MediaRouter,DialMediaRouteProvider",
		"--disk-cache-size=100000000", // the profile is likely to be in memory
		"--enable-unsafe-swiftshader", // WebGL without a graphics card
		"about:blank",
	}
	for i, a := range args {
		args[i] = shellQuote(a)
	}
	inR, inW, err := os.Pipe()
	if err != nil {
		return err
	}
	outR, outW, err := os.Pipe()
	if err != nil {
		inR.Close()
		inW.Close()
		return err
	}
	app := o
	app.Command = "exec " + strings.Join(args, " ")
	err = s.startApp(app, &s.chromeLog, inR, outW)
	inR.Close()
	outW.Close()
	s.cdp = newCDP(outR, inW, s.event)
	if err != nil {
		s.cdp.close()
		return err
	}
	go func() {
		<-s.app.done
		s.cdp.close()
	}()
	return nil
}

func (s *web) connect(ctx context.Context) error {
	if err := s.cdp.call(ctx, "", "Target.setDiscoverTargets", object{"discover": true}, nil); err != nil {
		return err
	}
	downloads := filepath.Join(s.dir, "downloads") // not among the user's own
	s.cdp.send("", "Browser.setDownloadBehavior", object{"behavior": "allow", "downloadPath": downloads, "eventsEnabled": true})
	if err := s.cdp.call(ctx, "", "Target.setAutoAttach", autoAttach, nil); err != nil {
		return err
	}
	for s.front(ctx) == nil {
		if !sleep(ctx, 20*time.Millisecond) {
			return errors.New("it opened no page")
		}
	}
	return nil
}

// New pages wait to be told to go on, so that nothing they do is missed.
var autoAttach = object{"autoAttach": true, "waitForDebuggerOnStart": true, "flatten": true}

// event handles what the browser reports.
func (s *web) event(session, method string, params json.RawMessage) {
	var p struct {
		SessionID string `json:"sessionId"`
		Target    struct {
			ID    string `json:"targetId"`
			Type  string `json:"type"`
			Title string `json:"title"`
			URL   string `json:"url"`
		} `json:"targetInfo"`
		Type    string `json:"type"`
		Message string `json:"message"`
		GUID    string `json:"guid"`
		File    string `json:"suggestedFilename"`
		State   string `json:"state"`
		Path    string `json:"filePath"`
	}
	if json.Unmarshal(params, &p) != nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	line := ""
	switch method {
	case "Target.attachedToTarget":
		switch p.Target.Type {
		case "page", "iframe", "worker", "service_worker", "shared_worker":
			s.pages = append(s.pages, &webPage{
				session: p.SessionID, target: p.Target.ID, kind: p.Target.Type,
				title: p.Target.Title, url: p.Target.URL, reqs: map[string]webRequest{},
			})
			s.cdp.send(p.SessionID, "Target.setAutoAttach", autoAttach)
			for _, domain := range []string{"Page", "Runtime", "Log", "Network"} {
				s.cdp.send(p.SessionID, domain+".enable", nil)
			}
			// Else it is the desktop's theme, which arrives only after a while.
			s.cdp.send(p.SessionID, "Emulation.setEmulatedMedia", object{
				"features": []object{{"name": "prefers-color-scheme", "value": s.theme}}})
		}
		s.cdp.send(p.SessionID, "Runtime.runIfWaitingForDebugger", nil)
	case "Target.detachedFromTarget":
		s.pages = slices.DeleteFunc(s.pages, func(g *webPage) bool { return g.session == p.SessionID })
	case "Target.targetInfoChanged":
		for _, g := range s.pages {
			if g.target == p.Target.ID {
				g.title, g.url = p.Target.Title, p.Target.URL
			}
		}
	case "Browser.downloadWillBegin":
		s.saved[p.GUID] = p.File
	case "Browser.downloadProgress":
		if name, ok := s.saved[p.GUID]; ok && p.State != "inProgress" {
			delete(s.saved, p.GUID)
			line = fmt.Sprintf("[download] %s: %s %s", name, p.State, p.Path)
		}
	default:
		for _, g := range s.pages {
			if g.session != session {
				continue
			}
			switch method {
			case "Page.javascriptDialogOpening":
				g.dialog = fmt.Sprintf("%s %q", p.Type, clip(p.Message, 500))
			case "Page.javascriptDialogClosed":
				g.dialog = ""
			case "Inspector.targetCrashed":
				line = "[page crashed] " + g.url
			default:
				line = logEvent(method, params, g.reqs, time.Now())
			}
		}
	}
	if line != "" {
		fmt.Fprintln(&s.logs, line)
	}
}

// openPages returns copies of the open pages, the one in front first.
func (s *web) openPages(ctx context.Context) []webPage {
	s.mu.Lock()
	var pages []webPage
	for _, g := range slices.Backward(s.pages) {
		if g.kind == "page" {
			pages = append(pages, *g)
		}
	}
	s.mu.Unlock()
	rank := map[string]int{}
	for i := range pages {
		g := &pages[i]
		if g.dialog != "" {
			rank[g.session] = 3 // and it can't be asked
			continue
		}
		// The browser is late in reporting titles, so the page is asked.
		var now struct {
			Rank       int
			Title, URL string
		}
		ctx, cancel := context.WithTimeout(ctx, time.Second)
		err := s.cdp.eval(ctx, g.session, `({Title: document.title, URL: location.href,
			Rank: document.hasFocus() ? 2 : document.visibilityState === 'visible' ? 1 : 0})`, &now)
		cancel()
		if err == nil {
			rank[g.session], g.title, g.url = now.Rank, now.Title, now.URL
		}
	}
	slices.SortStableFunc(pages, func(a, b webPage) int { return rank[b.session] - rank[a.session] })
	return pages
}

// front returns the page the user would say is open, or nil.
func (s *web) front(ctx context.Context) *webPage {
	if pages := s.openPages(ctx); len(pages) > 0 {
		return &pages[0]
	}
	return nil
}

func (s *web) dialog() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, g := range s.pages {
		if g.dialog != "" {
			return g.dialog
		}
	}
	return ""
}

// busy reports whether something is loading that is likely to change the page.
func (s *web) busy() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := time.Now()
	for _, g := range s.pages {
		for _, r := range g.reqs {
			if r.awaited(now) {
				return true
			}
		}
	}
	return false
}

// navigate opens an address in the front page and waits for it to load.
func (s *web) navigate(ctx context.Context, addr string) error {
	page := s.front(ctx)
	if page == nil {
		return errors.New("no page is open")
	}
	// A new browser has the keyboard in its address bar, which is out of sight.
	_ = s.cdp.call(ctx, page.session, "Page.bringToFront", nil, nil)
	// Going elsewhere would answer it unseen.
	if d := s.dialog(); d != "" {
		return fmt.Errorf("the page is showing a dialog, answer that first: %s", d)
	}
	// A dialog, such as "leave this page?", holds everything up until it is
	// answered, which takes another step.
	ctx, cancel := context.WithTimeout(ctx, navigateMax)
	defer cancel()
	go func() {
		for sleep(ctx, 100*time.Millisecond) {
			if s.dialog() != "" {
				cancel()
			}
		}
	}()
	var res struct {
		Error string `json:"errorText"`
	}
	err := s.cdp.call(ctx, page.session, "Page.navigate", object{"url": addr}, &res)
	if d := s.dialog(); d != "" {
		return fmt.Errorf("the page is showing a dialog: %s", d)
	}
	if err != nil {
		return err
	}
	if res.Error != "" && res.Error != "net::ERR_ABORTED" { // that is a download
		return fmt.Errorf("%s did not open: %s", addr, res.Error)
	}
	for deadline := time.Now().Add(loadMax); time.Now().Before(deadline); {
		var state string
		if err := s.cdp.eval(ctx, page.session, "document.readyState", &state); err == nil && state == "complete" {
			break
		}
		if !sleep(ctx, 50*time.Millisecond) {
			break
		}
	}
	return nil
}

func (s *web) Title() string {
	if s.command != "" {
		return s.url + "  ·  " + s.command
	}
	return s.url
}

// Look also waits for what the page is loading: until that arrives, the picture
// may well hold still.
func (s *web) Look() (*Frame, bool, error) {
	if s.Closed() {
		return nil, false, ErrClosed
	}
	for deadline := time.Now().Add(settleMax); ; {
		f, settled, err := settleFrames(s.ctx, settleQuiet, max(time.Until(deadline), settleQuiet), s.screen.capture)
		if err != nil || !settled || !s.busy() {
			return f, settled, err
		}
		for s.busy() {
			if time.Now().After(deadline) {
				return f, false, nil
			}
			if !sleep(s.ctx, 50*time.Millisecond) {
				return nil, false, ErrClosed
			}
		}
	}
}

func (s *web) Elements() (string, error) {
	if s.Closed() {
		return "", ErrClosed
	}
	if d := s.dialog(); d != "" {
		return "", fmt.Errorf("the page is showing a dialog, answer that first: %s", d)
	}
	page := s.front(s.ctx)
	if page == nil {
		return "", errors.New("no page is open")
	}
	var list string
	if err := s.cdp.eval(s.ctx, page.session, elementsJS, &list); err != nil {
		return "", fmt.Errorf("the elements could not be listed: %w", err)
	}
	return "Elements, with their centre:\n" + list, nil
}

func (s *web) Act(ctx context.Context, steps []Step) error {
	s.actMu.Lock()
	defer s.actMu.Unlock()
	ctx, end := turn(s.ctx, ctx)
	defer end()
	sized := s.checker()
	check := func(st Step) error {
		if st.Action == "goto" {
			_, err := webURL(st.URL)
			return err
		}
		return sized(st)
	}
	return runSteps(ctx, steps, check, func(st Step) error {
		if st.Action == "goto" {
			addr, _ := webURL(st.URL)
			return s.navigate(ctx, addr)
		}
		if st.Action == "resize" {
			return s.resize(st.Width, st.Height)
		}
		if st.Private != nil {
			if err := s.checkPrivate(ctx, st.Private); err != nil {
				return err
			}
		}
		return s.screen.do(st, ctx.Done())
	})
}

// checkPrivate makes sure that a secret goes where it belongs. It asks in a
// world of its own, where the page's scripts can't meddle with the answer.
func (s *web) checkPrivate(ctx context.Context, p *Private) error {
	if d := s.dialog(); d != "" {
		return errors.New("the page is showing a dialog, answer that first")
	}
	page := s.front(ctx)
	if page == nil {
		return errors.New("no page is open")
	}
	var tree struct {
		Tree struct {
			Frame struct {
				ID string `json:"id"`
			} `json:"frame"`
		} `json:"frameTree"`
	}
	var world struct {
		ID int `json:"executionContextId"`
	}
	var res struct {
		Result struct {
			Value focusedField `json:"value"`
		} `json:"result"`
		Exception *cdpException `json:"exceptionDetails"`
	}
	err := s.cdp.call(ctx, page.session, "Page.getFrameTree", nil, &tree)
	if err == nil {
		err = s.cdp.call(ctx, page.session, "Page.createIsolatedWorld", object{"frameId": tree.Tree.Frame.ID}, &world)
	}
	if err == nil {
		err = s.cdp.call(ctx, page.session, "Runtime.evaluate",
			object{"expression": focusedFieldJS, "contextId": world.ID, "returnByValue": true}, &res)
	}
	if err == nil && res.Exception != nil {
		err = errors.New(res.Exception.String())
	}
	if err != nil {
		return fmt.Errorf("the page couldn't be checked, so the secret wasn't typed: %w", err)
	}
	return p.check(res.Result.Value)
}

func (s *web) Status() string {
	if s.Closed() {
		return "The stage is closed."
	}
	var b strings.Builder
	if s.service != nil && s.service.exited() && !s.service.cmd.ProcessState.Success() {
		fmt.Fprintf(&b, "The server command has ended (%s).\n", s.service.ending())
	}
	if s.app.exited() {
		b.WriteString("The browser has closed; open the stage again.")
		return b.String()
	}
	pages := s.openPages(s.ctx)
	if len(pages) == 0 {
		b.WriteString("No page is open.")
		return b.String()
	}
	for i, g := range pages {
		label := "Page"
		if i > 0 {
			label = "\nAlso open"
		}
		fmt.Fprintf(&b, "%s: %q %s", label, clip(g.title, 200), clip(g.url, 500))
	}
	if d := s.dialog(); d != "" {
		fmt.Fprintf(&b, "\nThe page is showing a dialog: %s", d)
	}
	return b.String()
}
