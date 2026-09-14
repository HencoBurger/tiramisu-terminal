package app

import (
	"archive/tar"
	"compress/gzip"
	"embed"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
)

// pluginArchives holds the bundled Neovim plugin sources, one gzipped tarball
// per plugin, embedded directly into the binary. They're extracted to the app's
// nvim runtime dir on the first editor launch — no git, no network, no download
// wait when opening the editor. Regenerate a tarball to bump a pin (see the
// commit SHAs on each editorPlugin below):
//
//	d=$(mktemp -d); cd $d && git init -q && git remote add origin <url> \
//	  && git fetch --depth 1 -q origin <sha> && git checkout -q FETCH_HEAD \
//	  && rm -rf .git .github tests spec test scripts \
//	  && tar --sort=name --owner=0 --group=0 --numeric-owner -czf <name>.tar.gz .
//
//go:embed nvimplugins/*.tar.gz
var pluginArchives embed.FS

// editorPlugin is a bundled Neovim plugin. SHA/URL are provenance only (the
// pinned commit each tarball was built from); the runtime reads Name to find
// nvimplugins/<Name>.tar.gz. Pins target Neovim 0.9.x — telescope dropped 0.9
// after v0.1.9, so newer tags would break the 0.9.5 baseline. nvim-web-devicons
// supplies the per-file-type Nerd Font icons neo-tree/telescope show; the GUI
// renders them via the Symbols Nerd Font bundled in internal/ui/fonts.
type editorPlugin struct {
	Name string // directory name under pack/tiramisu/start (and archive stem)
	URL  string
	SHA  string
}

var editorPlugins = []editorPlugin{
	{"plenary.nvim", "https://github.com/nvim-lua/plenary.nvim", "74b06c6c75e4eeb3108ec01852001636d85a932b"},
	{"nui.nvim", "https://github.com/MunifTanjim/nui.nvim", "f535005e6ad1016383f24e39559833759453564e"},
	{"nvim-web-devicons", "https://github.com/nvim-tree/nvim-web-devicons", "5f032a85be210cd1c6ac98861eb3b187ff3bd5eb"},
	{"neo-tree.nvim", "https://github.com/nvim-neo-tree/neo-tree.nvim", "83e7a2982fd12b9c3d35bc39dd5877cd91a02a61"},
	{"telescope.nvim", "https://github.com/nvim-telescope/telescope.nvim", "84b9ba066d1860f7a586ce9cd732fd6c4f77d1d9"},
}

// EnsureEditorPlugins extracts any missing bundled plugins into
// <configDir>/nvim/pack/tiramisu/start/<name> (the same nvim runtime root the
// theme uses) and returns that root plus the names of every plugin now present.
//
// Everything ships inside the binary, so this is a fast local extraction with no
// network — the editor never waits on a download. It is safe to call from
// multiple editor tabs concurrently (serialized by pluginMu) and no-ops once
// everything is on disk. progress (may be nil) is called with a short status
// line per plugin as it extracts. On a partial failure it returns the plugins it
// did manage to install alongside the error, so the caller can enable what's
// there.
func (a *App) EnsureEditorPlugins(progress func(string)) (root string, names []string, err error) {
	a.pluginMu.Lock()
	defer a.pluginMu.Unlock()

	dir, err := a.configDir()
	if err != nil {
		return "", nil, err
	}
	root = filepath.Join(dir, "nvim")
	startDir := filepath.Join(root, "pack", "tiramisu", "start")
	if err := os.MkdirAll(startDir, 0755); err != nil {
		return "", nil, err
	}

	for _, p := range editorPlugins {
		dest := filepath.Join(startDir, p.Name)
		if dirNonEmpty(dest) {
			names = append(names, p.Name)
			continue
		}
		if progress != nil {
			progress("Installing " + p.Name + "…")
		}
		if xerr := extractPlugin(p.Name, dest); xerr != nil {
			return root, names, fmt.Errorf("install %s: %w", p.Name, xerr)
		}
		names = append(names, p.Name)
	}
	return root, names, nil
}

// extractPlugin unpacks the embedded nvimplugins/<name>.tar.gz into dest. It
// builds in a sibling ".tmp" dir and renames on success so a crash mid-extract
// never leaves a half-populated dir that dirNonEmpty would treat as installed.
func extractPlugin(name, dest string) error {
	f, err := pluginArchives.Open("nvimplugins/" + name + ".tar.gz")
	if err != nil {
		return err
	}
	defer f.Close()
	gz, err := gzip.NewReader(f)
	if err != nil {
		return err
	}
	defer gz.Close()

	tmp := dest + ".tmp"
	if err := os.RemoveAll(tmp); err != nil {
		return err
	}
	if err := os.MkdirAll(tmp, 0755); err != nil {
		return err
	}

	tr := tar.NewReader(gz)
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			_ = os.RemoveAll(tmp)
			return err
		}
		// Guard against path traversal from a malformed archive.
		clean := filepath.Clean(hdr.Name)
		if clean == ".." || strings.HasPrefix(clean, ".."+string(os.PathSeparator)) || filepath.IsAbs(clean) {
			_ = os.RemoveAll(tmp)
			return fmt.Errorf("unsafe path %q in %s archive", hdr.Name, name)
		}
		target := filepath.Join(tmp, clean)
		switch hdr.Typeflag {
		case tar.TypeDir:
			if err := os.MkdirAll(target, 0755); err != nil {
				_ = os.RemoveAll(tmp)
				return err
			}
		case tar.TypeReg:
			if err := os.MkdirAll(filepath.Dir(target), 0755); err != nil {
				_ = os.RemoveAll(tmp)
				return err
			}
			out, err := os.OpenFile(target, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0644)
			if err != nil {
				_ = os.RemoveAll(tmp)
				return err
			}
			if _, err := io.Copy(out, tr); err != nil {
				out.Close()
				_ = os.RemoveAll(tmp)
				return err
			}
			out.Close()
		default:
			// Skip symlinks/devices/etc. — the bundled plugins are plain files.
		}
	}

	if err := os.Rename(tmp, dest); err != nil {
		_ = os.RemoveAll(tmp)
		return err
	}
	return nil
}

// dirNonEmpty reports whether path is a directory with at least one entry.
func dirNonEmpty(path string) bool {
	f, err := os.Open(path)
	if err != nil {
		return false
	}
	defer f.Close()
	names, _ := f.Readdirnames(1)
	return len(names) > 0
}
