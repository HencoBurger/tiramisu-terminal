package ui

import (
	"embed"
	"strings"
	"sync"

	"fyne.io/fyne/v2"
)

// Vendored material-icon-theme SVGs (restored from the old web frontend) give
// the file tree colored, type-scannable icons.
//
//go:embed fileicons/*.svg
var fileIconFS embed.FS

var (
	iconOnce  sync.Once
	iconCache map[string]fyne.Resource
)

func loadIcon(name string) fyne.Resource {
	iconOnce.Do(func() {
		iconCache = map[string]fyne.Resource{}
		entries, _ := fileIconFS.ReadDir("fileicons")
		for _, e := range entries {
			data, err := fileIconFS.ReadFile("fileicons/" + e.Name())
			if err != nil {
				continue
			}
			key := strings.TrimSuffix(e.Name(), ".svg")
			iconCache[key] = fyne.NewStaticResource(e.Name(), data)
		}
	})
	if r, ok := iconCache[name]; ok {
		return r
	}
	return iconCache["file"]
}

// Exact filename → icon (lowercased).
var iconByName = map[string]string{
	"go.mod": "go-mod", "go.sum": "go-mod",
	"package.json": "nodejs", "package-lock.json": "nodejs",
	"tsconfig.json": "tsconfig", "tsconfig.node.json": "tsconfig",
	"vite.config.ts": "vite", "vite.config.js": "vite",
	"dockerfile": "docker",
	".gitignore": "git", ".gitattributes": "git",
	"license": "certificate", "license.md": "certificate",
	"go.work": "go-mod", "makefile": "settings",
}

// Extension → icon.
var iconByExt = map[string]string{
	"go": "go", "mod": "go-mod",
	"ts": "typescript", "d.ts": "typescript-def", "tsx": "react_ts",
	"js": "javascript", "mjs": "javascript", "cjs": "javascript", "jsx": "javascript",
	"vue": "vue", "json": "json",
	"md": "markdown", "markdown": "markdown",
	"yml": "yaml", "yaml": "yaml", "toml": "toml",
	"html": "html", "htm": "html", "css": "css",
	"scss": "sass", "sass": "sass",
	"py": "python", "rs": "rust",
	"sh": "console", "bash": "console", "zsh": "console",
	"lock": "lock",
	"exe":  "exe", "dll": "exe", "so": "exe",
	"sql": "database", "db": "database",
	"png": "image", "jpg": "image", "jpeg": "image", "gif": "image",
	"svg": "image", "webp": "image", "ico": "image",
	"xml": "xml", "txt": "document", "log": "document",
	"ini": "settings", "conf": "settings", "cfg": "settings", "env": "settings",
}

// nodeIcon returns the icon resource for a tree node: an (open or closed)
// folder icon for directories, otherwise a by-name / by-extension match
// (falling back to a generic file icon).
func nodeIcon(name string, isDir, open bool) fyne.Resource {
	if isDir {
		return loadIcon(folderIconName(name, open))
	}
	lower := strings.ToLower(name)
	if key, ok := iconByName[lower]; ok {
		return loadIcon(key)
	}
	parts := strings.Split(lower, ".")
	if len(parts) > 2 {
		if key, ok := iconByExt[strings.Join(parts[len(parts)-2:], ".")]; ok {
			return loadIcon(key)
		}
	}
	if len(parts) > 1 {
		if key, ok := iconByExt[parts[len(parts)-1]]; ok {
			return loadIcon(key)
		}
	}
	return loadIcon("file")
}

// folderIconName gives a few well-known folders a themed icon, with an -open
// variant when the branch is expanded.
func folderIconName(name string, open bool) string {
	base := "folder"
	switch strings.ToLower(name) {
	case ".git":
		base = "folder-git"
	case "node_modules":
		base = "folder-node"
	case "src", "internal", "cmd", "pkg", "lib":
		base = "folder-src"
	case "dist", "build", "out", "bin":
		base = "folder-dist"
	}
	if open {
		return base + "-open"
	}
	return base
}
