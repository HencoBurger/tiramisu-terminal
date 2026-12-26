package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"io"
	"log"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"tiramisu/internal/stage"
)

// Stages: private screens the Claude CLI in a terminal opens apps on, to test
// them (see package stage). `tiramisu mcp`, started by the CLI, forwards its
// tool calls to this process over a unix socket, and the stages live here so
// the window can show them and clean them up.

// stageHost holds the socket and the stages, by id (see stagenames.go).
type stageHost struct {
	mu       sync.Mutex
	listener net.Listener
	dir      string // private directory holding the socket
	failed   bool   // the socket couldn't be made: don't retry per terminal
	closing  bool
	open     map[string]*ownedStage
	// opening serializes stage_open per stage; a close cancels one under way.
	opening map[string]context.CancelFunc
	ending  sync.WaitGroup // stages being torn down
	replays map[string]*recording
}

type ownedStage struct {
	stage.Stage
	scopes []string // guarded by stageHost.mu
	stageTurn
}

// StageEnv returns the environment that lets a terminal's programs reach this
// window's stages, starting the socket on first use. Empty if that fails.
func (a *App) StageEnv(owner string) []string {
	h := &a.stages
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.listener == nil {
		if h.failed || h.closing {
			return nil
		}
		if err := h.listen(a); err != nil {
			log.Printf("[stage] no socket, stages are off: %v", err)
			h.failed = true
			return nil
		}
	}
	return []string{
		stage.SockEnv + "=" + h.listener.Addr().String(),
		stage.OwnerEnv + "=" + owner,
	}
}

// listen is called with h.mu held.
func (h *stageHost) listen(a *App) error {
	// The directory is private to the user, which is what guards the socket.
	dir, err := os.MkdirTemp(os.Getenv("XDG_RUNTIME_DIR"), "tiramisu-")
	if err != nil {
		if dir, err = os.MkdirTemp("", "tiramisu-"); err != nil {
			return err
		}
	}
	l, err := net.Listen("unix", filepath.Join(dir, "stage.sock"))
	if err != nil {
		os.RemoveAll(dir)
		return err
	}
	h.listener, h.dir = l, dir
	go func() {
		for {
			conn, err := l.Accept()
			if err != nil {
				return
			}
			go a.serveStageCall(conn)
		}
	}()
	return nil
}

func (a *App) serveStageCall(conn net.Conn) {
	defer conn.Close()
	var req stage.Request
	_ = conn.SetReadDeadline(time.Now().Add(10 * time.Second))
	if err := json.NewDecoder(conn).Decode(&req); err != nil {
		return
	}
	// The connection ends early if Claude is interrupted.
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	_ = conn.SetReadDeadline(time.Time{})
	go func() {
		_, _ = io.Copy(io.Discard, conn)
		cancel()
	}()
	rep, err := a.stageCall(ctx, req)
	if err != nil {
		rep = stage.Reply{Error: err.Error()}
	}
	_ = json.NewEncoder(conn).Encode(rep)
}

// stageCall runs one tool for Claude. Only waiting for the user ends with ctx;
// anything else is finished, and its reply lost, if Claude is interrupted.
func (a *App) stageCall(ctx context.Context, req stage.Request) (stage.Reply, error) {
	if len(req.Args) == 0 {
		req.Args = json.RawMessage("{}")
	}
	if req.Tool == stage.HookTool {
		return a.claudeHook(req)
	}
	var at struct {
		Stage string `json:"stage"`
	}
	if err := json.Unmarshal(req.Args, &at); err != nil {
		return stage.Reply{}, err
	}
	if at.Stage != "" { // from here on, the owner is the stage's id
		id, err := stageID(stagePane(req.Owner), at.Stage)
		if err != nil {
			return stage.Reply{}, err
		}
		req.Owner = id
	}
	if req.Tool == "stage_ask_user" {
		var args struct {
			Message string `json:"message"`
		}
		if err := json.Unmarshal(req.Args, &args); err != nil {
			return stage.Reply{}, err
		}
		news, err := a.stageAsk(ctx, req.Owner, strings.TrimSpace(args.Message))
		if err != nil {
			return stage.Reply{}, err
		}
		rep, err := a.stageCall(ctx, stage.Request{Owner: req.Owner, Tool: "stage_look"})
		rep.Text = news + rep.Text
		return rep, err
	}
	if req.Tool == "stage_secrets" {
		text, err := a.listSecrets(req.Owner)
		return stage.Reply{Text: text}, err
	}
	turn, err := a.claudesTurn(req.Owner)
	if err != nil {
		return stage.Reply{}, err
	}
	start := time.Now()
	rep, err := a.stageTool(turn, req)
	rep.Text = a.hideSecrets(req.Owner, rep.Text)
	if err != nil {
		err = errors.New(a.hideSecrets(req.Owner, err.Error()))
		if turn.Err() == nil && (req.Tool == "stage_open" || req.Tool == "stage_act") {
			a.recordNote(req.Owner, "That failed: "+shorten(err.Error(), 300), true)
		}
	}
	if turn.Err() != nil {
		// Whatever was seen may be the user's doing.
		return stage.Reply{}, fmt.Errorf("%w. What you were doing was cut short", errStageTaken)
	}
	if err == nil && len(rep.PNG) > 0 {
		if b, ok := a.Stage(req.Owner).(interface{ Blank() bool }); !ok || !b.Blank() {
			a.checks.sawStage(stagePane(req.Owner), start)
		}
		rep.Text = a.stageNews(req.Owner) + rep.Text
	}
	if err == nil {
		rep.Text = a.whichStage(req.Owner) + rep.Text
	}
	return rep, err
}

