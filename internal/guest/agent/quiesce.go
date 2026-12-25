//go:build linux

package agent

import (
	"errors"
	"net"
	"sync"
	"syscall"
	"time"

	"github.com/itbm-labs/sandpit/internal/guestproto"
)

// killWait is the wait for the end of the processes after SIGKILL.
const killWait = 2 * time.Second

// errQuiet is the error of a process that starts after OpQuiesce. A user sees
// it only when the daemon stopped between OpQuiesce and the stop.
var errQuiet = errors.New("the processes of the sandbox ended for a stop; stop the sandbox and start it again")

func init() { registerFeature(guestproto.FeatureQuiesce) }

// quietGate refuses new processes after OpQuiesce. The zero value is open.
type quietGate struct {
	mu     sync.RWMutex
	closed bool
}

// run calls start, which starts a process. close waits for its end, so that
// no process starts after close.
func (g *quietGate) run(start func() error) error {
	g.mu.RLock()
	defer g.mu.RUnlock()
	if g.closed {
		return errQuiet
	}
	return start()
}

func (g *quietGate) close() {
	g.mu.Lock()
	g.closed = true
	g.mu.Unlock()
}

// opQuiesce serves guestproto.OpQuiesce.
func (a *agent) opQuiesce(req guestproto.Request, st net.Conn) {
	left := a.quiesce(stopTimeout(req))
	_ = guestproto.WriteJSON(st, guestproto.Response{OK: true, Running: left > 0})
}

// quiesce ends all processes, as a shutdown does, and lets no new process
// start but the execs of guestproto.QuietExecPrefix. It returns the number of
// processes that still run.
func (a *agent) quiesce(timeout time.Duration) int {
	a.stopMu.Lock()
	defer a.stopMu.Unlock()
	// A stopped process cannot end.
	a.freeze.close()
	a.log.printf("quiesce: ending all processes (timeout %v)", timeout)
	a.gate.close()
	left := a.endProcesses("quiesce", timeout, a.execs.quiesce, a.reaper.confineHolder())
	a.log.printf("quiesce: done, %d processes left", left)
	return left
}

// endProcesses stops all processes: SIGTERM to each exec process group and to
// dockerd, a wait of up to timeout, then SIGKILL to the rest. As PID 1, it
// also gives SIGTERM and the same wait to all other processes, but not to keep,
// the holder of the confinement: with no holder, no exec can start. keep is 0
// when all processes stop. execs sends SIGTERM to the execs. The result is the
// number of processes that still run.
func (a *agent) endProcesses(what string, timeout time.Duration, execs func() ([]<-chan struct{}, map[int]bool), keep int) int {
	deadline := time.Now().Add(timeout)
	waits, groups := execs()
	var dockerExited <-chan struct{}
	docker := a.dockerSup()
	if docker != nil {
		if ch := docker.terminate(); ch != nil {
			waits = append(waits, ch)
			dockerExited = ch
		}
	}
	disp := a.displaySupervisor()
	if disp != nil {
		waits = append(waits, disp.terminate())
	}
	var left int
	if a.opts.pid1 {
		left = a.terminateOthers(what, groups, dockerExited, deadline, keep)
	} else {
		left = waitAll(waits, deadline)
	}
	if left > 0 {
		a.log.printf("%s: %d processes did not stop in time; sending SIGKILL", what, left)
	}
	a.execs.kill()
	if docker != nil {
		docker.kill()
	}
	if disp != nil {
		disp.kill()
	}
	deadline = time.Now().Add(killWait)
	if !a.opts.pid1 {
		return waitAll(waits, deadline)
	}
	if keep == 0 {
		// As PID 1, a signal to -1 goes to all other processes.
		_ = syscall.Kill(-1, syscall.SIGKILL)
	}
	waitAll(waits, deadline)
	for {
		procs, err := a.otherProcs(keep)
		if err != nil {
			a.log.printf("%s: list the processes: %v", what, err)
			return 1
		}
		if len(procs) == 0 || !time.Now().Before(deadline) {
			return len(procs)
		}
		// A process can start another one between the list and the signal, so
		// each turn sends the signal again.
		for _, p := range procs {
			_ = syscall.Kill(p.pid, syscall.SIGKILL)
		}
		time.Sleep(min(10*time.Millisecond, time.Until(deadline)))
	}
}

// otherProcs lists the processes that run, but not PID 1 and keep.
func (a *agent) otherProcs(keep int) ([]procInfo, error) {
	procs, err := listProcs(a.opts.procRoot)
	if err != nil {
		return nil, err
	}
	out := procs[:0]
	for _, p := range procs {
		if p.pid != keep {
			out = append(out, p)
		}
	}
	return out, nil
}
