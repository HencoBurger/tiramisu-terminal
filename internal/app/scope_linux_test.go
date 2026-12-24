//go:build linux

package app

import (
	"fmt"
	"os"
	"os/exec"
	"strings"
	"syscall"
	"testing"
	"time"
)

// TestIsolateChildMovesProcess checks against the real systemd user manager
// that a child ends up in its own scope. Skips where there is none.
func TestIsolateChildMovesProcess(t *testing.T) {
	if _, ok := scopeManager(); !ok {
		t.Skip("no systemd user manager on the session bus")
	}
	cmd := exec.Command("sleep", "30")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
	}()

	pid := cmd.Process.Pid
	want := fmt.Sprintf("tiramisu-test-%d.scope", pid)
	if err := startScope(want, "Tiramisu test", pid); err != nil {
		t.Skipf("systemd user manager refused a transient scope: %v", err)
	}

	var got string
	for deadline := time.Now().Add(3 * time.Second); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
		data, err := os.ReadFile(fmt.Sprintf("/proc/%d/cgroup", pid))
		if err != nil {
			t.Fatal(err)
		}
		got = strings.TrimSpace(string(data))
		if strings.HasSuffix(got, "/"+want) {
			return
		}
	}
	t.Fatalf("child cgroup = %q, want suffix %q", got, want)
}

// TestScopeOOMKilled checks that a SIGKILLed tab process is reported as a
// memory kill only when systemd recorded one on its scope. oomd's kill is
// imitated on a scope this test owns: the counter xattr oomd leaves on the
// cgroup, then the death of the (single) process in it.
func TestScopeOOMKilled(t *testing.T) {
	if _, ok := scopeManager(); !ok {
		t.Skip("no systemd user manager on the session bus")
	}
	for _, tc := range []struct {
		name     string
		markOOM  bool
		wantKill bool
	}{
		{"plain kill", false, false},
		{"oomd kill", true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cmd := exec.Command("sleep", "30")
			if err := cmd.Start(); err != nil {
				t.Fatal(err)
			}
			pid := cmd.Process.Pid
			scope := isolateChild("test", "tab-1/p2", pid)
			if scope == "" {
				_ = cmd.Process.Kill()
				_ = cmd.Wait()
				t.Skip("systemd user manager refused a transient scope")
			}
			defer releaseScope(scope)

			// Wait for the move, then find the scope's cgroup directory.
			var dir string
			for deadline := time.Now().Add(3 * time.Second); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
				data, _ := os.ReadFile(fmt.Sprintf("/proc/%d/cgroup", pid))
				if cg := strings.TrimSpace(string(data)); strings.HasSuffix(cg, "/"+scope) {
					dir = "/sys/fs/cgroup" + strings.TrimPrefix(cg, "0::")
					break
				}
			}
			if dir == "" {
				_ = cmd.Process.Kill()
				_ = cmd.Wait()
				t.Fatal("child never reached its scope")
			}
			if tc.markOOM {
				if err := syscall.Setxattr(dir, "user.oomd_ooms", []byte("1"), 0); err != nil {
					_ = cmd.Process.Kill()
					_ = cmd.Wait()
					t.Skipf("cannot mark the cgroup: %v", err)
				}
				_ = syscall.Setxattr(dir, "user.oomd_kill", []byte("1"), 0)
			}
			_ = cmd.Process.Kill()
			_ = cmd.Wait()
			if got := scopeOOMKilled(scope, cmd.ProcessState); got != tc.wantKill {
				t.Fatalf("scopeOOMKilled = %v, want %v", got, tc.wantKill)
			}
		})
	}
}

func TestTabsMemory(t *testing.T) {
	cmd := exec.Command("sleep", "30")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
	}()
	scope := isolateChild("test", "tab-mem/p2", cmd.Process.Pid)
	if scope == "" {
		t.Skip("systemd user manager refused a transient scope")
	}
	defer releaseScope(scope)

	// A split pane ("tab-mem/p2") counts towards its tab; the move into the
	// scope is asynchronous, so poll.
	var n int64
	var ok bool
	for deadline := time.Now().Add(3 * time.Second); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
		if n, ok = tabsMemory([]string{"other", "tab-mem"}); ok {
			break
		}
	}
	// The reading itself can be 0: memory a process touched before the move
	// stays charged to the cgroup it came from.
	if !ok || n < 0 {
		t.Fatalf("tabsMemory = %d ok=%v, want a reading", n, ok)
	}
	if _, ok := tabsMemory([]string{"other"}); ok {
		t.Error("a tab without a scope reported memory")
	}
	releaseScope(scope)
	if _, ok := tabsMemory([]string{"tab-mem"}); ok {
		t.Error("a released scope still reported memory")
	}
}
