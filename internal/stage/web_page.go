package stage

import (
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"time"
)

//go:embed elements.js
var elementsJS string

// webURL checks an address for the stage's browser. "localhost:3000" will do.
func webURL(s string) (string, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return "", errors.New("the address is empty")
	}
	if s == "about:blank" {
		return s, nil
	}
	if !strings.Contains(s, "://") {
		s = "http://" + s
	}
	u, err := url.Parse(s)
	if err != nil {
		return "", err
	}
	switch {
	case (u.Scheme == "http" || u.Scheme == "https") && u.Host != "", u.Scheme == "file" && u.Path != "":
		return u.String(), nil
	}
	return "", fmt.Errorf("%q is not an http, https or file address", s)
}

// remoteObject is a JavaScript value as the browser reports it.
type remoteObject struct {
	Type        string          `json:"type"`
	Subtype     string          `json:"subtype"`
	Value       json.RawMessage `json:"value"`
	Special     string          `json:"unserializableValue"`
	Description string          `json:"description"`
	Preview     *struct {
		Overflow   bool `json:"overflow"`
		Properties []struct {
			Name  string `json:"name"`
			Type  string `json:"type"`
			Value string `json:"value"`
		} `json:"properties"`
	} `json:"preview"`
}

func (o remoteObject) String() string {
	var s string
	switch {
	case o.Type == "string" && json.Unmarshal(o.Value, &s) == nil:
		return s
	case o.Special != "":
		return o.Special
	case o.Preview != nil && o.Subtype != "error":
		var parts []string
		for _, p := range o.Preview.Properties {
			v := p.Value
			if p.Type == "string" {
				v = fmt.Sprintf("%q", v)
			}
			if o.Subtype != "array" {
				v = p.Name + ": " + v
			}
			parts = append(parts, v)
		}
		if o.Preview.Overflow {
			parts = append(parts, "…")
		}
		if o.Subtype == "array" {
			return "[" + strings.Join(parts, ", ") + "]"
		}
		return "{" + strings.Join(parts, ", ") + "}"
	case len(o.Value) > 0:
		return string(o.Value)
	case o.Description != "":
		return o.Description
	}
	return o.Type
}

type cdpException struct {
	Text      string        `json:"text"`
	URL       string        `json:"url"`
	Line      int           `json:"lineNumber"`
	Exception *remoteObject `json:"exception"`
}

func (e *cdpException) String() string {
	s := e.Text
	if e.Exception != nil {
		s = strings.TrimSpace(s + " " + e.Exception.String())
	}
	// A stack trace already says where.
	if e.URL != "" && !strings.Contains(s, e.URL) {
		s += fmt.Sprintf(" (%s:%d)", e.URL, e.Line+1)
	}
	return s
}

// webRequest is a request a page has under way.
type webRequest struct {
	method, url, kind string
	start             time.Time
}

// awaited reports whether a page is likely to change once the request is done.
// One that takes long may be meant to stay open.
func (r webRequest) awaited(now time.Time) bool {
	switch r.kind {
	case "Document":
		return true
	case "Stylesheet", "Script", "XHR", "Fetch", "Image", "Font":
		return now.Sub(r.start) < 3*time.Second
	}
	return false
}

// clip shortens a text to about n bytes.
func clip(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return strings.ToValidUTF8(s[:n], "") + "…"
}

// logEvent describes what a page did as a line for the log, or "" if it isn't
// worth one. Requests are kept in reqs while they are under way.
func logEvent(method string, params json.RawMessage, reqs map[string]webRequest, now time.Time) string {
	var p struct {
		Type string         `json:"type"`
		Args []remoteObject `json:"args"`

		Exception *cdpException `json:"exceptionDetails"`

		Entry struct {
			Source string `json:"source"`
			Level  string `json:"level"`
			Text   string `json:"text"`
			URL    string `json:"url"`
		} `json:"entry"`

		RequestID string `json:"requestId"`
		Request   struct {
			Method string `json:"method"`
			URL    string `json:"url"`
		} `json:"request"`
		Response struct {
			Status int `json:"status"`
		} `json:"response"`
		ErrorText string `json:"errorText"`
		Canceled  bool   `json:"canceled"`
		Blocked   string `json:"blockedReason"`
		CORS      *struct {
			Error string `json:"corsError"`
		} `json:"corsErrorStatus"`
	}
	if json.Unmarshal(params, &p) != nil {
		return ""
	}
	switch method {
	case "Runtime.consoleAPICalled":
		switch p.Type {
		case "endGroup", "clear", "profile", "profileEnd":
			return ""
		}
		var parts []string
		for _, a := range p.Args {
			parts = append(parts, a.String())
		}
		return clip(fmt.Sprintf("[console.%s] %s", p.Type, strings.Join(parts, " ")), 2000)
	case "Runtime.exceptionThrown":
		if p.Exception != nil {
			return clip("[page error] "+p.Exception.String(), 2000)
		}
	case "Log.entryAdded":
		// Failed requests are reported below, with more detail.
		if p.Entry.Source != "network" && (p.Entry.Level == "error" || p.Entry.Level == "warning") {
			return clip(strings.TrimSpace(fmt.Sprintf("[browser %s] %s %s", p.Entry.Level, p.Entry.Text, p.Entry.URL)), 2000)
		}
	case "Network.requestWillBeSent":
		reqs[p.RequestID] = webRequest{p.Request.Method, p.Request.URL, p.Type, now}
	case "Network.responseReceived":
		r, ok := reqs[p.RequestID]
		if ok && p.Response.Status >= 400 {
			return fmt.Sprintf("[network] %s %s: %d", r.method, clip(r.url, 300), p.Response.Status)
		}
	case "Network.loadingFinished":
		delete(reqs, p.RequestID)
	case "Network.loadingFailed":
		r, ok := reqs[p.RequestID]
		delete(reqs, p.RequestID)
		if !ok || p.Canceled || p.ErrorText == "net::ERR_ABORTED" {
			return ""
		}
		why := p.ErrorText
		if p.CORS != nil {
			why += ", CORS: " + p.CORS.Error
		} else if p.Blocked != "" {
			why += ", blocked: " + p.Blocked
		}
		return fmt.Sprintf("[network] %s %s failed: %s", r.method, clip(r.url, 300), why)
	}
	return ""
}
