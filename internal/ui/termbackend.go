package ui

import "encoding/base64"

// termBackend is the terminal behind a termView: one of this computer, or one
// of another computer (see remoteterm.go).
type termBackend interface {
	// start calls output with everything the program prints and sized with every
	// change of the terminal's size, from any goroutine, until detach. mine tells
	// whether this view decides on the size; reset, that the screen starts over.
	// boot starts the program, if that is up to the view.
	start(boot func(), output func(data []byte, reset bool), sized func(cols, rows int, mine bool))
	input(b []byte)        // what the user typed
	reply(b []byte)        // what the emulator answers the program
	resize(cols, rows int) // the size the view has room for
	detach()               // no more calls from here on
	close()                // after detach
}

// localTerminal is a terminal of this computer. Closing the view ends it.
type localTerminal struct {
	ui    *UI
	id    string
	unsub []func()
}

func (l *localTerminal) start(boot func(), output func([]byte, bool), sized func(int, int, bool)) {
	bus := l.ui.app.Bus
	l.unsub = append(l.unsub,
		bus.Subscribe("terminal:output", func(args []any) {
			if len(args) != 2 || args[0] != any(l.id) {
				return
			}
			b64, _ := args[1].(string)
			if data, err := base64.StdEncoding.DecodeString(b64); err == nil && len(data) > 0 {
				output(data, false)
			}
		}),
		bus.Subscribe("terminal:size", func(args []any) {
			if len(args) != 1 || args[0] != any(l.id) {
				return
			}
			if cols, rows, mine, ok := l.ui.app.TerminalSize(l.id); ok {
				sized(cols, rows, mine)
			}
		}))
	if boot != nil {
		go boot()
	}
}

func (l *localTerminal) input(b []byte) {
	_ = l.ui.app.TerminalInput(l.id, base64.StdEncoding.EncodeToString(b))
}
func (l *localTerminal) reply(b []byte)        { _ = l.ui.app.TerminalReply(l.id, b) }
func (l *localTerminal) resize(cols, rows int) { _ = l.ui.app.TerminalResize(l.id, cols, rows) }

func (l *localTerminal) detach() {
	for _, f := range l.unsub {
		f()
	}
}

func (l *localTerminal) close() {
	_ = l.ui.app.TerminalStop(l.id)
}
