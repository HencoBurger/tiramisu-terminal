//go:build linux

package app

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"tiramisu/internal/stage"
)

func secretsApp(t *testing.T, list ...SessionSecret) *App {
	t.Helper()
	a := NewApp()
	a.KeepSecretsInMemory()
	a.SessionOf = func(owner string) string { return strings.TrimPrefix(owner, "tab-of-") }
	if err := a.SetSessionSecrets("s1", list); err != nil {
		t.Fatal(err)
	}
	return a
}

func TestSessionSecrets(t *testing.T) {
	login := SessionSecret{Name: " staging ", Login: true, Username: "robin", Value: `Correct "Horse" 7&`, Site: "https://Staging.Example.com/login"}
	key := SessionSecret{Name: "stripe", Username: "dropped", Value: "sk_test_123456", Env: "STRIPE_KEY", EnvTo: SecretEnvStage}
	db := SessionSecret{Name: "db", Login: true, Username: "root", Value: "hunter22", Env: "DB", EnvTo: SecretEnvTerminal}
	a := secretsApp(t, login, key, db)

	if got := a.SecretEnv("s1", true); !slices.Equal(got, []string{"DB=hunter22", "DB_USERNAME=root"}) {
		t.Errorf("terminals get %q", got)
	}
	if got := a.SecretEnv("s1", false); !slices.Equal(got, []string{"STRIPE_KEY=sk_test_123456", "DB=hunter22", "DB_USERNAME=root"}) {
		t.Errorf("the stage gets %q", got)
	}
	if got := a.SecretEnv("s2", false); len(got) > 0 {
		t.Errorf("another session gets %q", got)
	}

	call := func(owner, tool, args string) (stage.Reply, error) {
		return a.stageCall(context.Background(), stage.Request{Owner: owner, Tool: tool, Args: json.RawMessage(args)})
	}
	rep, err := call("tab-of-s1", "stage_secrets", "{}")
	if err != nil || !strings.Contains(rep.Text, `"staging": password for username "robin"; on web pages, only for staging.example.com`) {
		t.Errorf("list: %v\n%s", err, rep.Text)
	}
	for _, s := range []string{"Horse", "sk_test", "hunter"} {
		if strings.Contains(rep.Text, s) {
			t.Errorf("the list gives away %s", s)
		}
	}
	if rep, _ := call("tab-of-s2", "stage_secrets", "{}"); !strings.Contains(rep.Text, "no secrets") {
		t.Errorf("another session: %s", rep.Text)
	}

	if got := a.hideSecrets("tab-of-s1", `pw=Correct "Horse" 7& json="Correct \"Horse\" 7&" html="Correct \"Horse\" 7\u0026" url=Correct+%22Horse%22+7%26 key sk_test_123456`); got !=
		`pw=[secret staging] json="[secret staging]" html="[secret staging]" url=[secret staging] key [secret stripe]` {
		t.Errorf("hidden: %s", got)
	}

	steps := []stage.Step{{Action: "type", Secret: "Staging"}}
	if ok, err := a.fillSecrets("tab-of-s1", steps); !ok || err != nil || steps[0].Text != login.Value ||
		*steps[0].Private != (stage.Private{Site: "staging.example.com", Password: true}) {
		t.Errorf("filled: %v %v %+v", ok, err, steps[0])
	}
	for _, st := range []stage.Step{{Action: "type", Secret: "nope"}, {Action: "key", Secret: "db"}, {Action: "type", Secret: "db", Text: "x"}} {
		if _, err := a.fillSecrets("tab-of-s1", []stage.Step{st}); err == nil {
			t.Errorf("accepted %+v", st)
		}
	}

	for _, bad := range []SessionSecret{{Value: "x"}, {Name: "a"}, {Name: "a", Value: "x", EnvTo: SecretEnvStage}, {Name: "a", Value: "x", Env: "A B", EnvTo: SecretEnvStage},
		{Name: "a", Value: "x", Env: "TIRAMISU_STAGE_SOCK", EnvTo: SecretEnvStage}, {Name: "a", Value: "x", Site: "not a site"}} {
		if err := a.SetSessionSecrets("s1", []SessionSecret{bad}); err == nil {
			t.Errorf("accepted %+v", bad)
		}
	}
	if a.SetSessionSecrets("s1", []SessionSecret{key, key}) == nil {
		t.Error("accepted a name twice")
	}
	if list, _ := a.SessionSecrets("s1"); len(list) != 3 {
		t.Errorf("a refused change was kept: %v", list)
	}
}

