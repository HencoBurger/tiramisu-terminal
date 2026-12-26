//go:build linux

package app

import (
	"context"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/godbus/dbus/v5"
)

// Memory-pressure isolation.
//
// systemd-oomd relieves memory pressure by killing a whole cgroup, never a
// single process. A desktop launcher puts Tiramisu and everything it spawns in
// ONE scope, so a window with a dozen `claude` tabs is the largest candidate and
// loses every tab (and the UI) in a single kill.
//
// Two measures, both through the systemd user manager over the session bus:
//
//   - each tab's child process gets its own transient scope, so oomd's victim is
//     one tab instead of the window;
//   - the UI process moves into its own scope marked ManagedOOMPreference=avoid,
//     so it is the last thing oomd picks and survives to show the dead tab.
//
// Everything here is best effort: with no systemd user manager (or with
// TIRAMISU_NO_SCOPES=1) processes simply stay in the cgroup they started in.

const scopeCallTimeout = 2 * time.Second

type scopeProp struct {
	Name  string
	Value dbus.Variant
}

type scopeAux struct {
	Name  string
	Props []scopeProp
}

var scopes struct {
	mu       sync.Mutex
	conn     *dbus.Conn
	disabled bool
	// tabs records every live tab scope by name, for memory accounting.
	tabs map[string]*tabScope
}

// tabScope is one tab process's scope: who owns it and where its cgroup is.
type tabScope struct {
	owner string // tab id, or "<tab id>/<pane>" for a split pane
	pid   int    // the process the scope was created around
	dir   string // cgroup directory, resolved on first read
}

// scopeManager returns the systemd user manager, connecting on first use. After
// any failure it stays disabled so a broken bus costs one timeout, not one per
// tab.
func scopeManager() (dbus.BusObject, bool) {
	scopes.mu.Lock()
	defer scopes.mu.Unlock()
	if scopes.disabled {
		return nil, false
	}
	if scopes.conn == nil {
		if os.Getenv("TIRAMISU_NO_SCOPES") != "" {
			scopes.disabled = true
			return nil, false
		}
		// No context here: godbus ties the connection's lifetime to it.
		conn, err := dbus.ConnectSessionBus()
		if err != nil {
			log.Printf("[scope] no session bus, cgroup isolation off: %v", err)
			scopes.disabled = true
			return nil, false
		}
		scopes.conn = conn
	}
	return scopes.conn.Object("org.freedesktop.systemd1", "/org/freedesktop/systemd1"), true
}

func disableScopes(err error) {
	scopes.mu.Lock()
	defer scopes.mu.Unlock()
	if !scopes.disabled {
		log.Printf("[scope] systemd user manager unusable, cgroup isolation off: %v", err)
		scopes.disabled = true
	}
}

// startScope asks systemd to create the transient scope `name` and move pid
// into it. The move itself is an asynchronous systemd job; it normally lands
// within a few milliseconds.
func startScope(name, description string, pid int, extra ...scopeProp) error {
	mgr, ok := scopeManager()
	if !ok {
		return nil
	}
	props := []scopeProp{
		{"Description", dbus.MakeVariant(description)},
		{"Slice", dbus.MakeVariant("app.slice")},
		{"PIDs", dbus.MakeVariant([]uint32{uint32(pid)})},
	}
	props = append(props, extra...)

	ctx, cancel := context.WithTimeout(context.Background(), scopeCallTimeout)
	defer cancel()
	call := mgr.CallWithContext(ctx, "org.freedesktop.systemd1.Manager.StartTransientUnit", 0,
		name, "fail", props, []scopeAux{})
	if call.Err != nil {
		// A D-Bus error reply (e.g. the process already exited) is specific to
		// this call; anything else means the bus or manager is not usable.
		if _, isReply := call.Err.(dbus.Error); !isReply {
			disableScopes(call.Err)
		}
		return call.Err
	}
	return nil
}

// isolateChild moves a freshly started tab process (shell, claude, nvim) into
// its own scope and returns the scope's unit name ("" when isolation is off).
// Processes it forks afterwards inherit that scope. owner is the tab the
// process belongs to (see tabScope); "" leaves the scope out of the memory
// accounting.
func isolateChild(kind, owner string, pid int) string {
	if pid <= 0 {
		return ""
	}
	if _, ok := scopeManager(); !ok {
		return ""
	}
	// The UI pid keeps names apart across windows; a unit that failed (oom-kill)
	// lingers until releaseScope, so a bare child pid could collide on reuse.
	name := fmt.Sprintf("tiramisu-%s-%d-%d.scope", kind, os.Getpid(), pid)
	if err := startScope(name, "Tiramisu "+kind+" tab", pid); err != nil {
		log.Printf("[scope] %s: %v", name, err)
		return ""
	}
	if owner != "" {
		scopes.mu.Lock()
		if scopes.tabs == nil {
			scopes.tabs = map[string]*tabScope{}
		}
		scopes.tabs[name] = &tabScope{owner: owner, pid: pid}
		scopes.mu.Unlock()
	}
	return name
}

