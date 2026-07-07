package main

import (
	"log"
	"path/filepath"
	"sync"
	"time"

	"github.com/fsnotify/fsnotify"
)

// fileChangeDebounce coalesces bursts of writes to the same file (editors and
// tools often write a file several times in quick succession) into one event.
const fileChangeDebounce = 120 * time.Millisecond

// fileWatcher watches the directories that contain the editor's open files and
// emits "editor:file-changed" events when one of those files changes on disk.
//
// It watches the parent directories rather than the files themselves so it
// survives atomic saves (write-to-temp-then-rename), which replace a file's
// inode and would silently break a watch registered on the file directly.
//
// Paths are tracked per editor tab so multiple IDE tabs in the same window can
// each register their open files independently; the set of directories actually
// watched is the union, reference-counted so removing one tab's files never
// stops watching a directory another tab still needs.
type fileWatcher struct {
	mu     sync.Mutex
	w      *fsnotify.Watcher
	byTab  map[string]map[string]bool // tabID -> set of watched file paths
	files  map[string]int             // file path -> refcount across tabs
	dirs   map[string]int             // directory -> refcount of watched files in it
	timers map[string]*time.Timer     // file path -> pending debounce timer
	emit   func(path string)
	closed bool
}

// newFileWatcher creates a watcher and starts its event loop. emit is called
// (from a debounce goroutine) with the absolute path of each changed file.
func newFileWatcher(emit func(path string)) (*fileWatcher, error) {
	w, err := fsnotify.NewWatcher()
	if err != nil {
		return nil, err
	}
	fw := &fileWatcher{
		w:      w,
		byTab:  make(map[string]map[string]bool),
		files:  make(map[string]int),
		dirs:   make(map[string]int),
		timers: make(map[string]*time.Timer),
		emit:   emit,
	}
	go fw.loop()
	return fw, nil
}

// setTab replaces the set of files watched on behalf of tabID with exactly
// paths, adjusting directory watches by reference count. Passing an empty slice
// removes the tab entirely.
func (fw *fileWatcher) setTab(tabID string, paths []string) {
	fw.mu.Lock()
	defer fw.mu.Unlock()
	if fw.closed {
		return
	}

	next := make(map[string]bool, len(paths))
	for _, p := range paths {
		if abs, err := filepath.Abs(p); err == nil {
			next[abs] = true
		}
	}

	prev := fw.byTab[tabID]
	// Remove files this tab no longer references.
	for p := range prev {
		if !next[p] {
			fw.derefFile(p)
		}
	}
	// Add files newly referenced by this tab.
	for p := range next {
		if !prev[p] {
			fw.refFile(p)
		}
	}

	if len(next) == 0 {
		delete(fw.byTab, tabID)
	} else {
		fw.byTab[tabID] = next
	}
}

// refFile increments a file's refcount and starts watching its directory if
// this is the first file we care about in that directory. Caller holds fw.mu.
func (fw *fileWatcher) refFile(path string) {
	fw.files[path]++
	dir := filepath.Dir(path)
	if fw.dirs[dir] == 0 {
		if err := fw.w.Add(dir); err != nil {
			log.Printf("watcher: failed to watch %s: %v", dir, err)
			// Leave dirs[dir] at 0 so a later file in the same dir retries.
			fw.files[path]-- // undo; nothing is actually being watched
			return
		}
	}
	fw.dirs[dir]++
}

// derefFile decrements a file's refcount and stops watching its directory once
// no watched files remain in it. Caller holds fw.mu.
func (fw *fileWatcher) derefFile(path string) {
	if fw.files[path] == 0 {
		return
	}
	fw.files[path]--
	if fw.files[path] == 0 {
		delete(fw.files, path)
	}
	dir := filepath.Dir(path)
	if fw.dirs[dir] == 0 {
		return
	}
	fw.dirs[dir]--
	if fw.dirs[dir] == 0 {
		delete(fw.dirs, dir)
		_ = fw.w.Remove(dir)
	}
	if t := fw.timers[path]; t != nil {
		t.Stop()
		delete(fw.timers, path)
	}
}

// loop reads fsnotify events until the watcher is closed.
func (fw *fileWatcher) loop() {
	for {
		select {
		case ev, ok := <-fw.w.Events:
			if !ok {
				return
			}
			// Ignore pure chmod/attribute changes — content didn't change.
			if ev.Op&(fsnotify.Write|fsnotify.Create|fsnotify.Rename|fsnotify.Remove) == 0 {
				continue
			}
			fw.onEvent(ev.Name)
		case err, ok := <-fw.w.Errors:
			if !ok {
				return
			}
			log.Printf("watcher error: %v", err)
		}
	}
}

// onEvent debounces a change to a watched file and emits after the quiet period.
func (fw *fileWatcher) onEvent(path string) {
	abs, err := filepath.Abs(path)
	if err != nil {
		abs = path
	}
	fw.mu.Lock()
	defer fw.mu.Unlock()
	if fw.closed || fw.files[abs] == 0 {
		return // not a file we're tracking
	}
	if t := fw.timers[abs]; t != nil {
		t.Reset(fileChangeDebounce)
		return
	}
	fw.timers[abs] = time.AfterFunc(fileChangeDebounce, func() {
		fw.mu.Lock()
		delete(fw.timers, abs)
		still := fw.files[abs] > 0 && !fw.closed
		fw.mu.Unlock()
		if still {
			fw.emit(abs)
		}
	})
}

// close stops the watcher and all pending debounce timers.
func (fw *fileWatcher) close() {
	fw.mu.Lock()
	if fw.closed {
		fw.mu.Unlock()
		return
	}
	fw.closed = true
	for _, t := range fw.timers {
		t.Stop()
	}
	fw.timers = nil
	fw.mu.Unlock()
	_ = fw.w.Close()
}
