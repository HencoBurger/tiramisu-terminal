package ui

import (
	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/canvas"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/widget"
)

// newFileTree builds a lazy directory tree rooted at root. Selecting a file
// calls onOpen(path). Directory contents load on demand via App.ListDirectory,
// which already hides dotfiles and sorts dirs-first.
func (u *UI) newFileTree(root string, onOpen func(path string)) *widget.Tree {
	isBranch := func(id widget.TreeNodeID) bool {
		if id == "" {
			return true
		}
		return u.isDir(id)
	}
	childUIDs := func(id widget.TreeNodeID) []widget.TreeNodeID {
		dir := id
		if dir == "" {
			dir = root
		}
		entries, err := u.app.ListDirectory(dir)
		if err != nil {
			return nil
		}
		ids := make([]widget.TreeNodeID, 0, len(entries))
		for _, e := range entries {
			ids = append(ids, e.Path)
			u.cacheDir(e.Path, e.IsDir)
		}
		return ids
	}
	create := func(branch bool) fyne.CanvasObject {
		img := canvas.NewImageFromResource(nil)
		img.FillMode = canvas.ImageFillContain
		img.SetMinSize(fyne.NewSize(16, 16))
		return container.NewHBox(img, widget.NewLabel("placeholder-name"))
	}
	var tree *widget.Tree
	update := func(id widget.TreeNodeID, branch bool, o fyne.CanvasObject) {
		row := o.(*fyne.Container)
		img := row.Objects[0].(*canvas.Image)
		lbl := row.Objects[1].(*widget.Label)
		lbl.SetText(baseName(id))
		open := branch && tree != nil && tree.IsBranchOpen(id)
		img.Resource = nodeIcon(baseName(id), branch, open)
		img.Refresh()
	}
	tree = widget.NewTree(childUIDs, isBranch, create, update)
	tree.OnSelected = func(id widget.TreeNodeID) {
		if id == "" {
			return
		}
		// Clicking anywhere on a folder row toggles it open/closed (not just the
		// disclosure area); clicking a file opens it.
		if u.isDir(id) {
			if tree.IsBranchOpen(id) {
				tree.CloseBranch(id)
			} else {
				tree.OpenBranch(id)
			}
			tree.Unselect(id) // don't leave the folder highlighted
			return
		}
		onOpen(id)
	}
	return tree
}

// dirCache memoizes whether a path is a directory (populated while listing).
func (u *UI) cacheDir(path string, isDir bool) {
	u.mu.Lock()
	if u.dirCache == nil {
		u.dirCache = map[string]bool{}
	}
	u.dirCache[path] = isDir
	u.mu.Unlock()
}

func (u *UI) isDir(path string) bool {
	u.mu.Lock()
	v := u.dirCache[path]
	u.mu.Unlock()
	return v
}

func baseName(p string) string {
	for i := len(p) - 1; i >= 0; i-- {
		if p[i] == '/' {
			return p[i+1:]
		}
	}
	return p
}
