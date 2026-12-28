package app

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"tiramisu/internal/stage"
)

// StageScreenshot saves a picture of a terminal's stage among the user's
// pictures, and copies it if it can. It doesn't matter whose turn it is.
func (a *App) StageScreenshot(owner string) (path string, copied bool, err error) {
	s := a.Stage(owner)
	if s == nil {
		return "", false, errors.New("no app is running on the stage")
	}
	data, err := stage.Screenshot(s)
	if err != nil {
		return "", false, err
	}
	return SaveScreenshot(data)
}

// SaveScreenshot does that with a picture there is already, a PNG.
func SaveScreenshot(data []byte) (path string, copied bool, err error) {
	dir := filepath.Join(picturesDir(), "Tiramisu")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", false, err
	}
	path = filepath.Join(dir, "Stage "+time.Now().Format("2006-01-02 15.04.05.000")+".png")
	if err := os.WriteFile(path, data, 0o600); err != nil {
		return "", false, err
	}
	return path, copyPNG(data), nil
}

func picturesDir() string {
	home, _ := os.UserHomeDir()
	// It answers with the home folder if there is none for pictures.
	if out, err := exec.Command("xdg-user-dir", "PICTURES").Output(); err == nil {
		if d := strings.TrimSpace(string(out)); filepath.IsAbs(d) && filepath.Clean(d) != filepath.Clean(home) {
			return d
		}
	}
	return filepath.Join(home, "Pictures")
}

// copyPNG puts a picture on the clipboard. A variable for tests, which must
// leave the user's alone.
var copyPNG = func(data []byte) bool {
	tools := [][]string{{"xclip", "-selection", "clipboard", "-t", "image/png", "-i"}}
	if os.Getenv("WAYLAND_DISPLAY") != "" {
		tools = append([][]string{{"wl-copy", "--type", "image/png"}}, tools...)
	}
	for _, t := range tools {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		cmd := exec.CommandContext(ctx, t[0], t[1:]...)
		cmd.Stdin = bytes.NewReader(data)
		err := cmd.Run() // the tool stays behind on its own to serve the picture
		cancel()
		if err == nil {
			return true
		}
	}
	return false
}
