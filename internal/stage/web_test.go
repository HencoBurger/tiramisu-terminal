//go:build linux

package stage

import (
	"context"
	"encoding/json"
	"fmt"
	"image"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

const testPage = `<!doctype html><meta name="viewport" content="width=device-width"><title>Shop</title>
<body style="margin:8px;font:16px sans-serif">
<h1>Sign up</h1>
<form onsubmit="event.preventDefault(); send()">
<p><label>Name <input id="name" required></label> <label>Password <input type="password" id="pw"></label></p>
<p><select id="plan" aria-label="Plan"><option>Free<option>Pro</select>
<label><input type="checkbox" id="terms" style="opacity:0;position:absolute"> I agree</label></p>
<p><button id="go">Send</button> <button type="button" disabled>Pay</button>
<button type="button" onclick="document.title = confirm('Really delete?') ? 'deleted' : 'kept'">Delete</button></p>
</form>
<p id="result"></p>
<p><a href="/second" target="_blank">Terms page</a> <a href="/file" download>Invoice</a> <a href="/slow">Slow page</a></p>
<div id="host"></div>
<iframe title="inner" srcdoc="<button>In frame</button>" style="height:50px"></iframe>
<div style="position:relative"><button>Hidden behind</button><div style="position:absolute;inset:0;background:#fff">On top</div></div>
<div style="height:3000px"></div><p>The very end</p>
<script>
host.attachShadow({mode: 'open'}).innerHTML = '<button>In shadow</button>';
console.log('loaded', {items: 2}, [1, 'a']);
async function send() {
  const r = await fetch('/api', {method: 'POST'});
  result.textContent = 'Hello ' + document.getElementById('name').value + ', ' + plan.value + ', ' + terms.checked + ', ' + pw.value.length + ', ' + r.status;
  null.boom;
}
</script>`

func testSite(t *testing.T) string {
	mux := http.NewServeMux()
	page := func(html string) http.HandlerFunc {
		return func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			fmt.Fprint(w, html)
		}
	}
	mux.HandleFunc("/{$}", page(testPage))
	mux.HandleFunc("/login", page(`<title>Login</title><input aria-label="User" autofocus>`))
	mux.HandleFunc("/second", page("<title>Second</title><h1>Terms</h1>"))
	mux.HandleFunc("/slow", func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(1500 * time.Millisecond)
		page("<title>Slow</title><h1>Worth the wait</h1>")(w, r)
	})
	mux.HandleFunc("/slower", func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(cdpTimeout + time.Second)
		page("<title>Slower</title>")(w, r)
	})
	mux.HandleFunc("/api", func(w http.ResponseWriter, _ *http.Request) {
		time.Sleep(800 * time.Millisecond) // longer than the picture must hold still
		w.WriteHeader(http.StatusUnprocessableEntity)
	})
	mux.HandleFunc("/file", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Disposition", `attachment; filename="invoice.txt"`)
		fmt.Fprint(w, "42")
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv.URL
}

func openTestWeb(t *testing.T, o Options) *web {
	t.Helper()
	for _, need := range []string{"Xvfb", "google-chrome"} {
		if _, err := exec.LookPath(need); err != nil {
			t.Skip(need + " not installed")
		}
	}
	s, err := Open(context.Background(), o)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	return s.(*web)
}

// webTester acts on elements by their name in the list.
type webTester struct {
	*testing.T
	s *web
}

func (t webTester) list() string {
	t.Helper()
	list, err := t.s.Elements()
	if err != nil {
		t.Fatal(err)
	}
	return list
}

func (t webTester) at(element string) (x, y int) {
	t.Helper()
	list := t.list()
	m := regexp.MustCompile(regexp.QuoteMeta(element) + ` \((\d+),(\d+)\)`).FindStringSubmatch(list)
	if m == nil {
		t.Fatalf("no %s in\n%s", element, list)
	}
	x, _ = strconv.Atoi(m[1])
	y, _ = strconv.Atoi(m[2])
	return x, y
}

func (t webTester) click(element string) {
	t.Helper()
	x, y := t.at(element)
	t.act(Step{Action: "click", X: x, Y: y})
}

// act returns once the screen has settled, as the tool does.
func (t webTester) act(steps ...Step) *Frame {
	t.Helper()
	if err := t.s.Act(context.Background(), steps); err != nil {
		t.Fatal(err)
	}
	f, settled, err := t.s.Look()
	if err != nil || !settled {
		t.Errorf("look: settled=%v err=%v", settled, err)
	}
	t.save(f)
	return f
}

var webShots atomic.Int32

func (t webTester) save(f *Frame) {
	if dir := os.Getenv("TIRAMISU_TEST_OUT"); dir != "" && f != nil {
		b, _ := f.PNG(image.Rectangle{})
		_ = os.WriteFile(filepath.Join(dir, fmt.Sprintf("web-%02d.png", webShots.Add(1))), b, 0o644)
	}
}

