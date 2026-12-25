//go:build linux

package agent

import (
	"errors"
	"os"
	"os/signal"
	"sync"
	"syscall"
	"time"
)

// reaper is the only code that waits for child processes. As PID 1,
// sandpit-init must also wait for orphan processes, so a wait for one PID in
// another goroutine could lose its status to the reaper. Instead, each child
// starts through forkExec, which records a callback for the PID while it
// holds the lock. The reaper calls the callback with the exit status.
type reaper struct {
	log *logger
	// all is true for PID 1: the reaper waits for any child, also orphans.
	// When false (tests), it waits only for the PIDs that it started.
	all bool

	// gate stops the start of a process while the guest must not write to
	// its disk (freeze.go).
	gate sync.RWMutex

	mu      sync.Mutex
	waiters map[int]func(syscall.WaitStatus)

	sig  chan os.Signal
	stop chan struct{}
	once sync.Once
}

func newReaper(lg *logger, all bool) *reaper {
	return &reaper{
		log:     lg,
		all:     all,
		waiters: make(map[int]func(syscall.WaitStatus)),
		sig:     make(chan os.Signal, 1),
		stop:    make(chan struct{}),
	}
}

func (r *reaper) start() {
	signal.Notify(r.sig, syscall.SIGCHLD)
	go r.loop()
}

func (r *reaper) close() {
	r.once.Do(func() {
		signal.Stop(r.sig)
		close(r.stop)
	})
}

func (r *reaper) loop() {
	// The ticker is a safety net. SIGCHLD signals merge, and reap drains all
	// exited children each time, so the ticker is normally not necessary.
	t := time.NewTicker(time.Second)
	defer t.Stop()
	for {
		select {
		case <-r.stop:
			return
		case <-r.sig:
		case <-t.C:
		}
		r.reap()
	}
}

func (r *reaper) reap() {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.all {
		for {
			var ws syscall.WaitStatus
			pid, err := syscall.Wait4(-1, &ws, syscall.WNOHANG, nil)
			if errors.Is(err, syscall.EINTR) {
				continue
			}
			if err != nil || pid <= 0 {
				return
			}
			r.dispatchLocked(pid, ws)
		}
	}
	for pid := range r.waiters {
		var ws syscall.WaitStatus
		got, err := syscall.Wait4(pid, &ws, syscall.WNOHANG, nil)
		for errors.Is(err, syscall.EINTR) {
			got, err = syscall.Wait4(pid, &ws, syscall.WNOHANG, nil)
		}
		switch {
		case got == pid:
			r.dispatchLocked(pid, ws)
		case errors.Is(err, syscall.ECHILD):
			// Another waiter took the status. This cannot occur in the
			// guest; report a failure so that no session waits forever.
			r.dispatchLocked(pid, syscall.WaitStatus(255<<8))
		}
	}
}

func (r *reaper) dispatchLocked(pid int, ws syscall.WaitStatus) {
	fn, ok := r.waiters[pid]
	if !ok {
		return // an orphan process
	}
	delete(r.waiters, pid)
	go func() {
		defer recoverLog(r.log, "exit callback")
		fn(ws)
	}()
}

// forkExec starts a process and records onExit for its PID. The lock makes
// sure that the reaper cannot take the status before the record exists.
func (r *reaper) forkExec(path string, argv []string, attr *syscall.ProcAttr, onExit func(syscall.WaitStatus)) (int, error) {
	r.gate.RLock()
	defer r.gate.RUnlock()
	r.mu.Lock()
	defer r.mu.Unlock()
	pid, err := syscall.ForkExec(path, argv, attr)
	if err != nil {
		return 0, err
	}
	if onExit == nil {
		onExit = func(syscall.WaitStatus) {}
	}
	r.waiters[pid] = onExit
	return pid, nil
}

// signalGroup sends sig to the process group of pid, if the reaper has not
// yet collected pid. Each process that sandpit-init starts is the leader of
// a new session, so its process group ID is its PID. The check under the
// lock makes sure that a signal never goes to a reused PID.
func (r *reaper) signalGroup(pid int, sig syscall.Signal) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, ok := r.waiters[pid]; !ok {
		return errNotRunning
	}
	err := syscall.Kill(-pid, sig)
	if errors.Is(err, syscall.ESRCH) {
		err = syscall.Kill(pid, sig)
	}
	return err
}

// niceGroup sets the nice value of the process group of pid, if the reaper
// has not yet collected pid.
func (r *reaper) niceGroup(pid, nice int) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, ok := r.waiters[pid]; !ok {
		return errNotRunning
	}
	return syscall.Setpriority(syscall.PRIO_PGRP, pid, nice)
}

// signalSession sends sig to the process group of pid, as signalGroup does,
// and then to the other processes of the session of pid. An interactive
// shell puts each job in a process group of its own. When the shell ends,
// Linux sends SIGHUP to the job in the foreground of the terminal. gVisor
// does not, and no kernel sends it to the jobs in the background.
//
// The session ID is pid. While the reaper has not collected pid, no other
// session has this ID.
func (r *reaper) signalSession(procRoot string, pid int, sig syscall.Signal) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, ok := r.waiters[pid]; !ok {
		return errNotRunning
	}
	// Read the list before the shell gets the signal, while each job is in
	// the session.
	procs, lerr := listProcs(procRoot)
	if lerr != nil {
		r.log.printf("signal %v: list the processes: %v", sig, lerr)
	}
	err := syscall.Kill(-pid, sig)
	if errors.Is(err, syscall.ESRCH) {
		err = syscall.Kill(pid, sig)
	}
	for _, p := range procs {
		if p.sid != pid || p.pgid == pid {
			continue
		}
		_ = syscall.Kill(p.pid, sig)
		if sig == syscall.SIGHUP {
			// A stopped job acts on the signal only when it goes on.
			_ = syscall.Kill(p.pid, syscall.SIGCONT)
		}
	}
	return err
}

// signalPID sends sig to pid only, if the reaper has not yet collected pid.
func (r *reaper) signalPID(pid int, sig syscall.Signal) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, ok := r.waiters[pid]; !ok {
		return errNotRunning
	}
	return syscall.Kill(pid, sig)
}

var errNotRunning = errors.New("the process does not run")

// exitCode converts a wait status to an exit code: the code of a normal
// exit, or 128 plus the signal number.
func exitCode(ws syscall.WaitStatus) int {
	switch {
	case ws.Exited():
		return ws.ExitStatus()
	case ws.Signaled():
		return 128 + int(ws.Signal())
	default:
		return 255
	}
}

func recoverLog(lg *logger, what string) {
	if v := recover(); v != nil {
		lg.printf("internal error in %s: %v", what, v)
	}
}