// tabsMemory sums the memory charged to the scopes of the given tabs (and
// their split panes), in bytes — everything each tab's process tree holds,
// page cache included. ok is false when none of them has a readable scope:
// isolation is off, or the tabs run no process.
func tabsMemory(tabIDs []string) (total int64, ok bool) {
	want := make(map[string]bool, len(tabIDs))
	for _, id := range tabIDs {
		want[id] = true
	}
	scopes.mu.Lock()
	type entry struct {
		name string
		s    tabScope
	}
	var hit []entry
	for name, s := range scopes.tabs {
		tab, _, _ := strings.Cut(stagePane(s.owner), "/")
		if want[tab] {
			hit = append(hit, entry{name, *s})
		}
	}
	scopes.mu.Unlock()

	for _, e := range hit {
		dir := e.s.dir
		if dir == "" {
			if dir = scopeDir(e.name, e.s.pid); dir == "" {
				continue // the move into the scope hasn't landed yet
			}
			scopes.mu.Lock()
			if s := scopes.tabs[e.name]; s != nil {
				s.dir = dir
			}
			scopes.mu.Unlock()
		}
		data, err := os.ReadFile(filepath.Join(dir, "memory.current"))
		if err != nil {
			continue
		}
		if n, err := strconv.ParseInt(strings.TrimSpace(string(data)), 10, 64); err == nil {
			total += n
			ok = true
		}
	}
	return total, ok
}

// scopeDir finds a scope's cgroup directory from the process it was created
// around, or "" while that process isn't in the scope (yet, or any more).
func scopeDir(scope string, pid int) string {
	data, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/cgroup")
	if err != nil {
		return ""
	}
	for _, line := range strings.Split(strings.TrimSpace(string(data)), "\n") {
		// cgroup v2: a single "0::<path>" line.
		if path, found := strings.CutPrefix(line, "0::"); found && strings.HasSuffix(path, "/"+scope) {
			return "/sys/fs/cgroup" + path
		}
	}
	return ""
}

// scopeOOMKilled reports whether the tab process that just exited was taken out
// by systemd-oomd. ps is its exit state, scope the name isolateChild returned.
//
// oomd SIGKILLs every process in the scope, so any other ending is ruled out
// without touching the bus. systemd records the cause on the unit a moment
// after the processes die, hence the short poll.
func scopeOOMKilled(scope string, ps *os.ProcessState) bool {
	if scope == "" || ps == nil {
		return false
	}
	ws, ok := ps.Sys().(syscall.WaitStatus)
	if !ok || !ws.Signaled() || ws.Signal() != syscall.SIGKILL {
		return false
	}
	mgr, ok := scopeManager()
	if !ok {
		return false
	}
	for deadline := time.Now().Add(2 * time.Second); ; time.Sleep(100 * time.Millisecond) {
		result, state, err := scopeResult(mgr, scope)
		if err != nil {
			return false // unit already gone: it ended cleanly
		}
		if result == "oom-kill" {
			return true
		}
		// Settled with another result, or still running past the deadline
		// (only the shell was killed; its children live on).
		if state == "inactive" || state == "failed" || time.Now().After(deadline) {
			return false
		}
	}
}

func scopeResult(mgr dbus.BusObject, scope string) (result, state string, err error) {
	ctx, cancel := context.WithTimeout(context.Background(), scopeCallTimeout)
	defer cancel()
	var path dbus.ObjectPath
	if err = mgr.CallWithContext(ctx, "org.freedesktop.systemd1.Manager.GetUnit", 0, scope).Store(&path); err != nil {
		return "", "", err
	}
	scopes.mu.Lock()
	unit := scopes.conn.Object("org.freedesktop.systemd1", path)
	scopes.mu.Unlock()
	get := func(iface, prop string) (string, error) {
		var v dbus.Variant
		if err := unit.CallWithContext(ctx, "org.freedesktop.DBus.Properties.Get", 0, iface, prop).Store(&v); err != nil {
			return "", err
		}
		s, _ := v.Value().(string)
		return s, nil
	}
	// State first: the two reads are not atomic, and a state that is already
	// final guarantees the result read after it is final too.
	if state, err = get("org.freedesktop.systemd1.Unit", "ActiveState"); err != nil {
		return "", "", err
	}
	result, err = get("org.freedesktop.systemd1.Scope", "Result")
	return result, state, err
}

// killScope ends whatever is still running in a scope.
func killScope(scope string) {
	mgr, ok := scopeManager()
	if scope == "" || !ok {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), scopeCallTimeout)
	defer cancel()
	// Errors are expected: a scope with nothing left in it is already gone.
	_ = mgr.CallWithContext(ctx, "org.freedesktop.systemd1.Manager.KillUnit", 0,
		scope, "all", int32(syscall.SIGKILL)).Err
}

// releaseScope forgets a finished tab scope. A scope that ended in failure
// (oom-kill) stays loaded so its result can be read; this lets systemd drop it.
func releaseScope(scope string) {
	if scope == "" {
		return
	}
	scopes.mu.Lock()
	delete(scopes.tabs, scope)
	scopes.mu.Unlock()
	mgr, ok := scopeManager()
	if !ok {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), scopeCallTimeout)
	defer cancel()
	// Errors are expected: a cleanly finished scope is already unloaded.
	_ = mgr.CallWithContext(ctx, "org.freedesktop.systemd1.Manager.ResetFailedUnit", 0, scope).Err
}

// isolateSelf moves the UI process into its own scope that oomd avoids. Called
// once at startup, before any tab process exists.
func isolateSelf() {
	pid := os.Getpid()
	name := fmt.Sprintf("tiramisu-ui-%d.scope", pid)
	err := startScope(name, "Tiramisu window", pid,
		// Unlike tab scopes nobody reads this one's result afterwards.
		scopeProp{"CollectMode", dbus.MakeVariant("inactive-or-failed")},
		scopeProp{"ManagedOOMPreference", dbus.MakeVariant("avoid")})
	if err != nil {
		log.Printf("[scope] %s: %v", name, err)
	}
}
