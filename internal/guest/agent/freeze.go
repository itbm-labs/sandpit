//go:build linux

package agent

import (
	"bytes"
	"cmp"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"golang.org/x/sys/unix"

	"github.com/itbm-labs/sandpit/internal/guestproto"
)

// The pause of the writes for a checkpoint (guestproto.OpDiskFreeze).
//
// In a microVM, FIFREEZE of the read-write disk does all the work.
//
// In gVisor, sandpit-init stops all other processes. The order is important
// for the shells: a shell that sees that its child stopped takes the
// terminal back and prints "Stopped". So sandpit-init stops one generation
// of processes after the other, and waits for the end of each stop: a parent
// is stopped before its children. The children continue before their
// parents, so a shell never runs while its child is stopped. New processes
// can start in the meantime, so sandpit-init reads the list again until no
// process runs.
// A process that was stopped before stays stopped at the end.

func init() { registerFeature(guestproto.FeatureDiskFreeze) }

const (
	// stopWait limits the wait until all processes stopped.
	stopWait = 10 * time.Second
	// thawAnswerWait limits the write of the last answer.
	thawAnswerWait = 5 * time.Second
)

// The ioctl numbers of <linux/fs.h>: _IOWR('X', 119, int) and
// _IOWR('X', 120, int). They are the same on amd64 and arm64.
const (
	ioctlFreeze = 0xc0045877
	ioctlThaw   = 0xc0045878
)

var errFrozen = errors.New("another checkpoint of the sandbox runs")

// freezer is the state of the pause. The zero value is ready to use.
type freezer struct {
	mu     sync.Mutex
	closed bool
	// thaw ends the pause, or is nil when there is none.
	thaw func()
	// done is closed at the end of the pause.
	done chan struct{}
}

// begin starts a pause with stop, which returns the function that ends it.
func (f *freezer) begin(stop func() (func(), error)) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	switch {
	case f.closed:
		return errors.New("the guest is shutting down")
	case f.done != nil:
		return errFrozen
	}
	thaw, err := stop()
	if err != nil {
		return err
	}
	f.thaw, f.done = thaw, make(chan struct{})
	return nil
}

// end ends the pause. It returns false when the pause ended before.
func (f *freezer) end() bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.done == nil {
		return false
	}
	f.endLocked()
	return true
}

func (f *freezer) endLocked() {
	f.thaw()
	close(f.done)
	f.thaw, f.done = nil, nil
}

// close ends the pause and refuses each new one: the guest shuts down.
func (f *freezer) close() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.closed = true
	if f.done != nil {
		f.endLocked()
	}
}

// wait returns when there is no pause.
func (f *freezer) wait() {
	f.mu.Lock()
	done := f.done
	f.mu.Unlock()
	if done != nil {
		<-done
	}
}

// diskFreeze handles guestproto.OpDiskFreeze.
func (a *agent) diskFreeze(req guestproto.Request, st net.Conn) {
	limit := guestproto.MaxFreeze
	if req.TimeoutMS > 0 {
		limit = min(limit, time.Duration(req.TimeoutMS)*time.Millisecond)
	}
	stop := a.stopProcesses
	if a.opts.vm {
		stop = a.freezeDisk
	}
	started := time.Now()
	if err := a.freeze.begin(stop); err != nil {
		_ = guestproto.WriteJSON(st, errResp("%v", err))
		return
	}
	// No error may leave the guest in the pause.
	defer a.freeze.end()
	_ = st.SetDeadline(started.Add(limit))
	if err := guestproto.WriteJSON(st, guestproto.Response{OK: true}); err != nil {
		return
	}
	var b [1]byte
	n, err := st.Read(b[:])
	held := a.freeze.end() && n == 1
	a.log.printf("checkpoint: the guest did not write for %v", time.Since(started).Round(time.Millisecond))
	_ = st.SetDeadline(time.Now().Add(thawAnswerWait))
	switch {
	case held:
		_ = guestproto.WriteJSON(st, guestproto.Response{OK: true})
	case isTimeout(err):
		_ = guestproto.WriteJSON(st, errResp("the checkpoint took more than %v", limit))
	case n == 1:
		_ = guestproto.WriteJSON(st, errResp("the pause for the checkpoint ended too early"))
	}
}

// freezeDisk freezes the file system of the read-write disk of a microVM.
func (a *agent) freezeDisk() (func(), error) {
	if a.opts.rwDisk == nil {
		return nil, errors.New("the read-write disk is not open")
	}
	// Most of the data goes to the disk before the pause.
	unix.Sync()
	fd := int(a.opts.rwDisk.Fd())
	if err := unix.IoctlSetInt(fd, ioctlFreeze, 0); err != nil {
		return nil, fmt.Errorf("freeze the disk: %w", err)
	}
	return func() {
		for {
			err := unix.IoctlSetInt(fd, ioctlThaw, 0)
			switch {
			case err == nil, errors.Is(err, unix.EINVAL): // EINVAL: it is not frozen
				return
			case !errors.Is(err, unix.EINTR):
				a.log.printf("checkpoint: thaw the disk: %v", err)
				return
			}
		}
	}, nil
}

