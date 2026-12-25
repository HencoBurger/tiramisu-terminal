package ui

import (
	"reflect"
	"testing"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/driver/desktop"
	"fyne.io/fyne/v2/test"

	"tiramisu/internal/stage"
)

func TestStageScreenInput(t *testing.T) {
	a := test.NewApp()
	defer a.Quit()
	s := newStageScreen()
	win := a.NewWindow("")
	win.SetPadded(false)
	win.SetContent(s)
	win.Resize(fyne.NewSize(500, 200))
	s.w, s.h = 400, 200 // shown at full size, 50 from the left
	at := func(x, y float32) fyne.PointEvent { return fyne.PointEvent{Position: fyne.NewPos(x, y)} }
	click := func(x, y float32) {
		s.MouseDown(&desktop.MouseEvent{PointEvent: at(x, y), Button: desktop.MouseButtonPrimary})
		s.MouseUp(&desktop.MouseEvent{PointEvent: at(x, y), Button: desktop.MouseButtonPrimary})
	}

	click(60, 10) // not their turn: goes nowhere
	var got []stage.Input
	s.begin(func(in stage.Input) { got = append(got, in) })
	click(150, 20)
	click(10, 20) // next to the picture
	s.MouseDown(&desktop.MouseEvent{PointEvent: at(60, 10), Button: desktop.MouseButtonSecondary, Modifier: fyne.KeyModifierControl})
	s.Dragged(&fyne.DragEvent{PointEvent: at(900, -5)})
	s.DragEnd()
	s.Scrolled(&fyne.ScrollEvent{PointEvent: at(60, 10), Scrolled: fyne.NewDelta(0, -10)})
	s.Scrolled(&fyne.ScrollEvent{PointEvent: at(60, 10), Scrolled: fyne.NewDelta(0, -15)})
	s.TypedRune('é')
	s.TypedKey(&fyne.KeyEvent{Name: fyne.KeyA}) // came as a rune
	s.KeyDown(&fyne.KeyEvent{Name: desktop.KeyShiftLeft})
	s.TypedKey(&fyne.KeyEvent{Name: fyne.KeyTab})
	s.KeyUp(&fyne.KeyEvent{Name: desktop.KeyShiftLeft})
	s.TypedKey(&fyne.KeyEvent{Name: fyne.KeyEnter})
	s.TypedShortcut(&desktop.CustomShortcut{KeyName: fyne.KeyT, Modifier: fyne.KeyModifierControl | fyne.KeyModifierShift})
	a.Clipboard().SetContent("theirs")
	s.TypedShortcut(&fyne.ShortcutPaste{})
	s.TypedShortcut(&fyne.ShortcutPaste{})
	done := make(chan struct{})
	s.end(func() { close(done) })
	<-done
	click(60, 10)

	want := []stage.Input{
		{Kind: stage.InputDown, X: 100, Y: 20, Button: "left"}, {Kind: stage.InputUp, X: 100, Y: 20},
		{Kind: stage.InputDown, X: 10, Y: 10, Button: "right", Mods: "ctrl"}, {Kind: stage.InputMove, X: 399},
		{Kind: stage.InputUp, X: 399}, {Kind: stage.InputScroll, X: 10, Y: 10, DY: 1},
		{Kind: stage.InputText, Text: "é"}, {Kind: stage.InputKey, Keys: "shift+tab"}, {Kind: stage.InputKey, Keys: "return"},
		{Kind: stage.InputKey, Keys: "ctrl+shift+t"}, {Kind: stage.InputPaste, Text: "theirs"}, {Kind: stage.InputKey, Keys: "ctrl+v"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got\n%+v\nwant\n%+v", got, want)
	}
}

func TestInputQueueMerges(t *testing.T) {
	block, first := make(chan struct{}), make(chan struct{})
	var got []stage.Input
	q := newInputQueue(func(in stage.Input) {
		if got = append(got, in); len(got) == 1 {
			close(first)
			<-block
		}
	})
	q.push(stage.Input{Kind: stage.InputKey, Keys: "a"})
	<-first
	for i := range 5 {
		q.push(stage.Input{Kind: stage.InputMove, X: i})
	}
	for _, r := range "hello" {
		q.push(stage.Input{Kind: stage.InputText, Text: string(r)})
	}
	done := make(chan struct{})
	q.finish(func() { close(done) })
	close(block)
	<-done
	if len(got) != 3 || got[1].X != 4 || got[2].Text != "hello" {
		t.Errorf("got %+v", got)
	}
}
