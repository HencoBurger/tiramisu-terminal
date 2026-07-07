package ui

import (
	"reflect"
	"testing"
)

func TestAnsiToLines(t *testing.T) {
	cases := []struct {
		name string
		in   string
		want []string
	}{
		{"plain", "hello\nworld\n", []string{"hello", "world"}},
		{"sgr colors", "\x1b[01;32muser\x1b[0m@host\n", []string{"user@host"}},
		{"cursor csi", "a\x1b[2Kb\n", []string{"ab"}},
		{"osc bel", "\x1b]0;window title\x07prompt$\n", []string{"prompt$"}},
		{"osc st", "\x1b]0;title\x1b\\prompt$\n", []string{"prompt$"}},
		{"charset", "\x1b(Bhello\n", []string{"hello"}},
		{"cr overwrite", "loading 10%\rloading 99%\rdone!      \n", []string{"done!"}},
		{"backspace", "abcd\b\bXY\n", []string{"abXY"}},
		{"tab stops", "a\tb\n", []string{"a       b"}},
		{"decset", "\x1b[?1049hvim\x1b[?1049l\n", []string{"vim"}},
		{"truncated escape", "ok\n\x1b[3", []string{"ok"}},
		{"no trailing newline", "partial", []string{"partial"}},
		{"crlf", "a\r\nb\r\n", []string{"a", "b"}},
		{"unicode", "héllo → wörld\n", []string{"héllo → wörld"}},
		{"osc133 marker", "out\x1b]133;D;0\x07$ \n", []string{"out$"}},
	}
	for _, c := range cases {
		got := ansiToLines([]byte(c.in))
		if !reflect.DeepEqual(got, c.want) {
			t.Errorf("%s: got %#v want %#v", c.name, got, c.want)
		}
	}
}
