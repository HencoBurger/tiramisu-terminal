package stage

import (
	"fmt"
	"os"
	"strconv"
	"strings"
	"sync"
)

// emulators keeps count of the memory promised to the emulators that stages
// run. They take it up bit by bit, so what is available at the moment looks
// like more than there is for another one.
var emulators emulatorMemory

type emulatorMemory struct {
	mu  sync.Mutex
	ram map[*proc]int // kB
}

// add is called with mu held.
func (m *emulatorMemory) add(p *proc, ramKB int) {
	if m.ram == nil {
		m.ram = map[*proc]int{}
	}
	m.ram[p] = ramKB
}

// free is the memory to spare in kB, or 0 if unknown. Called with mu held.
func (m *emulatorMemory) free() int {
	free := availableMemory()
	if free == 0 {
		return 0
	}
	for p, ram := range m.ram {
		if p.exited() {
			delete(m.ram, p)
			continue
		}
		free -= max(0, ram-residentMemory(p.pid()))
	}
	return max(1, free)
}

// room tells whether another emulator can start.
func (m *emulatorMemory) room() error {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.roomLocked()
}

func (m *emulatorMemory) roomLocked() error {
	free := m.free()
	if free == 0 || free >= androidMinFree {
		return nil
	}
	also := ""
	if len(m.ram) > 0 {
		also = " next to the emulator already on a stage"
	}
	return fmt.Errorf("only %.1f GB of memory is available%s, and an emulator needs about 4 GB; close something first",
		float64(free)/1024/1024, also)
}

// residentMemory is what a process has in use, in kB.
func residentMemory(pid int) int {
	data, _ := os.ReadFile(fmt.Sprintf("/proc/%d/status", pid))
	for _, line := range strings.Split(string(data), "\n") {
		if v, ok := strings.CutPrefix(line, "VmRSS:"); ok {
			n, _ := strconv.Atoi(strings.TrimSuffix(strings.TrimSpace(v), " kB"))
			return n
		}
	}
	return 0
}
