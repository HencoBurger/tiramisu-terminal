package app

import (
	"context"
	"errors"
	"fmt"
	"time"

	"tiramisu/internal/stage"
)

// Whose turn it is. A stage is Claude's until the user takes it over. From then
// on Claude can neither act nor look, so that the user can sign in unwatched,
// until they hand it back.

// stageAskWait is how long one call waits for the user. Claude can call again.
var stageAskWait = 10 * time.Minute

// stageTurn is part of ownedStage, guarded by stageHost.mu.
type stageTurn struct {
	taken    bool
	ask      string        // what Claude wants the user to do; "" if nothing
	back     chan struct{} // closed when it's Claude's turn again; nil while it is
	declined bool          // the user turned the last ask down
	news     string        // to tell Claude with the next screenshot
	resized  bool          // by the user, in this turn

	ctx context.Context // of Claude's turn; ends when the user takes over
	end context.CancelFunc
}

// StageControl says who has a stage.
type StageControl struct {
	Taken bool   // by the user
	Ask   string // what Claude asks the user to do there, if anything
}

func (a *App) StageControl(owner string) StageControl {
	a.stages.mu.Lock()
	defer a.stages.mu.Unlock()
	if s := a.stages.open[owner]; s != nil {
		return StageControl{s.taken, s.ask}
	}
	return StageControl{}
}

// StageTakeOver gives the user a terminal's stage. What Claude is doing there
// is cut short.
func (a *App) StageTakeOver(owner string) error {
	h := &a.stages
	h.mu.Lock()
	s := h.open[owner]
	if s == nil || h.opening[owner] != nil {
		h.mu.Unlock()
		return errors.New("the app is still being opened")
	}
	if !s.taken {
		s.taken, s.declined = true, false
		h.note(owner, "You took over. What you did isn't recorded", false)
		if s.back == nil {
			s.back = make(chan struct{})
		}
		if s.end != nil {
			s.end()
			s.ctx, s.end = nil, nil
		}
	}
	h.mu.Unlock()
	a.safeEmit("stage:control", owner)
	return nil
}

// StageHandBack gives the stage back to Claude, or declines to take it over.
func (a *App) StageHandBack(owner string) {
	h := &a.stages
	h.mu.Lock()
	s := h.open[owner]
	h.mu.Unlock()
	if s == nil {
		return
	}
	s.LetGo() // while Claude still has to wait
	h.mu.Lock()
	if s.back != nil {
		if s.taken {
			h.note(owner, "You handed the stage back to Claude", false)
			s.news = "The user had taken over the stage and has handed it back. Things may have changed; go by this screenshot."
			if s.ask != "" {
				s.news = "The user took over the stage as you asked, and has handed it back. Check in this screenshot that it worked."
			}
			if s.resized {
				w, h := s.Size()
				s.news += fmt.Sprintf(" They changed the size of the screen; it is now %dx%d.", w, h)
				s.resized = false
			}
		} else {
			s.declined = true
			h.note(owner, "You chose not to take over", false)
		}
		s.taken, s.ask = false, ""
		close(s.back)
		s.back = nil
	}
	h.mu.Unlock()
	a.safeEmit("stage:control", owner)
}

// StageInput passes on what the user does on a stage they have taken over.
func (a *App) StageInput(owner string, in stage.Input) error {
	a.stages.mu.Lock()
	s := a.stages.open[owner]
	ok := s != nil && s.taken
	a.stages.mu.Unlock()
	if !ok {
		return errors.New("the stage isn't yours to use")
	}
	return s.Input(in)
}

// StageResizable reports whether a stage can take another size.
func StageResizable(s stage.Stage) bool {
	_, ok := s.(resizer)
	return ok
}

type resizer interface{ Resize(w, h int) error }

// StageResize gives a stage the user has taken over another size.
func (a *App) StageResize(owner string, w, h int) error {
	a.stages.mu.Lock()
	s := a.stages.open[owner]
	ok := s != nil && s.taken
	a.stages.mu.Unlock()
	if !ok {
		return errors.New("the stage isn't yours to use")
	}
	r, ok := s.Stage.(resizer)
	if !ok {
		return errors.New("this stage has a size of its own")
	}
	if err := r.Resize(w, h); err != nil {
		return err
	}
	a.stages.mu.Lock()
	s.resized = true
	a.stages.mu.Unlock()
	return nil
}

var errStageTaken = errors.New("the user has taken over the stage, so you can't use or see it now. " +
	"Call stage_ask_user without a message to wait until they hand it back")

// claudesTurn returns a context for a call by Claude, which ends if the user
// takes over, or errStageTaken. An ask still open is withdrawn: Claude went on.
func (a *App) claudesTurn(owner string) (context.Context, error) {
	h := &a.stages
	h.mu.Lock()
	s := h.open[owner]
	if s == nil {
		h.mu.Unlock()
		return context.Background(), nil
	}
	if s.taken {
		h.mu.Unlock()
		return nil, errStageTaken
	}
	withdrawn := s.back != nil
	if withdrawn {
		s.ask = ""
		close(s.back)
		s.back = nil
	}
	if s.ctx == nil {
		s.ctx, s.end = context.WithCancel(context.Background())
	}
	ctx := s.ctx
	h.mu.Unlock()
	if withdrawn {
		a.safeEmit("stage:control", owner)
	}
	return ctx, nil
}

// stageNews returns what Claude should know about the user's turn, once.
func (a *App) stageNews(owner string) string {
	a.stages.mu.Lock()
	defer a.stages.mu.Unlock()
	s := a.stages.open[owner]
	if s == nil || s.news == "" {
		return ""
	}
	news := s.news
	s.news = ""
	return news + "\n"
}

// stageAsk asks the user to do something on the stage, and waits until they
// have. Without a message it waits for a turn or an ask already there.
func (a *App) stageAsk(ctx context.Context, owner, message string) (string, error) {
	if r := []rune(message); len(r) > 500 {
		message = string(r[:500]) + "…"
	}
	h := &a.stages
	h.mu.Lock()
	s := h.open[owner]
	switch {
	case s == nil:
		h.mu.Unlock()
		return "", a.noStage(owner)
	case s.back == nil && message == "":
		h.mu.Unlock()
		if news := a.stageNews(owner); news != "" {
			return news, nil // handed back before this call
		}
		return "", errors.New("the user hasn't taken over the stage: say in message what you want them to do")
	}
	if s.back == nil {
		s.back = make(chan struct{})
	}
	if message != "" {
		s.ask, s.declined = message, false
		h.note(owner, "Claude asked you to: "+message, false)
	}
	back := s.back
	h.mu.Unlock()
	if message != "" {
		a.safeEmit("stage:control", owner)
		a.safeEmit("stage:asks", owner, message)
	}

	late := time.NewTimer(stageAskWait)
	defer late.Stop()
	select {
	case <-back:
	case <-s.Done():
		return "", errors.New("the stage was closed")
	case <-late.C:
		return "", fmt.Errorf("the user hasn't finished after %v. Call stage_ask_user without a message to go on waiting", stageAskWait)
	case <-ctx.Done(): // Claude was interrupted
		h.mu.Lock()
		if s.back == back && !s.taken {
			s.ask, s.back = "", nil
			close(back)
		}
		h.mu.Unlock()
		a.safeEmit("stage:control", owner)
		return "", ctx.Err()
	}
	h.mu.Lock()
	declined := s.declined
	s.declined = false
	h.mu.Unlock()
	if declined {
		return "", errors.New("the user chose not to take over the stage; it is still yours. Go on without it, or ask them in the chat")
	}
	return a.stageNews(owner), nil
}
