//go:build linux

package ui

import (
	"maps"
	"os/exec"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/driver/desktop"

	"tiramisu/internal/app"
)

// typist types into a real bash.
type typist struct {
	*testing.T
	v   *termView
	mu  sync.Mutex
	got map[string]time.Time
}

func newTypist(t *testing.T) *typist {
	t.Helper()
	t.Parallel()
	if _, err := exec.LookPath("bash"); err != nil {
		t.Skip("bash not installed")
	}
	a := app.NewApp()
	u := &UI{app: a}
	v, err := newTermView(u, "typed")
	if err != nil {
		t.Fatal(err)
	}
	p := &typist{T: t, v: v, got: map[string]time.Time{}}
	v.onEntered = func(s string, at time.Time) {
		p.mu.Lock()
		defer p.mu.Unlock()
		if s != "" {
			p.got[s] = at
		}
	}
	v.hidesInput = func() bool { return a.TerminalHidesInput("typed") }
	// Without the renderer: it wants a window.
	v.renderScheduled = true
	v.start(func(cols, rows int) {
		if err := a.TerminalStartCmd("typed", cols, rows, t.TempDir(), []string{"bash", "--norc", "--noprofile"}, []string{"PS1=me:~$ ", "HISTFILE="}); err != nil {
			t.Error(err)
		}
	})
	t.Cleanup(v.close)
	p.wait("me:~$")
	return p
}

func (p *typist) screen() string {
	p.v.emMu.Lock()
	defer p.v.emMu.Unlock()
	var b strings.Builder
	for y := range p.v.em.Height() {
		b.WriteString(strings.TrimRight(p.v.rawRow(y, 0, p.v.em.Width()), " ") + "\n")
	}
	return strings.TrimRight(b.String(), "\n ")
}

