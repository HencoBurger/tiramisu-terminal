package ui

import (
	"image/png"
	"os"
	"path/filepath"
	"testing"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/test"
	"fyne.io/fyne/v2/widget"

	"tiramisu/internal/app"
)

// inDialog finds the widgets of a type in the topmost dialog.
func inDialog[T fyne.CanvasObject](u *UI) (found []T) {
	var walk func(o fyne.CanvasObject)
	walk = func(o fyne.CanvasObject) {
		if !o.Visible() {
			return
		}
		if w, ok := o.(T); ok {
			found = append(found, w)
		}
		switch o := o.(type) {
		case *fyne.Container:
			for _, c := range o.Objects {
				walk(c)
			}
		case fyne.Widget:
			for _, c := range test.WidgetRenderer(o).Objects() {
				walk(c)
			}
		}
	}
	walk(u.win.Canvas().Overlays().Top())
	return found
}

func TestSecretsDialog(t *testing.T) {
	u, ids := newShellForTest(t, "api", "web")
	u.selectSession(ids["api"])
	settle()
	if got := u.sessionOf(u.tabs[0].State.ID + "/p2"); got != ids["api"] {
		t.Errorf("sessionOf = %q", got)
	}
	shot := func(name string) {
		if dir := os.Getenv("TIRAMISU_TEST_OUT"); dir != "" {
			f, _ := os.Create(filepath.Join(dir, name+".png"))
			_ = png.Encode(f, u.win.Canvas().Capture())
			f.Close()
		}
	}
	press := func(label string) {
		t.Helper()
		for _, b := range inDialog[*widget.Button](u) {
			if b.Text == label {
				test.Tap(b)
				settle()
				return
			}
		}
		t.Fatalf("no button %q", label)
	}
	fill := func(texts ...string) {
		t.Helper()
		entries := inDialog[*widget.Entry](u)
		if len(entries) != len(texts) {
			t.Fatalf("%d fields, want %d", len(entries), len(texts))
		}
		for i, s := range texts {
			entries[i].SetText(s)
		}
	}

	u.showSecrets(ids["api"], "api")
	settle()
	press("Add…")
	fill("staging", "robin", "", "staging.example.com")
	press("Save") // refused: no password
	press("OK")
	fill("staging", "robin", "Horse7", "staging.example.com")
	shot("secret-login")
	press("Save")
	press("Add…")
	sel := inDialog[*widget.Select](u)
	sel[0].SetSelectedIndex(1)
	sel[1].SetSelectedIndex(2)
	fill("stripe", "sk_test_1", "", "STRIPE_KEY")
	shot("secret-key")
	press("Save")
	shot("secrets")
	list, err := u.app.SessionSecrets(ids["api"])
	if err != nil || len(list) != 2 || list[0].Value != "Horse7" || list[1] != (app.SessionSecret{Name: "stripe", Value: "sk_test_1", Env: "STRIPE_KEY", EnvTo: app.SecretEnvTerminal}) {
		t.Fatalf("stored %+v, %v", list, err)
	}

	// Editing keeps a value it doesn't show.
	test.Tap(inDialog[*widget.Button](u)[0])
	settle()
	for _, e := range inDialog[*widget.Entry](u) {
		if e.Text == "Horse7" {
			t.Error("the form shows the password")
		}
	}
	fill("staging", "sam", "", "staging.example.com")
	press("Save")
	if list, _ := u.app.SessionSecrets(ids["api"]); list[0].Username != "sam" || list[0].Value != "Horse7" {
		t.Errorf("after editing: %+v", list[0])
	}
	if list, _ := u.app.SessionSecrets(ids["web"]); len(list) != 0 {
		t.Errorf("the other session has %+v", list)
	}
	u.confirmDeleteSession(ids["api"], "api")
	press("Yes")
	if list, _ := u.app.SessionSecrets(ids["api"]); len(list) != 0 {
		t.Error("secrets outlived their session")
	}
}
