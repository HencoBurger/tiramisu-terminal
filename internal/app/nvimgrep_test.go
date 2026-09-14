package app

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/neovim/go-client/nvim"
)

// startGrepNvim boots a real nvim with the bundled plugins loaded in dir.
func startGrepNvim(t *testing.T, id, dir string) *NvimClient {
	t.Helper()
	if _, err := exec.LookPath("nvim"); err != nil {
		t.Skip("nvim not installed")
	}
	t.Setenv("HOME", t.TempDir())
	t.Setenv("XDG_RUNTIME_DIR", t.TempDir())

	a := NewApp()
	a.Bus.Subscribe("terminal:output", func([]any) {})
	root, names, err := a.EnsureEditorPlugins(nil)
	if err != nil {
		t.Fatalf("EnsureEditorPlugins: %v", err)
	}
	sock, err := NvimSocketPath(id)
	if err != nil {
		t.Fatal(err)
	}
	argv := []string{"nvim", "--headless", "--listen", sock, "-n", "-u", "NONE"}
	if err := a.TerminalStartCmd(id, 120, 40, dir, argv, nil); err != nil {
		t.Fatalf("start nvim: %v", err)
	}
	t.Cleanup(func() { a.TerminalStop(id) })

	client, err := DialNvim(sock, func(string, string, bool) {})
	if err != nil {
		t.Fatalf("dial nvim: %v", err)
	}
	t.Cleanup(func() { client.Close() })
	if err := client.EnableEditorPlugins(root, names); err != nil {
		t.Fatalf("EnableEditorPlugins: %v", err)
	}
	return client
}

// GrepProject is the search path used when ripgrep is absent. It must find
// matches and land them in the quickfix list without needing rg — telescope's
// own live_grep hard-fails there, which is the bug this replaces.
func TestGrepProjectFindsMatchesWithoutRipgrep(t *testing.T) {
	dir := t.TempDir()
	write := func(name, body string) {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0644); err != nil {
			t.Fatal(err)
		}
	}
	write("alpha.txt", "nothing to see\n")
	write("beta.txt", "the needle is here\nsecond line\n")
	write("gamma.txt", "NEEDLE upper case\n")

	client := startGrepNvim(t, "greptest", dir)

	res, err := client.GrepProject("needle")
	if err != nil {
		t.Fatalf("GrepProject: %v", err)
	}
	if res != "ok" {
		t.Fatalf("GrepProject = %q, want \"ok\"", res)
	}

	var n int
	if err := client.call(func(v *nvim.Nvim) error {
		return v.ExecLua(`return #vim.fn.getqflist()`, &n)
	}); err != nil {
		t.Fatalf("read quickfix: %v", err)
	}
	// Both files match, and the search is case-insensitive.
	if n < 2 {
		t.Fatalf("quickfix has %d entries, want at least 2 (case-insensitive)", n)
	}

	// The picker should be showing the results.
	deadline := time.Now().Add(10 * time.Second)
	for {
		var ft string
		if err := client.call(func(v *nvim.Nvim) error {
			return v.ExecLua(`
for _, b in ipairs(vim.api.nvim_list_bufs()) do
  if vim.api.nvim_buf_is_valid(b) and vim.bo[b].filetype == 'TelescopePrompt' then
    return 'TelescopePrompt'
  end
end
return ''`, &ft)
		}); err != nil {
			t.Fatalf("query buffers: %v", err)
		}
		if ft == "TelescopePrompt" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("results never opened in the telescope picker")
		}
		time.Sleep(200 * time.Millisecond)
	}
}

// A pattern with no hits reports "empty" rather than opening an empty picker.
func TestGrepProjectReportsNoMatches(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "a.txt"), []byte("hello\n"), 0644); err != nil {
		t.Fatal(err)
	}
	client := startGrepNvim(t, "grepempty", dir)

	res, err := client.GrepProject("zzz-no-such-string-zzz")
	if err != nil {
		t.Fatalf("GrepProject: %v", err)
	}
	if res != "empty" {
		t.Fatalf("GrepProject = %q, want \"empty\"", res)
	}
}

// Shell metacharacters in the pattern must not break out of the grep command.
func TestGrepProjectEscapesPattern(t *testing.T) {
	dir := t.TempDir()
	sentinel := filepath.Join(dir, "pwned")
	if err := os.WriteFile(filepath.Join(dir, "a.txt"), []byte("hello\n"), 0644); err != nil {
		t.Fatal(err)
	}
	client := startGrepNvim(t, "grepescape", dir)

	// No '#' or '%' in the pattern: vim expands those in command arguments and
	// would abort before the shell ever ran, hiding whether we escaped.
	if _, err := client.GrepProject("x; touch " + sentinel); err != nil {
		t.Fatalf("GrepProject: %v", err)
	}
	if _, err := os.Stat(sentinel); err == nil {
		t.Fatal("pattern was interpreted by the shell — command injection")
	}
}

// An empty pattern is a no-op, never a grep for everything.
func TestGrepProjectIgnoresBlankPattern(t *testing.T) {
	c := &NvimClient{}
	if res, err := c.GrepProject("   "); err != nil || res != "empty" {
		t.Fatalf("GrepProject(blank) = %q, %v; want \"empty\", nil", res, err)
	}
}