// wait waits for the screen to end in a text.
func (p *typist) wait(end string) {
	p.Helper()
	for range 250 {
		if strings.HasSuffix(p.screen(), end) {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	p.Fatalf("no %q at the end of:\n%s", end, p.screen())
}

func (p *typist) text(s string) {
	for _, r := range s {
		p.v.TypedRune(r)
	}
}

func (p *typist) key(names ...fyne.KeyName) {
	for _, n := range names {
		p.v.TypedKey(&fyne.KeyEvent{Name: n})
	}
}

func (p *typist) expect(want ...string) {
	p.Helper()
	time.Sleep(typedEcho + 200*time.Millisecond)
	p.mu.Lock()
	defer p.mu.Unlock()
	got := slices.SortedFunc(maps.Keys(p.got), func(a, b string) int { return p.got[a].Compare(p.got[b]) })
	if !slices.Equal(got, want) {
		p.Fatalf("got %q, want %q; screen:\n%s", got, want, p.screen())
	}
	clear(p.got)
}

const (
	enterKey = fyne.KeyReturn
	backKey  = fyne.KeyBackspace
)

func TestEnteredInShell(t *testing.T) {
	p := newTypist(t)
	p.text("echo onne")
	p.key(backKey, backKey)
	p.text("e")
	p.key(enterKey) // at once, before it is on the screen
	p.expect("echo one")
	p.wait("one\nme:~$")

	// From the shell's history, and edited in the middle.
	p.key(fyne.KeyUp)
	p.wait("echo one")
	p.key(fyne.KeyLeft, fyne.KeyLeft, fyne.KeyLeft)
	p.text("x")
	p.wait("echo xone")
	p.key(enterKey)
	p.expect("echo xone")
	p.wait("xone\nme:~$")

	// Completed by Tab.
	p.text("echo $BASH_VERSIN")
	p.key(fyne.KeyTab)
	p.wait("BASH_VERSINFO")
	p.key(enterKey)
	p.expect("echo $BASH_VERSINFO")
	p.wait("me:~$")

	// Nothing, and a line that was dropped.
	p.key(enterKey)
	p.text("oops")
	p.wait("oops")
	p.v.write([]byte{3})
	p.wait("^C\nme:~$")
	p.expect()

	// Longer than the screen is wide, with a blank at the edge.
	long := "echo " + strings.Repeat("a", 68) + " " + strings.Repeat("b", 100)
	p.text(long)
	p.wait("bbbb")
	time.Sleep(100 * time.Millisecond)
	p.key(fyne.KeyHome, fyne.KeyEnd)
	time.Sleep(100 * time.Millisecond)
	p.key(enterKey)
	p.expect(long)
	p.wait("me:~$")

	// Found with Ctrl+R.
	p.v.write([]byte{0x12})
	p.text("xo")
	p.wait("': echo xone")
	p.key(enterKey)
	p.expect("echo xone")
}

func TestEnteredHidden(t *testing.T) {
	p := newTypist(t)
	p.text("read -s -p 'Password: ' x")
	p.key(enterKey)
	p.expect("read -s -p 'Password: ' x")
	p.wait("Password:")
	p.text("secret1")
	p.key(enterKey)
	p.wait("me:~$")
	p.expect()

	// As over ssh: this side of the terminal just doesn't show it.
	p.text("(stty raw -echo; echo -n 'Remote password: '; head -c 7 >/dev/null; stty sane; echo)")
	p.wait("echo)")
	p.key(enterKey)
	p.wait("Remote password:")
	time.Sleep(typedEcho)
	p.mu.Lock()
	clear(p.got)
	p.mu.Unlock()
	p.text("Remote")
	p.key(enterKey)
	p.expect()
	p.wait("me:~$")

	// A password on the clipboard, with the end of the line.
	p.text("read -s y")
	p.key(enterKey)
	p.expect("read -s y")
	time.Sleep(200 * time.Millisecond)
	p.v.write([]byte("Password\n"))
	time.Sleep(typedEcho)
	p.expect()

	// What is asked for in the open counts.
	p.text("read -p 'Name: ' z")
	p.key(enterKey)
	p.wait("Name:")
	p.text("Ann")
	p.key(enterKey)
	p.expect("read -p 'Name: ' z", "Ann")
}

func TestEnteredByPaste(t *testing.T) {
	p := newTypist(t)
	p.text("echo ")
	p.v.write([]byte("a\necho b\necho c"))
	time.Sleep(typedEcho + 200*time.Millisecond)
	p.text("d")
	p.wait("echo cd")
	p.key(enterKey)
	p.expect("echo a", "echo b", "echo cd")
}

func TestEnteredNotInEditor(t *testing.T) {
	p := newTypist(t)
	p.text(`printf '\e[?1049h'; read x; printf '\e[?1049l'`)
	p.key(enterKey)
	time.Sleep(300 * time.Millisecond)
	p.text("inside")
	p.key(enterKey)
	p.wait("me:~$")
	p.expect(`printf '\e[?1049h'; read x; printf '\e[?1049l'`)
}

// The Claude CLI can run full screen. What is entered there isn't read off the
// screen, but that something was must be known, to copy it from the CLI's history.
func TestEnterInFullScreenIsNoticed(t *testing.T) {
	v := newTestView()
	var got []string
	v.onEntered = func(s string, _ time.Time) { got = append(got, s) }
	v.emWrite([]byte("\x1b[?1049h> "))
	for _, r := range "hi" {
		v.TypedRune(r)
	}
	v.TypedKey(&fyne.KeyEvent{Name: fyne.KeyReturn})
	if !slices.Equal(got, []string{""}) {
		t.Errorf("got %q, want one empty entry", got)
	}
}

// The window's own shortcuts work in a terminal; the others go to the program.
func TestShortcutsInTerminal(t *testing.T) {
	ran := 0
	u := &UI{}
	v := newTestView()
	v.ui = u
	var sent []byte
	v.sendPTY = func(b []byte) { sent = append(sent, b...) }
	mine := &desktop.CustomShortcut{KeyName: fyne.KeyH, Modifier: fyne.KeyModifierControl | fyne.KeyModifierShift}
	u.shortcutFuncs = map[string]func(){mine.ShortcutName(): func() { ran++ }}
	v.TypedShortcut(mine)
	if ran != 1 || len(sent) > 0 {
		t.Errorf("ran %d times, sent %q", ran, sent)
	}
	v.TypedShortcut(&desktop.CustomShortcut{KeyName: fyne.KeyH, Modifier: fyne.KeyModifierControl})
	if ran != 1 || string(sent) != "\x08" {
		t.Errorf("ran %d times, sent %q", ran, sent)
	}
}
