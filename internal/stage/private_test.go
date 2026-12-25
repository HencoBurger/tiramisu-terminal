//go:build linux

package stage

import (
	"context"
	"strings"
	"testing"
)

func TestPrivateCheck(t *testing.T) {
	for _, c := range []struct {
		site, protocol, host, kind string
		ok                         bool
	}{
		{"", "http:", "localhost:3000", "password", true},
		{"", "http:", "127.0.0.1:80", "password", true},
		{"", "http:", "[::1]:80", "password", true},
		{"", "https:", "localhost.evil.com", "password", false},
		{"", "https:", "example.com", "password", false},
		{"example.com", "https:", "example.com", "password", true},
		{"example.com", "https:", "login.example.com", "password", true},
		{"example.com", "https:", "notexample.com", "password", false},
		{"example.com", "https:", "example.com.evil.com", "password", false},
		{"example.com", "http:", "example.com", "password", false},
		{"http://example.com", "http:", "example.com", "password", true},
		{"example.com:8443", "https:", "example.com:9000", "password", false},
		{"example.com", "https:", "localhost", "password", false},
		{"example.com", "https:", "example.com", "text", false},
		{"example.com", "https:", "example.com", "none", false},
		{"example.com", "", "", "frame", false},
	} {
		p := Private{Site: c.site, Password: true}
		if err := p.check(focusedField{c.protocol, c.host, c.kind}); (err == nil) != c.ok {
			t.Errorf("%+v: %v", c, err)
		}
	}
	if err := (&Private{}).check(focusedField{"http:", "localhost", "text"}); err != nil {
		t.Errorf("a key in a text field: %v", err)
	}
	for in, want := range map[string]string{"": "", "https://A.com/x": "a.com", "a.com:8443": "a.com:8443", "http://a.com": "http://a.com"} {
		if got, err := SecretSite(in); got != want || err != nil {
			t.Errorf("SecretSite(%q) = %q, %v", in, got, err)
		}
	}
}

func TestSecretOnWebPage(t *testing.T) {
	t.Parallel()
	s := openTestWeb(t, Options{URL: testSite(t)})
	w := webTester{t, s}
	secret := func(site string) error {
		return s.Act(context.Background(), []Step{{Action: "type", Text: "Horse7", Private: &Private{Site: site, Password: true}}})
	}
	if err := secret(""); err == nil || !strings.Contains(err.Error(), "no field") {
		t.Errorf("without a field: %v", err)
	}
	w.click(`textbox "Name"`)
	if err := secret(""); err == nil || !strings.Contains(err.Error(), "isn't a password field") {
		t.Errorf("in a text field: %v", err)
	}
	w.click(`password input "Password"`)
	if err := secret("example.com"); err == nil || !strings.Contains(err.Error(), "only for example.com") {
		t.Errorf("on the wrong site: %v", err)
	}
	w.has("elements", w.list(), `textbox "Name"`)
	if list := w.list(); strings.Contains(list, "filled in") || strings.Contains(list, "Horse") {
		t.Errorf("typed all the same:\n%s", list)
	}
	// The page lying about its focus doesn't help.
	var ignored any
	_ = s.cdp.eval(s.ctx, s.front(s.ctx).session, `(Object.defineProperty(document, 'activeElement', {get: () => null}), 1)`, &ignored)
	if err := secret(""); err != nil {
		t.Error(err)
	}
	var n int
	if err := s.cdp.eval(s.ctx, s.front(s.ctx).session, `pw.value === 'Horse7' ? 1 : 0`, &n); err != nil || n != 1 {
		t.Errorf("not typed (%v)", err)
	}
}
