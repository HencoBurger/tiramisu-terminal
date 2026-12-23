//go:build !linux

package app

import "os"

// cgroup scopes are a systemd concept; elsewhere these are no-ops.

func isolateChild(kind string, pid int) string { return "" }

func isolateSelf() {}

func scopeOOMKilled(scope string, ps *os.ProcessState) bool { return false }

func releaseScope(scope string) {}
