package stage

import (
	"bytes"
	"fmt"
	"io"
	"os"
	"os/exec"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// markEnv marks every process of a stage, however it detaches itself, so that
// closing the stage can find it: the value is unique to the stage.
const markEnv = "TIRAMISU_STAGE_ID"

// stopGrace is how long a program gets to quit by itself. It leaves room for one
// with an emulator to end, such as Tiramisu under test.
const stopGrace = 8 * time.Second

// proc is a process started for a stage, leading a process group of its own.
type proc struct {
	cmd  *exec.Cmd
	mark string
	done chan struct{} // closed when it has exited
}

// startProc runs cmd with its output going to out. A tied process ends when
// Tiramisu dies, even without getting to clean up.
func startProc(cmd *exec.Cmd, mark string, out io.Writer, tied bool) (*proc, error) {
	// The pipe is ours rather than exec's, so that Wait returns when the
	// process exits even if something it started still holds the output open.
	r, w, err := os.Pipe()
	if err != nil {
		return nil, err
	}
	cmd.Stdout, cmd.Stderr = w, w
	cmd.Env = append(without(cmd.Env, markEnv, SockEnv, OwnerEnv), markEnv+"="+mark)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if tied {
		cmd.SysProcAttr.Pdeathsig = syscall.SIGTERM
	}
	p := &proc{cmd: cmd, mark: mark, done: make(chan struct{})}
	started := make(chan error, 1)
	go func() {
		// The kernel ties a process to the thread that started it, so the
		// thread is kept until the process is gone.
		if tied {
			runtime.LockOSThread()
			defer runtime.UnlockOSThread()
		}
		err := cmd.Start()
		started <- err
		if err == nil {
			_ = cmd.Wait()
		}
		close(p.done)
	}()
	err = <-started
	w.Close()
	if err != nil {
		r.Close()
		return nil, err
	}
	go func() {
		defer r.Close()
		_, _ = io.Copy(out, r)
	}()
	return p, nil
}

func (p *proc) pid() int { return p.cmd.Process.Pid }

func (p *proc) exited() bool {
	select {
	case <-p.done:
		return true
	default:
		return false
	}
}

// ending describes how it exited, once it has.
func (p *proc) ending() string { return p.cmd.ProcessState.String() }

// wait waits for the process to exit, up to a limit.
func (p *proc) wait(limit time.Duration) bool {
	select {
	case <-p.done:
		return true
	case <-time.After(limit):
		return false
	}
}

// stop ends the process and everything it started: politely first, then by
// force.
func (p *proc) stop() {
	limit := stopGrace
	for _, sig := range []syscall.Signal{syscall.SIGTERM, syscall.SIGKILL} {
		// Once each: many programs take a second SIGTERM as "quit now", and
		// would skip the cleanup the first one started.
		sent := map[int]bool{}
		if sig == syscall.SIGKILL && !p.exited() {
			_ = syscall.Kill(-p.pid(), sig)
		}
		for deadline := time.Now().Add(limit); time.Now().Before(deadline); {
			pids := markedProcs(p.mark)
			if len(pids) == 0 && p.exited() {
				return
			}
			for _, pid := range pids {
				if !sent[pid] {
					sent[pid] = true
					_ = syscall.Kill(pid, sig)
				}
			}
			time.Sleep(50 * time.Millisecond)
		}
		limit = 3 * time.Second
	}
}

// markedProcs lists the running processes that carry a mark.
func markedProcs(mark string) []int {
	entries, err := os.ReadDir("/proc")
	if err != nil {
		return nil
	}
	want := []byte(markEnv + "=" + mark + "\x00")
	var pids []int
	for _, e := range entries {
		pid, err := strconv.Atoi(e.Name())
		if err != nil {
			continue
		}
		if env, err := os.ReadFile("/proc/" + e.Name() + "/environ"); err == nil && bytes.Contains(env, want) {
			pids = append(pids, pid)
		}
	}
	return pids
}

// without copies an environment, leaving out some variables.
func without(env []string, names ...string) []string {
	out := make([]string, 0, len(env)+len(names))
next:
	for _, kv := range env {
		for _, n := range names {
			if strings.HasPrefix(kv, n+"=") {
				continue next
			}
		}
		out = append(out, kv)
	}
	return out
}

// stageDir makes a private directory for a stage's files.
func stageDir() (string, error) {
	dir, err := os.MkdirTemp(os.Getenv("XDG_RUNTIME_DIR"), "tiramisu-stage-")
	if err != nil {
		dir, err = os.MkdirTemp("", "tiramisu-stage-")
	}
	if err != nil {
		return "", fmt.Errorf("make the stage's directory: %w", err)
	}
	return dir, nil
}
