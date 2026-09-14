package ui

import (
	"os"
	"path/filepath"
	"testing"
)

func TestExpandHome(t *testing.T) {
	home, err := os.UserHomeDir()
	if err != nil {
		t.Skip("no home dir")
	}
	cases := map[string]string{
		"":         "",
		"  /tmp  ": "/tmp",
		"~":        home,
		"~/code":   filepath.Join(home, "code"),
		"~code":    "~code", // not a home prefix
		"/x/~/y":   "/x/~/y",
	}
	for in, want := range cases {
		if got := expandHome(in); got != want {
			t.Errorf("expandHome(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestCheckDir(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "f.txt")
	if err := os.WriteFile(file, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}

	if got, err := checkDir(dir + "/"); err != nil || got != dir {
		t.Errorf("checkDir(existing dir) = %q, %v; want %q, nil", got, err, dir)
	}
	if _, err := checkDir(""); err == nil {
		t.Error("checkDir(\"\") should fail")
	}
	if _, err := checkDir(file); err == nil {
		t.Error("checkDir(file) should fail")
	}
	if _, err := checkDir(filepath.Join(dir, "missing")); err == nil {
		t.Error("checkDir(missing) should fail")
	}
}
