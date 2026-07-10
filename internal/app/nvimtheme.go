package app

import (
	_ "embed"
	"os"
	"path/filepath"
)

// codedark is the bundled VSCode Dark+ colorscheme (tomasiser/vim-code-dark,
// MIT — see internal/app/nvimtheme/LICENSE.md). The editor applies it so nvim
// looks like VSCode out of the box, without touching the user's nvim config.
//
//go:embed nvimtheme/codedark.vim
var codedarkVim string

// EditorThemeName is the colorscheme the editor applies when the user hasn't
// set their own (see NvimClient.ApplyColorscheme).
const EditorThemeName = "codedark"

// EnsureEditorTheme writes the bundled colorscheme to a runtimepath directory
// under the config dir and returns that directory (for nvim's 'runtimepath').
// Returns "" if it can't be written — callers then skip theming.
func (a *App) EnsureEditorTheme() string {
	dir, err := a.configDir()
	if err != nil {
		return ""
	}
	rtp := filepath.Join(dir, "nvim")
	colors := filepath.Join(rtp, "colors")
	if err := os.MkdirAll(colors, 0755); err != nil {
		return ""
	}
	if err := os.WriteFile(filepath.Join(colors, EditorThemeName+".vim"), []byte(codedarkVim), 0644); err != nil {
		return ""
	}
	return rtp
}