type lockedVault struct {
	memoryVault
	asked int
}

func (l *lockedVault) load(string) ([]byte, error) { l.asked++; return nil, errors.New("locked") }

// Each prompt for the keyring's password interrupts the user.
func TestLockedVaultIsNotAskedAgainAtOnce(t *testing.T) {
	v := &lockedVault{}
	a := NewApp()
	a.secrets.vault = v
	for range 3 {
		if _, err := a.SessionSecrets("s1"); err == nil {
			t.Error("no error")
		}
	}
	if v.asked != 1 {
		t.Errorf("asked %d times", v.asked)
	}
}

// The app on the stage gets its key; Claude, reading what the app prints,
// doesn't.
func TestSecretsReachTheStage(t *testing.T) {
	for _, bin := range []string{"Xvfb", "xmessage"} {
		if _, err := exec.LookPath(bin); err != nil {
			t.Skip(bin + " not installed")
		}
	}
	a := secretsApp(t, SessionSecret{Name: "api", Value: "sk_live_987654", Env: "API_KEY", EnvTo: SecretEnvStage})
	defer a.closeStages()
	rep, err := a.stageCall(context.Background(), stage.Request{Owner: "tab-of-s1", Tool: "stage_open", Env: os.Environ(),
		Args: json.RawMessage(`{"command":"echo length ${#API_KEY} value $API_KEY; xmessage hello"}`)})
	if err != nil || !strings.Contains(rep.Text, "length 14 value [secret api]") {
		t.Errorf("%v\n%s", err, rep.Text)
	}
}

// Runs against a real keyring, but one of its own on a bus of its own.
func TestKeyring(t *testing.T) {
	if os.Getenv("TIRAMISU_TEST_KEYRING") == "" {
		for _, bin := range []string{"dbus-run-session", "gnome-keyring-daemon"} {
			if _, err := exec.LookPath(bin); err != nil {
				t.Skip(bin + " not installed")
			}
		}
		dir := t.TempDir()
		run := filepath.Join(dir, "run")
		if err := os.Mkdir(run, 0o700); err != nil {
			t.Fatal(err)
		}
		cmd := exec.Command("dbus-run-session", "--", "/bin/sh", "-c",
			`printf pw | gnome-keyring-daemon --unlock --components=secrets >/dev/null 2>&1; "$0" -test.run '^TestKeyring$' -test.v`, os.Args[0])
		cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + dir, "XDG_RUNTIME_DIR=" + run, "TIRAMISU_TEST_KEYRING=1"}
		out, err := cmd.CombinedOutput()
		if err != nil || !strings.Contains(string(out), "--- PASS: TestKeyring") {
			t.Fatalf("%v\n%s", err, out)
		}
		return
	}
	k := keyring{}
	if data, err := k.load("s1"); err != nil || data != nil {
		t.Fatalf("at first: %q %v", data, err)
	}
	for _, want := range []string{"one", "two ☃"} { // replaces
		if err := k.save("s1", []byte(want)); err != nil {
			t.Fatal(err)
		}
		if data, err := k.load("s1"); err != nil || string(data) != want {
			t.Fatalf("got %q %v, want %q", data, err, want)
		}
	}
	if data, _ := k.load("s2"); data != nil {
		t.Errorf("another session has %q", data)
	}
	if err := k.remove("s1"); err != nil {
		t.Fatal(err)
	}
	if err := k.remove("s1"); err != nil {
		t.Errorf("removing nothing: %v", err)
	}
	if data, err := k.load("s1"); err != nil || data != nil {
		t.Errorf("after removing: %q %v", data, err)
	}
}