func (a *App) stageTool(turn context.Context, req stage.Request) (stage.Reply, error) {
	if req.Tool == "stage_open" {
		return a.stageOpen(req)
	}
	if req.Tool == "stage_close" {
		a.StageClose(req.Owner)
		return stage.Reply{Text: "The stage is closed."}, nil
	}
	s := a.Stage(req.Owner)
	if s == nil {
		return stage.Reply{}, a.noStage(req.Owner)
	}
	switch req.Tool {
	case "stage_look":
		var args struct {
			Region   []int `json:"region"`
			Elements bool  `json:"elements"`
		}
		if err := json.Unmarshal(req.Args, &args); err != nil {
			return stage.Reply{}, err
		}
		var region image.Rectangle
		if args.Region != nil {
			r := args.Region
			if len(r) != 4 || r[2] <= 0 || r[3] <= 0 {
				return stage.Reply{}, errors.New("region is [x, y, width, height]")
			}
			region = image.Rect(r[0], r[1], r[0]+r[2], r[1]+r[3])
		}
		seen := StageMoment{What: "Claude looked at the screen", Area: region}
		if !region.Empty() {
			seen.What = "Claude looked closely at a part of the screen"
		}
		rep, err := a.stageView(turn, req.Owner, s, region, seen)
		if err == nil && args.Elements {
			list, err := s.Elements()
			if err != nil {
				list = err.Error() // the screenshot is still of use
			}
			rep.Text += "\n" + list
		}
		return rep, err
	case "stage_act":
		var args struct {
			Steps []stage.Step `json:"steps"`
		}
		if err := json.Unmarshal(req.Args, &args); err != nil {
			return stage.Reply{}, err
		}
		private, err := a.fillSecrets(req.Owner, args.Steps)
		if err != nil {
			return stage.Reply{}, err
		}
		err = s.Act(stage.WatchSteps(turn, func(st stage.Step) {
			a.recordStep(turn, req.Owner, s, st)
		}), args.Steps)
		if private {
			s.LetGo() // it may have gone by way of the clipboard
		}
		if err != nil {
			return stage.Reply{}, err
		}
		return a.stageView(turn, req.Owner, s, image.Rectangle{}, StageMoment{What: "What Claude saw after that"})
	case "stage_logs":
		args := struct {
			Lines int `json:"lines"`
		}{100}
		if err := json.Unmarshal(req.Args, &args); err != nil {
			return stage.Reply{}, err
		}
		out := s.Logs(max(1, min(args.Lines, 1000)))
		if out == "" {
			out = "(no output)"
		}
		return stage.Reply{Text: s.Status() + "\n\n" + out}, nil
	}
	return stage.Reply{}, fmt.Errorf("unknown tool %q", req.Tool)
}

// stageView is a screenshot plus what a screenshot doesn't show. It is recorded
// as seen.
func (a *App) stageView(turn context.Context, owner string, s stage.Stage, region image.Rectangle, seen StageMoment) (stage.Reply, error) {
	f, settled, err := s.Look()
	if err != nil {
		return stage.Reply{}, err
	}
	a.record(turn, owner, f, seen)
	png, err := s.Zoom(f, region)
	if err != nil {
		return stage.Reply{}, err
	}
	text := s.Status()
	if !settled {
		text += "\nThe screen was still changing when this was taken."
	}
	if out := s.NewLogs(15); out != "" {
		if len(out) > 3000 {
			out = "…" + out[len(out)-3000:]
		}
		text += "\nNew output from the app:\n" + out
	}
	return stage.Reply{Text: text, PNG: png}, nil
}

