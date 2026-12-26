package app

import (
	"errors"
	"fmt"
	"slices"
	"strings"
)

// A terminal can have several stages, told apart by a name that Claude gives.
// Everything about a stage is kept under its id: that of the terminal pane for
// the one without a name, else "<pane>#<name>".

const maxStages = 4 // per terminal

// mainStage is what Claude can call the one without a name.
const mainStage = "main"

func stageID(pane, name string) (string, error) {
	name = strings.ToLower(strings.TrimSpace(name))
	if name == "" || name == mainStage {
		return pane, nil
	}
	if len(name) > 24 || strings.ContainsFunc(name, func(r rune) bool {
		return !(r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || r == '-' || r == '_' || r == ' ')
	}) {
		return "", errors.New("a stage's name is up to 24 letters, digits, spaces, - and _")
	}
	return pane + "#" + name, nil
}

// StageName is the name of a stage, or "" for the one without.
func StageName(id string) string {
	_, name, _ := strings.Cut(id, "#")
	return name
}

func stagePane(id string) string {
	pane, _, _ := strings.Cut(id, "#")
	return pane
}

// ofPane returns the ids of a terminal's stages, also those being opened.
// Called with h.mu held.
func (h *stageHost) ofPane(pane string) []string {
	var ids []string
	for id := range h.open {
		if stagePane(id) == pane {
			ids = append(ids, id)
		}
	}
	for id := range h.opening {
		if stagePane(id) == pane && h.open[id] == nil {
			ids = append(ids, id)
		}
	}
	slices.Sort(ids)
	return ids
}

// otherStages lists the terminal's open stages but one, for Claude; "" if there
// are none.
func (a *App) otherStages(id string) string {
	a.stages.mu.Lock()
	defer a.stages.mu.Unlock()
	var names []string
	for _, other := range a.stages.ofPane(stagePane(id)) {
		if other != id {
			names = append(names, orMain(StageName(other)))
		}
	}
	return strings.Join(names, ", ")
}

func orMain(name string) string {
	if name == "" {
		return mainStage
	}
	return name
}

// whichStage tells Claude what stage a reply is about, if there is any doubt.
func (a *App) whichStage(id string) string {
	others := a.otherStages(id)
	if others != "" {
		return fmt.Sprintf("Stage %q (also open: %s)\n", orMain(StageName(id)), others)
	}
	if name := StageName(id); name != "" {
		return fmt.Sprintf("Stage %q\n", name)
	}
	return ""
}

func (a *App) noStage(id string) error {
	others := a.otherStages(id)
	switch name := StageName(id); {
	case others != "":
		return fmt.Errorf("no stage is open by the name %q; there is: %s. Give its name in stage, or call stage_open first", orMain(name), others)
	case name != "":
		return fmt.Errorf("no stage is open by the name %q: call stage_open first", name)
	}
	return errors.New("no stage is open: call stage_open first")
}

// stagesClose ends all stages of a terminal pane.
func (a *App) stagesClose(pane string) {
	a.stages.mu.Lock()
	ids := a.stages.ofPane(pane)
	a.stages.mu.Unlock()
	for _, id := range ids {
		a.StageClose(id)
	}
}
