package stage

import (
	"errors"
	"fmt"
)

// Input is one thing the user does on a stage they have taken over. Unlike a
// Step it is live: a button goes down and comes up separately.
type Input struct {
	Kind   InputKind
	X, Y   int    // move, down, up, scroll
	Button string // down, up: as in Step
	Mods   string // down: a chord of modifiers held meanwhile, such as "ctrl+shift"
	DX, DY int    // scroll: as in Step
	Keys   string // key: as in Step
	Text   string // text: what the keyboard typed; paste: the user's clipboard
}

type InputKind int

const (
	InputMove InputKind = iota
	InputDown
	InputUp
	InputScroll
	InputKey
	InputText
	InputPaste // puts Text on the stage's clipboard and pastes it
)

const maxPaste = 200_000 // bytes; what fits in one X request

func (in Input) check(w, h int) error {
	switch in.Kind {
	case InputMove, InputDown, InputUp, InputScroll:
		if in.X < 0 || in.Y < 0 || in.X >= w || in.Y >= h {
			return fmt.Errorf("(%d,%d) is outside the %dx%d screen", in.X, in.Y, w, h)
		}
	case InputPaste:
		if len(in.Text) > maxPaste {
			return errors.New("the clipboard holds too much to paste here")
		}
	}
	return nil
}
