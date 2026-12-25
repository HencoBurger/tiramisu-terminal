package stage

import (
	"fmt"
	"net/http"
	"os"
	"testing"
	"time"

	"github.com/jezek/xgb"
	"github.com/jezek/xgb/xproto"
)

// The test binary doubles as the app under test: a window that prints the
// input it gets and turns blue when clicked.
func TestMain(m *testing.M) {
	if mode := os.Getenv("STAGE_TEST_APP"); mode != "" {
		if err := testApp(mode); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		return
	}
	os.Exit(m.Run())
}

func testApp(mode string) error {
	if mode == "serve" {
		return http.ListenAndServe(os.Args[1], http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			fmt.Fprint(w, "<!doctype html><title>Served</title>")
		}))
	}
	conn, err := xgb.NewConn()
	if err != nil {
		return err
	}
	scr := xproto.Setup(conn).DefaultScreen(conn)
	win, _ := xproto.NewWindowId(conn)
	background := uint32(0xff0000)
	if mode == "slow" {
		background = 0
	}
	// Deliberately larger than the test's screen.
	xproto.CreateWindow(conn, scr.RootDepth, win, scr.Root, 0, 0, 900, 700, 0,
		xproto.WindowClassInputOutput, scr.RootVisual, xproto.CwBackPixel|xproto.CwEventMask,
		[]uint32{background, xproto.EventMaskKeyPress | xproto.EventMaskButtonPress | xproto.EventMaskButtonRelease})
	title := "stage test app"
	xproto.ChangeProperty(conn, xproto.PropModeReplace, win, xproto.AtomWmName, xproto.AtomString, 8, uint32(len(title)), []byte(title))
	xproto.MapWindow(conn, win)
	if mode == "slow" {
		time.AfterFunc(time.Second, func() {
			xproto.ChangeWindowAttributes(conn, win, xproto.CwBackPixel, []uint32{0x00ff00})
			xproto.ClearArea(conn, false, win, 0, 0, 0, 0)
		})
	}
	if mode == "spin" {
		go func() {
			for i := uint32(0); ; i++ {
				xproto.ChangeWindowAttributes(conn, win, xproto.CwBackPixel, []uint32{i * 7919})
				xproto.ClearArea(conn, false, win, 0, 0, 0, 0)
				time.Sleep(20 * time.Millisecond)
			}
		}()
	}
	for {
		ev, xerr := conn.WaitForEvent()
		if ev == nil && xerr == nil {
			return nil
		}
		switch ev := ev.(type) {
		case xproto.ButtonPressEvent:
			fmt.Printf("press %d at %d,%d\n", ev.Detail, ev.RootX, ev.RootY)
			xproto.ChangeWindowAttributes(conn, win, xproto.CwBackPixel, []uint32{0x0000ff})
			xproto.ClearArea(conn, false, win, 0, 0, 0, 0)
		case xproto.ButtonReleaseEvent:
			fmt.Printf("release %d at %d,%d\n", ev.Detail, ev.RootX, ev.RootY)
		case xproto.KeyPressEvent:
			m, err := xproto.GetKeyboardMapping(conn, ev.Detail, 1).Reply()
			if err != nil {
				return err
			}
			sym := m.Keysyms[0]
			if ev.State&xproto.ModMaskShift != 0 && m.Keysyms[1] != 0 {
				sym = m.Keysyms[1]
			}
			fmt.Printf("key %x ctrl=%v\n", uint32(sym), ev.State&xproto.ModMaskControl != 0)
		}
	}
}
