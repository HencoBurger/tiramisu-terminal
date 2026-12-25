package stage

import (
	"errors"
	"fmt"
	"net"
	"net/url"
	"strings"
)

// Private marks a step's text as one that must not end up just anywhere. Only
// a web page can be checked; elsewhere the text is typed as it is.
type Private struct {
	// Site is the host the page must be from, over https unless it starts with
	// http://. "" is this computer.
	Site     string
	Password bool // only for a password field
}

// SecretSite turns an address the user gave into the host for Private.
func SecretSite(s string) (string, error) {
	s = strings.ToLower(strings.TrimSpace(s))
	if s == "" {
		return "", nil
	}
	if !strings.Contains(s, "://") {
		s = "https://" + s
	}
	u, err := url.Parse(s)
	if err != nil || u.Hostname() == "" || strings.ContainsAny(u.Host, " *,") {
		return "", errors.New("give the website as an address, such as staging.example.com")
	}
	if u.Scheme == "http" {
		return "http://" + u.Host, nil
	}
	return u.Host, nil
}

// focusedField is what a page has the keyboard in.
type focusedField struct {
	Protocol, Host string
	Kind           string // password, text, frame (from another site) or none
}

func (p *Private) check(f focusedField) error {
	switch f.Kind {
	case "none":
		return errors.New("no field has the focus: click the field first")
	case "frame":
		return errors.New("the field is in a frame from another site, where secrets aren't typed; ask the user with stage_ask_user")
	}
	host, port := f.Host, ""
	if h, p, err := net.SplitHostPort(f.Host); err == nil {
		host, port = h, p
	}
	host = strings.Trim(strings.ToLower(host), "[]")
	ip := net.ParseIP(host)
	local := host == "localhost" || strings.HasSuffix(host, ".localhost") || ip != nil && ip.IsLoopback()
	if p.Site == "" {
		if !local && f.Protocol != "file:" {
			return fmt.Errorf("this secret is only for pages on this computer, and the page is from %s. The user can set its website in the session's secrets", f.Host)
		}
	} else {
		site, plain := strings.CutPrefix(p.Site, "http://")
		want, wantPort := site, ""
		if h, p, err := net.SplitHostPort(site); err == nil {
			want, wantPort = h, p
		}
		want = strings.Trim(want, "[]")
		if host != want && !strings.HasSuffix(host, "."+want) || wantPort != "" && wantPort != port {
			return fmt.Errorf("this secret is only for %s, and the page is from %s", p.Site, f.Host)
		}
		if f.Protocol != "https:" && !local && !plain {
			return errors.New("the page isn't encrypted (https), so the secret wasn't typed; the user can allow that by saving its website with http:// in front")
		}
	}
	if p.Password && f.Kind != "password" {
		return errors.New("this is a password, and the field with the focus isn't a password field: click that first")
	}
	return nil
}

// focusedFieldJS finds the field that has the keyboard.
const focusedFieldJS = `(() => {
  let doc = document, el = doc.activeElement;
  for (;;) {
    if (el && el.shadowRoot && el.shadowRoot.activeElement) { el = el.shadowRoot.activeElement; continue; }
    if (el && (el.localName === 'iframe' || el.localName === 'frame')) {
      const inner = el.contentDocument;
      if (!inner) return {Protocol: '', Host: '', Kind: 'frame'};
      doc = inner; el = doc.activeElement; continue;
    }
    break;
  }
  // A frame without an address of its own belongs to the page around it.
  let win = doc.defaultView;
  while (win.location.protocol === 'about:' && win !== win.parent) win = win.parent;
  let kind = 'none';
  if (el && el.localName === 'input') kind = el.type === 'password' ? 'password' : 'text';
  else if (el && (el.localName === 'textarea' || el.isContentEditable)) kind = 'text';
  return {Protocol: win.location.protocol, Host: win.location.host, Kind: kind};
})()`
