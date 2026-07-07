package ui

import (
	"encoding/base64"
	"io"
	"strings"
	"testing"

	"tiramisu/internal/app"
)

// TestScrollbackRoundTrip exercises the new best-effort scrollback path: the
// capture ring accumulates PTY output, onClose persists it to the same .ansi
// file the Wails app used, and it can be loaded back.
func TestScrollbackRoundTrip(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	a := app.NewApp()
	u := &UI{app: a}

	st := &TabState{ID: "tab-scrollback-test", Type: "terminal"}
	p := &terminalPanel{ui: u, tab: st}
	p.bridge = &ptyBridge{ui: u, id: st.ID, captureRing: true}
	p.bridge.pipeR, p.bridge.pipeW = io.Pipe()
	go io.Copy(io.Discard, p.bridge.pipeR) // drain so writes never block

	p.bridge.capture([]byte("line one\r\n"))
	p.bridge.capture([]byte("line two\r\n"))
	p.onClose()

	b64, err := a.TerminalLoadScrollback(st.ID)
	if err != nil {
		t.Fatalf("load scrollback: %v", err)
	}
	data, _ := base64.StdEncoding.DecodeString(b64)
	if got := string(data); !strings.Contains(got, "line one") || !strings.Contains(got, "line two") {
		t.Fatalf("scrollback missing content: %q", got)
	}
}

// TestScrollbackRingTrim verifies the ring keeps only the newest maxRingBytes.
func TestScrollbackRingTrim(t *testing.T) {
	b := &ptyBridge{captureRing: true}
	b.capture([]byte(strings.Repeat("A", maxRingBytes)))
	b.capture([]byte(strings.Repeat("B", 1000)))
	if len(b.ring) != maxRingBytes {
		t.Fatalf("ring len = %d, want %d", len(b.ring), maxRingBytes)
	}
	if got := string(b.ring[len(b.ring)-1000:]); got != strings.Repeat("B", 1000) {
		t.Fatalf("ring did not keep newest bytes")
	}
}