func (t webTester) has(what, text string, want ...string) {
	t.Helper()
	for _, w := range want {
		if !strings.Contains(text, w) {
			t.Errorf("%s: no %q in\n%s", what, w, text)
		}
	}
}

func TestWeb(t *testing.T) {
	t.Parallel()
	site := testSite(t)
	s := openTestWeb(t, Options{URL: site})
	w := webTester{t, s}
	f, _, err := s.Look()
	if err != nil {
		t.Fatal(err)
	}
	w.save(f)
	if c := f.Image().RGBAAt(f.W-20, f.H-1); c.R != 0xff || c.G != 0xff {
		t.Errorf("the page doesn't fill the screen: %v at the bottom", c)
	}
	w.has("status", s.Status(), `Page: "Shop" `+site)
	w.has("logs", s.Logs(50), `[console.log] loaded {items: 2} [1, "a"]`)
	list := w.list()
	w.has("elements", list, `heading "Sign up"`, `textbox "Name"`, `password input "Password"`, `value "Free"`,
		`checkbox "I agree"`, "not checked", `button "In shadow"`, `button "In frame"`, `text "On top"`, "px below")
	if !regexp.MustCompile(`button "Pay" \S+ disabled`).MatchString(list) || !regexp.MustCompile(`button "Hidden behind" \S+ covered`).MatchString(list) {
		t.Errorf("wrong state in\n%s", list)
	}
	if strings.Contains(list, "very end") {
		t.Errorf("listed what is out of view:\n%s", list)
	}

	// A form, with a real dropdown, a request, its failure and a script error.
	w.click(`textbox "Name"`)
	w.act(Step{Action: "type", Text: "Zoë ☃\t"}, Step{Action: "type", Text: "secret"})
	if list := w.list(); strings.Contains(list, "secret") || !strings.Contains(list, "filled in") {
		t.Errorf("password shown or missing:\n%s", list)
	}
	before, _, _ := s.Look()
	x, y := w.at(`select "Plan"`)
	if after := w.act(Step{Action: "click", X: x, Y: y}); after.Same(before) {
		t.Error("the dropdown doesn't show")
	}
	w.act(Step{Action: "key", Keys: "Down"}, Step{Action: "key", Keys: "Return"})
	w.click(`checkbox "I agree"`)
	w.click(`button "Send"`)
	w.has("result", w.list(), "Hello Zoë ☃, Pro, true, 6, 422")
	w.has("logs", s.NewLogs(50), "[network] POST "+site+"/api: 422", "[page error] Uncaught (in promise) TypeError")

	// A dialog.
	w.click(`button "Delete"`)
	w.has("status", s.Status(), `dialog: confirm "Really delete?"`)
	if _, err := s.Elements(); err == nil {
		t.Error("elements listed behind a dialog")
	}
	if err := s.Act(context.Background(), []Step{{Action: "goto", URL: site}}); err == nil {
		t.Error("went elsewhere behind a dialog")
	}
	w.act(Step{Action: "key", Keys: "Return"})
	w.has("status", s.Status(), `"deleted"`)

	// Other pages, tabs and downloads.
	w.click(`link "Invoice"`)
	waitLogs(t, s, "[download] invoice.txt: completed "+s.dir)
	w.click(`link "Terms page"`)
	w.has("status", s.Status(), `Page: "Second"`, `Also open: "deleted"`)
	w.has("elements", w.list(), `heading "Terms"`)
	w.act(Step{Action: "key", Keys: "ctrl+w"})
	w.has("status", s.Status(), `Page: "deleted"`)
	w.click(`link "Slow page"`)
	w.has("elements", w.list(), "Worth the wait")
	w.act(Step{Action: "key", Keys: "alt+Left"})
	w.has("elements", w.list(), `heading "Sign up"`)
	w.act(Step{Action: "scroll", X: 300, Y: 300, DY: 100})
	w.has("elements", w.list(), "The very end", "0 px below")
	w.act(Step{Action: "goto", URL: strings.TrimPrefix(site, "http://") + "/second"})
	w.has("status", s.Status(), `Page: "Second"`)
	if err := s.Act(context.Background(), []Step{{Action: "goto", URL: "http://localhost:1"}}); err == nil || !strings.Contains(err.Error(), "ERR_") {
		t.Errorf("no error from a dead address: %v", err)
	}
	if err := s.Act(context.Background(), []Step{{Action: "goto", URL: "javascript:alert(1)"}}); err == nil {
		t.Error("ran a script address")
	}

	start := time.Now()
	s.Close()
	if d := time.Since(start); d > 4*time.Second {
		t.Errorf("closing took %v", d)
	}
	if out, _ := exec.Command("pgrep", "-af", "--", s.dir).Output(); len(out) > 0 {
		t.Errorf("left running:\n%s", out)
	}
	if _, err := os.Stat(s.dir); err == nil {
		t.Error("left the profile behind")
	}
}

