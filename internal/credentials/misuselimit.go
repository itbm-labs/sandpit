package credentials

import (
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"
)

// Limits of the reports of credential misuse of one sandbox. The gateway
// refuses such a request with no upstream connection, so a guest can make
// them at a high rate. Each report is an audit record, a line of the daemon
// log and an alert. All sandboxes share the logs, so a flood can push out
// the records of other sandboxes. The gateway reports the first misuseBurst
// requests of each misuseWindow in full, and counts the others in one
// summary. These are variables so that tests can change them.
var (
	misuseBurst  = 20
	misuseWindow = time.Minute
)

// maxMisuseNames limits the services and the hosts of a MisuseSummary.
const maxMisuseNames = 3

// MisuseLimiter limits the reports of credential misuse of one sandbox. The
// zero value is ready. It is safe for concurrent use.
type MisuseLimiter struct {
	mu     sync.Mutex
	start  time.Time // the start of the window
	n      int       // the full reports in the window
	held   *MisuseSummary
	report func(MisuseSummary)
	timer  *time.Timer
}

// MisuseSummary counts the misuse that a MisuseLimiter did not let the
// caller report.
type MisuseSummary struct {
	// Count is the number of blocked requests.
	Count int
	// Since is the time of the first of them.
	Since time.Time
	// Services and Hosts are the first different names of them, and More
	// tells that there were others.
	Services, Hosts         []string
	MoreServices, MoreHosts bool
}

// Allow tells if the caller reports the misuse of a service in full. If not,
// the limiter counts it, and calls report one time at the end of the window
// with the count. The report of the last misuse gets the call, in its own
// goroutine. host must have no secret value (see Values.Redact).
func (l *MisuseLimiter) Allow(now time.Time, service, host string, report func(MisuseSummary)) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	if d := now.Sub(l.start); d < 0 || d >= misuseWindow {
		l.start, l.n = now, 0
	}
	if l.n < misuseBurst {
		l.n++
		return true
	}
	if l.held == nil {
		l.held = &MisuseSummary{Since: now}
		l.timer = time.AfterFunc(l.start.Add(misuseWindow).Sub(now), l.Flush)
	}
	l.held.Count++
	l.held.Services, l.held.MoreServices = addName(l.held.Services, service, l.held.MoreServices)
	l.held.Hosts, l.held.MoreHosts = addName(l.held.Hosts, host, l.held.MoreHosts)
	l.report = report
	return false
}

// addName adds a name to a list of different names. The second result tells
// that the list does not have all names.
func addName(list []string, name string, more bool) ([]string, bool) {
	switch {
	case slices.Contains(list, name):
		return list, more
	case len(list) >= maxMisuseNames:
		return list, true
	}
	return append(list, name), more
}

// Flush reports the misuse that the limiter counted, if any. Call it when
// the sandbox stops, so that no count is lost.
func (l *MisuseLimiter) Flush() {
	l.mu.Lock()
	held, report := l.held, l.report
	l.held, l.report = nil, nil
	if l.timer != nil {
		l.timer.Stop()
		l.timer = nil
	}
	l.mu.Unlock()
	if held != nil {
		report(*held)
	}
}

// Idle tells if the limiter has no state that matters at the time now.
func (l *MisuseLimiter) Idle(now time.Time) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.held == nil && (l.n == 0 || now.Sub(l.start) >= misuseWindow)
}

// Text is the reason of the summary record, and the message of its alert.
func (s MisuseSummary) Text() string {
	noun := "requests"
	if s.Count == 1 {
		noun = "request"
	}
	return fmt.Sprintf("credential misuse: Sandpit blocked %d more %s in the last %s, and reports only the first %d in each %s. Services: %s. Hosts: %s.",
		s.Count, noun, time.Since(s.Since).Round(time.Second), misuseBurst, misuseWindow,
		nameList(s.Services, s.MoreServices), nameList(s.Hosts, s.MoreHosts))
}

func nameList(names []string, more bool) string {
	out := strings.Join(names, ", ")
	if more {
		out += " and others"
	}
	return out
}
