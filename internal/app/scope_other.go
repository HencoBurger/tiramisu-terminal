//go:build !linux

package app

import "os"

// cgroup scopes are a systemd concept; elsewhere these are no-ops.

func isolateChild(kind, owner string, pid int) string { return "" }

func tabsMemory(tabIDs []string) (int64, bool) { return 0, false }

func isolateSelf() {}

func scopeOOMKilled(scope string, ps *os.ProcessState) bool { return false }

func releaseScope(scope string) {}

func killScope(scope string) {}