// Keys reach the page without a click on it first.
func TestWebKeyboardFocus(t *testing.T) {
	t.Parallel()
	site := testSite(t)
	s := openTestWeb(t, Options{URL: site + "/login"})
	w := webTester{t, s}
	w.act(Step{Action: "type", Text: "robin"})
	w.has("elements", w.list(), `value "robin"`)
	w.act(Step{Action: "goto", URL: site + "/login"}, Step{Action: "type", Text: "again"})
	w.has("elements", w.list(), `value "again"`)
}

// A phone's width is less than Chrome's windows normally go.
func TestWebPhoneWidth(t *testing.T) {
	t.Parallel()
	site := testSite(t)
	s := openTestWeb(t, Options{URL: site, Width: 390, Height: 844, Dark: true})
	var dark bool
	if err := s.cdp.eval(s.ctx, s.front(s.ctx).session, "matchMedia('(prefers-color-scheme: dark)').matches", &dark); err != nil || !dark {
		t.Errorf("dark = %v, %v", dark, err)
	}
	var size [2]int
	if err := s.cdp.eval(s.ctx, s.front(s.ctx).session, "[innerWidth, innerHeight]", &size); err != nil || size != [2]int{390, 844} {
		t.Errorf("page is %v, want 390x844 (%v)", size, err)
	}
	w := webTester{t, s}
	w.click(`textbox "Name"`)
	w.act(Step{Action: "type", Text: "Al"})
	w.has("elements", w.list(), `value "Al"`)
	w.act(Step{Action: "goto", URL: site + "/slower"})
	w.has("status", s.Status(), `Page: "Slower"`)
}

func TestWebServer(t *testing.T) {
	t.Parallel()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := l.Addr().String()
	o := Options{URL: addr, Env: append(os.Environ(), "STAGE_TEST_APP=serve"), Command: "echo starting; sleep 0.5; exec " + os.Args[0] + " " + addr}
	if _, err := Open(context.Background(), o); err == nil || !strings.Contains(err.Error(), "already answers") {
		t.Fatalf("took someone else's server for its own: %v", err)
	}
	l.Close()
	s := openTestWeb(t, o)
	w := webTester{t, s}
	w.has("status", s.Status(), `Page: "Served"`)
	w.has("logs", s.Logs(50), "starting")
	s.Close()
	if c, err := net.Dial("tcp", addr); err == nil {
		c.Close()
		t.Error("the server is still running")
	}

	o.Command = "echo no such script; exit 3"
	if _, err := Open(context.Background(), o); err == nil || !strings.Contains(err.Error(), "no such script") {
		t.Errorf("a failing server: %v", err)
	}
}

func TestWebURL(t *testing.T) {
	for in, want := range map[string]string{
		"localhost:3000/a?b=c": "http://localhost:3000/a?b=c", "https://x.test": "https://x.test", "file:///tmp/a.html": "file:///tmp/a.html",
		"about:blank": "about:blank", "javascript:alert(1)": "", "chrome://settings": "", "http://": "", " ": "",
	} {
		if got, err := webURL(in); got != want || (err == nil) != (want != "") {
			t.Errorf("webURL(%q) = %q, %v", in, got, err)
		}
	}
	for _, o := range []Options{{URL: "x.test", AVD: "a"}, {URL: "file:///a", Command: "serve"}} {
		if o.normalize() == nil {
			t.Errorf("accepted %+v", o)
		}
	}
	if (Step{Action: "goto", URL: "x.test"}).check(10, 10) == nil {
		t.Error("goto accepted without a browser")
	}
}

func TestLogEvent(t *testing.T) {
	reqs := map[string]webRequest{}
	now := time.Now()
	for _, c := range []struct{ method, params, want string }{
		{"Network.requestWillBeSent", `{"requestId":"1","type":"Fetch","request":{"method":"GET","url":"http://a/b"}}`, ""},
		{"Network.loadingFailed", `{"requestId":"1","errorText":"net::ERR_FAILED","corsErrorStatus":{"corsError":"MissingAllowOriginHeader"}}`,
			"[network] GET http://a/b failed: net::ERR_FAILED, CORS: MissingAllowOriginHeader"},
		{"Log.entryAdded", `{"entry":{"source":"network","level":"error","text":"x"}}`, ""},
		{"Log.entryAdded", `{"entry":{"source":"security","level":"error","text":"Refused","url":"http://a"}}`, "[browser error] Refused http://a"},
	} {
		if got := logEvent(c.method, json.RawMessage(c.params), reqs, now); got != c.want {
			t.Errorf("%s: %q, want %q", c.method, got, c.want)
		}
	}
	if len(reqs) != 0 {
		t.Errorf("still under way: %v", reqs)
	}
	if r := (webRequest{kind: "Fetch", start: now}); !r.awaited(now) || r.awaited(now.Add(time.Minute)) {
		t.Error("a long poll would hold up every look")
	}
}
