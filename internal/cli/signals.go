package cli

import (
	"os"
	"os/signal"
	"slices"
	"sync"
	"time"
)

// resizePoll is the time between two reads of the terminal size when the
// system has no SIGWINCH.
const resizePoll = 250 * time.Millisecond

// pollSize reads the size of the terminal for the resize poll. It is nil
// on a system that has SIGWINCH. On Windows, sys_windows.go sets it, and
// sigWinch is a value that no OS signal carries.
var pollSize func() (cols, rows int, err error)

// resizePolls holds the running poll for each channel that gets sigWinch
// from a poll.
var resizePolls struct {
	sync.Mutex
	stop map[chan<- os.Signal]resizePollRun
}

// resizePollRun controls one resize poll: close stop to end it, and done
// closes when it has ended.
type resizePollRun struct {
	stop chan struct{}
	done chan struct{}
}

// notifySignals is the default Notify of Deps: signal.Notify. When the
// system has no SIGWINCH (pollSize is set), a subscription to sigWinch
// polls the terminal size instead, and sends sigWinch to c when the size
// changes.
func notifySignals(c chan<- os.Signal, sigs ...os.Signal) {
	if pollSize == nil || sigWinch == nil || !slices.Contains(sigs, sigWinch) {
		signal.Notify(c, sigs...)
		return
	}
	rest := slices.DeleteFunc(slices.Clone(sigs), func(s os.Signal) bool { return s == sigWinch })
	// signal.Notify with no signals sends all signals, so call it only
	// with signals.
	if len(rest) > 0 {
		signal.Notify(c, rest...)
	}
	startResizePoll(c, pollSize, resizePoll)
}

// stopSignals is the default StopNotify of Deps: it stops the resize poll
// of c and calls signal.Stop.
func stopSignals(c chan<- os.Signal) {
	stopResizePoll(c)
	signal.Stop(c)
}

// startResizePoll starts a poll of size for c, unless c has one.
func startResizePoll(c chan<- os.Signal, size func() (int, int, error), every time.Duration) {
	resizePolls.Lock()
	defer resizePolls.Unlock()
	if _, ok := resizePolls.stop[c]; ok {
		return
	}
	if resizePolls.stop == nil {
		resizePolls.stop = make(map[chan<- os.Signal]resizePollRun)
	}
	run := resizePollRun{stop: make(chan struct{}), done: make(chan struct{})}
	resizePolls.stop[c] = run
	go func() {
		defer close(run.done)
		pollResize(c, size, every, run.stop)
	}()
}

// stopResizePoll stops the resize poll of c, if it has one. As with
// signal.Stop, c gets no more values from the poll when it returns.
func stopResizePoll(c chan<- os.Signal) {
	resizePolls.Lock()
	run, ok := resizePolls.stop[c]
	delete(resizePolls.stop, c)
	resizePolls.Unlock()
	if ok {
		close(run.stop)
		<-run.done
	}
}

// pollResize reads the size each time every passes, and sends sigWinch to
// c when the size is not the last good size. A read that fails changes
// nothing. As signal.Notify does, it drops a value when c is full.
func pollResize(c chan<- os.Signal, size func() (int, int, error), every time.Duration, stop <-chan struct{}) {
	cols, rows, err := size()
	known := err == nil
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		select {
		case <-stop:
			return
		case <-t.C:
		}
		nc, nr, err := size()
		if err != nil || (known && nc == cols && nr == rows) {
			continue
		}
		cols, rows, known = nc, nr, true
		select {
		case c <- sigWinch:
		default:
		}
	}
}
