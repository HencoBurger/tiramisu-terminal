//go:build linux

package stage

import (
	"os/exec"
	"strings"
	"testing"
)

func TestEmulatorMemoryIsReserved(t *testing.T) {
	var out logBuffer
	p, err := startProc(exec.Command("sleep", "60"), t.TempDir(), &out, true)
	if err != nil {
		t.Fatal(err)
	}
	var m emulatorMemory
	before := m.free()
	const promised = 1 << 40 // kB, more than any computer has
	m.add(p, promised)
	if free := m.free(); free != 1 {
		t.Errorf("%d kB free next to an emulator that is to take everything", free)
	}
	if err := m.room(); err == nil || !strings.Contains(err.Error(), "next to the emulator") {
		t.Errorf("room: %v", err)
	}
	p.stop()
	if free := m.free(); free < before/2 || len(m.ram) != 0 {
		t.Errorf("%d kB free after it ended, %d before", free, before)
	}
}