// stopProcesses stops all processes but this one, and then writes the data
// in memory to the disk.
func (a *agent) stopProcesses() (func(), error) {
	a.reaper.gate.Lock() // No new process of sandpit-init.
	var stopped []int
	resume := func() {
		for _, pid := range slices.Backward(stopped) {
			_ = syscall.Kill(pid, syscall.SIGCONT)
		}
		a.reaper.gate.Unlock()
	}
	self := os.Getpid()
	ours := map[int]bool{} // the processes that got SIGSTOP
	deadline := time.Now().Add(stopWait)
	for {
		procs, err := listTasks(a.opts.procRoot)
		if err != nil {
			resume()
			return nil, fmt.Errorf("list the processes: %w", err)
		}
		running, first := 0, 0
		for _, p := range byGeneration(procs) {
			if p.pid == self || p.stopped || !a.opts.pid1 && !childOf(procs, p.pid, self) {
				continue // With no PID 1, a test runs: only its own processes stop.
			}
			if running == 0 {
				first = p.generation
			}
			if p.generation > first {
				break
			}
			running++
			// Again when another process sent SIGCONT.
			if err := syscall.Kill(p.pid, syscall.SIGSTOP); err == nil && !ours[p.pid] {
				ours[p.pid] = true
				stopped = append(stopped, p.pid)
			}
		}
		if running == 0 {
			break
		}
		if time.Now().After(deadline) {
			resume()
			return nil, fmt.Errorf("%d processes did not stop in %v", running, stopWait)
		}
		runtime.Gosched()
	}
	unix.Sync()
	return resume, nil
}

// task is a process for stopProcesses.
type task struct {
	pid, ppid int
	// stopped tells that all threads of the process are stopped.
	stopped bool
	// generation is the number of parents, from byGeneration.
	generation int
}

// listTasks returns the processes of the proc file system at root, but not
// zombies.
func listTasks(root string) (map[int]task, error) {
	entries, err := os.ReadDir(root)
	if err != nil {
		return nil, err
	}
	out := map[int]task{}
	for _, e := range entries {
		pid, err := strconv.Atoi(e.Name())
		if err != nil || pid < 1 {
			continue
		}
		state, ppid, ok := taskState(filepath.Join(root, e.Name(), "stat"))
		if !ok || state == 'Z' || state == 'X' {
			continue // The process ended.
		}
		t := task{pid: pid, ppid: ppid, stopped: isStopped(state)}
		if t.stopped {
			// The first thread can stop before the others.
			threads, _ := os.ReadDir(filepath.Join(root, e.Name(), "task"))
			for _, th := range threads {
				state, _, ok := taskState(filepath.Join(root, e.Name(), "task", th.Name(), "stat"))
				if ok && !isStopped(state) && state != 'Z' && state != 'X' {
					t.stopped = false
				}
			}
		}
		out[pid] = t
	}
	return out, nil
}

// isStopped tells if state is a stop by a signal or by a debugger.
func isStopped(state byte) bool { return state == 'T' || state == 't' }

func taskState(p string) (state byte, ppid int, ok bool) {
	data, err := os.ReadFile(p)
	if err != nil {
		return 0, 0, false
	}
	return parseTaskStat(data)
}

// parseTaskStat reads the state and the parent of a /proc/PID/stat file. As
// for parseProcStat, the fields start after the last ')'.
func parseTaskStat(data []byte) (state byte, ppid int, ok bool) {
	i := bytes.LastIndexByte(data, ')')
	if i < 0 {
		return 0, 0, false
	}
	f := strings.Fields(string(data[i+1:]))
	if len(f) < 2 || len(f[0]) != 1 {
		return 0, 0, false
	}
	ppid, err := strconv.Atoi(f[1])
	if err != nil || ppid < 0 {
		return 0, 0, false
	}
	return f[0][0], ppid, true
}

// byGeneration returns the processes with each parent before its children.
func byGeneration(procs map[int]task) []task {
	depth := func(pid int) int {
		n := 0
		// The list is not from one moment, so the parents can have a loop.
		for p, ok := procs[pid]; ok && n <= len(procs); p, ok = procs[p.ppid] {
			n++
		}
		return n
	}
	out := make([]task, 0, len(procs))
	for pid, p := range procs {
		p.generation = depth(pid)
		out = append(out, p)
	}
	slices.SortFunc(out, func(a, b task) int {
		return cmp.Or(cmp.Compare(a.generation, b.generation), cmp.Compare(a.pid, b.pid))
	})
	return out
}

// childOf tells if pid is a process below parent.
func childOf(procs map[int]task, pid, parent int) bool {
	for range len(procs) + 1 {
		p, ok := procs[pid]
		if !ok || pid == parent {
			return false
		}
		if p.ppid == parent {
			return true
		}
		pid = p.ppid
	}
	return false
}