func (a *App) stageOpen(req stage.Request) (stage.Reply, error) {
	var args struct {
		Command string `json:"command"`
		URL     string `json:"url"`
		Dark    bool   `json:"dark"`
		Cwd     string `json:"cwd"`
		Width   int    `json:"width"`
		Height  int    `json:"height"`
		Timeout int    `json:"timeout_seconds"`
		Android string `json:"android"`
		Keep    bool   `json:"keep_changes"`
	}
	if err := json.Unmarshal(req.Args, &args); err != nil {
		return stage.Reply{}, err
	}
	if args.Cwd == "" {
		args.Cwd = req.Dir
	} else if !filepath.IsAbs(args.Cwd) {
		args.Cwd = filepath.Join(req.Dir, args.Cwd)
	}

	h := &a.stages
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	h.mu.Lock()
	if h.closing {
		h.mu.Unlock()
		return stage.Reply{}, errors.New("Tiramisu is closing")
	}
	if h.opening[req.Owner] != nil {
		h.mu.Unlock()
		return stage.Reply{}, errors.New("a stage is already being opened")
	}
	if ids := h.ofPane(stagePane(req.Owner)); len(ids) >= maxStages && h.open[req.Owner] == nil {
		h.mu.Unlock()
		return stage.Reply{}, fmt.Errorf("%d stages are open already: close one with stage_close first", len(ids))
	}
	if h.opening == nil {
		h.opening, h.open = map[string]context.CancelFunc{}, map[string]*ownedStage{}
	}
	h.opening[req.Owner] = cancel
	h.ending.Add(1) // shutdown waits for this open to finish or unwind
	old := h.open[req.Owner]
	h.mu.Unlock()
	defer h.ending.Done()

	own := old
	session, _, err := a.ownerSecrets(req.Owner)
	if err != nil {
		log.Printf("[secrets] %v", err) // the app may well do without
	}
	req.Env = append(req.Env, a.SecretEnv(session, false)...)
	opts := stage.Options{
		Command: args.Command, URL: args.URL, Dark: args.Dark, WorkDir: args.Cwd, Env: req.Env,
		Width: args.Width, Height: args.Height, AVD: args.Android, Keep: args.Keep,
		Timeout: time.Duration(args.Timeout) * time.Second,
		OnProcess: func(pid int) {
			if sc := isolateChild("stage", req.Owner, pid); sc != "" {
				h.mu.Lock()
				own.scopes = append(own.scopes, sc)
				h.mu.Unlock()
			}
		},
	}
	if old != nil {
		if done, err := stage.Rerun(ctx, old.Stage, opts); done || err != nil {
			h.mu.Lock()
			delete(h.opening, req.Owner)
			h.mu.Unlock()
			if err != nil {
				return stage.Reply{}, err
			}
			a.safeEmit("stage:opened", req.Owner)
			return a.openedView(req.Owner, old)
		}
		old.Close()
	}
	own = &ownedStage{}
	s, err := stage.Open(ctx, opts)
	h.mu.Lock()
	delete(h.opening, req.Owner)
	aborted := ctx.Err() != nil
	if err == nil && !aborted {
		own.Stage = s
		h.open[req.Owner] = own
		h.ending.Add(1)
		go a.reapStage(req.Owner, own)
	}
	h.mu.Unlock()
	if err != nil || aborted {
		if s != nil {
			s.Close()
		}
		releaseStageScopes(own.scopes)
		if err == nil {
			err = errors.New("the stage was closed while it was opening")
		}
		return stage.Reply{}, err
	}
	a.safeEmit("stage:opened", req.Owner)
	return a.openedView(req.Owner, s)
}

// openedView shows Claude what it has just opened, unless the user takes it
// over first.
func (a *App) openedView(owner string, s stage.Stage) (stage.Reply, error) {
	a.startReplay(owner)
	turn, err := a.claudesTurn(owner)
	if err != nil {
		return stage.Reply{}, err
	}
	rep, err := a.stageView(turn, owner, s, image.Rectangle{}, StageMoment{What: "Opened " + shorten(s.Title(), 100), Start: true})
	if turn.Err() != nil {
		return stage.Reply{}, errStageTaken
	}
	return rep, err
}

// reapStage tidies up after a stage, whatever ended it.
func (a *App) reapStage(owner string, s *ownedStage) {
	h := &a.stages
	defer h.ending.Done()
	<-s.Done()
	h.mu.Lock()
	if h.open[owner] == s {
		delete(h.open, owner)
		if h.opening[owner] == nil { // else it is being replaced
			h.note(owner, "The app has ended", false)
		}
	}
	scopes := s.scopes
	h.mu.Unlock()
	releaseStageScopes(scopes)
}

func releaseStageScopes(scopes []string) {
	for _, sc := range scopes {
		killScope(sc)
		releaseScope(sc)
	}
}

// Stage returns an open stage by its id, or nil.
func (a *App) Stage(owner string) stage.Stage {
	a.stages.mu.Lock()
	defer a.stages.mu.Unlock()
	if s := a.stages.open[owner]; s != nil {
		return s.Stage
	}
	return nil
}

// StageClose ends a stage, if it is open, without waiting for it.
func (a *App) StageClose(owner string) {
	h := &a.stages
	h.mu.Lock()
	defer h.mu.Unlock()
	if cancel := h.opening[owner]; cancel != nil {
		cancel()
	}
	if s := h.open[owner]; s != nil {
		delete(h.open, owner)
		h.note(owner, "The app was closed", false)
		go s.Close() // reapStage does the rest
	}
}

// closeStages ends every stage and waits until they are gone.
func (a *App) closeStages() {
	h := &a.stages
	h.mu.Lock()
	h.closing = true
	if h.listener != nil {
		h.listener.Close()
		os.RemoveAll(h.dir)
	}
	for _, cancel := range h.opening {
		cancel()
	}
	for owner, s := range h.open {
		delete(h.open, owner)
		go s.Close()
	}
	h.mu.Unlock()
	h.ending.Wait()
}
