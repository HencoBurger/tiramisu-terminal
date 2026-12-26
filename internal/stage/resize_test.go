//go:build linux

package stage

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
)

// A page adapts to a new size while it stays open.
func TestWebResize(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`<!doctype html><meta name=viewport content="width=device-width"><style>
			.narrow{display:none} @media(max-width:600px){.wide{display:none}.narrow{display:block}}</style>
			<button class=wide>Wide menu</button><button class=narrow>Narrow menu</button>
			<input autofocus><p id=n></p><script>n.textContent=innerWidth;onresize=()=>n.textContent+=' '+innerWidth</script>`))
	}))
	defer srv.Close()
	s := openTestWeb(t, Options{URL: srv.URL, Width: 1280, Height: 800})
	act := func(steps ...Step) string {
		t.Helper()
		if err := s.Act(context.Background(), steps); err != nil {
			t.Fatal(err)
		}
		f, _, err := s.Look()
		if err != nil {
			t.Fatal(err)
		}
		if w, h := s.Size(); f.W != w || f.H != h {
			t.Errorf("a picture of %dx%d on a screen of %dx%d", f.W, f.H, w, h)
		}
		if out := os.Getenv("TIRAMISU_TEST_OUT"); out != "" {
			b, _ := f.PNG(f.Image().Bounds())
			w, _ := s.Size()
			_ = os.WriteFile(out+"/resize-"+string(rune('a'+w/200))+".png", b, 0o600)
		}
		list, err := s.Elements()
		if err != nil {
			t.Fatal(err)
		}
		return list
	}
	if got := act(Step{Action: "type", Text: "kept"}); !strings.Contains(got, "Wide menu") {
		t.Fatal(got)
	}
	got := act(Step{Action: "resize", Width: 390, Height: 844}, Step{Action: "click", X: 200, Y: 843})
	if w, h := s.Size(); w != 390 || h != 844 {
		t.Fatalf("size %dx%d", w, h)
	}
	if !strings.Contains(got, "Narrow menu") || strings.Contains(got, "Wide menu") || !strings.Contains(got, "kept") {
		t.Errorf("at 390: %s", got)
	}
	for _, size := range [][2]int{{820, 1180}, {1920, 1200}, {320, 320}, {1280, 800}} {
		got = act(Step{Action: "resize", Width: size[0], Height: size[1]})
	}
	if !strings.Contains(got, "Wide menu") || !strings.Contains(got, "kept") {
		t.Errorf("back at 1280: %s", got)
	}
	var seen string
	if err := s.cdp.eval(s.ctx, s.front(s.ctx).session, "n.textContent + ' ' + screen.width", &seen); err != nil {
		t.Fatal(err)
	}
	t.Log("widths the page saw:", seen)
	if !strings.HasPrefix(seen, "1280 ") || !strings.HasSuffix(seen, " 1280 1280") || !strings.Contains(seen, " 390 ") {
		t.Errorf("widths the page saw: %s", seen)
	}

	// Coordinates are checked against the size at that point.
	for _, steps := range [][]Step{
		{{Action: "resize", Width: 390}, {Action: "click", X: 800, Y: 10}},
		{{Action: "resize", Width: 100}},
		{{Action: "resize", Width: 5000}},
	} {
		if err := s.Act(context.Background(), steps); err == nil {
			t.Errorf("%+v was accepted", steps)
		}
	}
	if w, _ := s.Size(); w != 1280 {
		t.Error("a refused batch changed the size")
	}
}
