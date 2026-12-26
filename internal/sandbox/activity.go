package sandbox

import (
	"context"
	"fmt"
	"net"
	"sync"
	"time"

	"github.com/itbm-labs/sandpit/internal/events"
	"github.com/itbm-labs/sandpit/internal/guestproto"
)

// The use of a sandbox, its idle timeout and its automatic removal.
//
// A sandbox is in use while a client is connected to it: an attached agent
// or command, an SSH connection, a display viewer, a copy, or an open
// connection to a published port. It is also in use while it works. The
// manager measures the work each useInterval (useLoop), and compares it with
// the limits below: the CPU time, the bytes of the network connections, and
// the output of the agent session. So an agent that waits for its user does
// not count, and neither does a server that waits for a connection. The
// helpers of some microVM backends (vz, openvmm) cannot measure the CPU time
// on the host, so the manager then uses the CPU time that the guest tells.
//
// Sandbox.LastUsedAt is the time of the last use. A start and a stop of a
// user are a use too. The idle time of a run
// starts at the last use or at the start of the runtime, the later of the
// two, so a restart of the daemon starts the idle time again. The clock of
// the idle time stops while the computer sleeps.
//
// When the idle time reaches Sandbox.IdleTimeout, the manager stops the
// sandbox with StopReasonIdleTimeout.
//
// The manager removes a sandbox with Sandbox.AutoRemove when a user stops its
// run, after an idle stop, and when its agent ended and nobody uses the
// sandbox: no client is connected, and the sandbox did not work for a
// useInterval. In review mode, it first counts the changes that the user did not
// apply. In clone mode, it counts the commits that the host does not have and
// the files that are not committed (stopcheck.go). When there is such work, or
// when it cannot count it, the sandbox stays, and the user gets a warning. The
// sandbox also stays when it ended
// with an error or at a limit, or because the computer stopped: the user can
// need its files then. A later stop does not remove it, because it does not
// run.

const (
	// defaultUseInterval is the time between two measurements of the use.
	defaultUseInterval = 30 * time.Second
	// useSaveInterval is the time after which a new LastUsedAt goes to the
	// state file. Each other change of the state saves it too, and so does
	// the close of the manager.
	useSaveInterval = 5 * time.Minute

	// The work that counts as use, for each second: CPU time (a part of one
	// CPU), network bytes, and output bytes of the agent session. An agent
	// that waits uses less: its terminal can show a clock, and it can ask
	// its server for news.
	minUseCPU     = 0.10
	minUseNetwork = 512
	minUseOutput  = 64

	// idleStopTimeout is the time that the guest gets for an idle stop.
	idleStopTimeout = 10 * time.Second
)

// use tells that a client uses the sandbox of e until the caller calls the
// returned function. More calls of that function do nothing.
func (m *manager) use(e *entry) (done func()) {
	m.mu.Lock()
	e.users++
	e.sb.LastUsedAt = time.Now()
	m.mu.Unlock()
	return sync.OnceFunc(func() {
		m.mu.Lock()
		e.users--
		e.sb.LastUsedAt = time.Now()
		m.mu.Unlock()
	})
}

// useConn is a connection of a client to a sandbox that counts as use until
// its Close.
type useConn struct {
	net.Conn
	done func()
	// resized gets the size of the terminal of the agent session, for the
	// log. It is nil for another connection.
	resized func(cols, rows int)
}

// Resized tells that the client set the size of its terminal.
func (c *useConn) Resized(cols, rows int) {
	if c.resized != nil {
		c.resized(cols, rows)
	}
}

func (c *useConn) Close() error {
	defer c.done()
	return c.Conn.Close()
}

// useSample is one measurement of the work of a sandbox. The values only
// grow during a run.
type useSample struct {
	at time.Time
	// cpu is the CPU time in nanoseconds. Zero means that nobody can tell.
	// With guestCPU, it is the value of a health answer of the guest and
	// not of helperUsage.
	cpu      int64
	guestCPU bool
	// net is the number of bytes of the network connections.
	net int64
	// output is the number of bytes that the agent session wrote. It counts
	// only when hasOutput is true: the guest agent can tell it.
	output    int64
	hasOutput bool
	// kill has the processes that the kernel killed because of the memory.
	// It does not count as work.
	kill *MemoryKill
	// mem is the memory that the kernel cannot free (hostUse.work). It
	// does not count as work.
	mem int64
}

// worked tells if the work between a and b counts as use. It is false when
// a is the zero value: there is no earlier sample. A sandbox whose CPU time
// nobody can measure counts as used, so that the idle timeout does not stop
// a quiet task that works.
func worked(a, b useSample) bool {
	sec := b.at.Sub(a.at).Seconds()
	if a.at.IsZero() || sec <= 0 {
		return false
	}
	switch {
	case a.cpu <= 0 || b.cpu <= 0 || a.guestCPU != b.guestCPU:
		return true
	case float64(b.cpu-a.cpu)/1e9 >= minUseCPU*sec:
		return true
	case a.hasOutput && b.hasOutput && float64(b.output-a.output) >= minUseOutput*sec:
		return true
	}
	return float64(b.net-a.net) >= minUseNetwork*sec
}

// sampleUse measures the work of a running sandbox.
func (rt *runtime) sampleUse() useSample {
	u := rt.m.helperUsage(rt.ctx, rt.e)
	t := rt.gsb.Traffic
	s := useSample{at: time.Now(), cpu: u.cpu, net: t.Received() + t.Sent(), kill: u.kill, mem: u.work}
	if u.cpu == 0 {
		s.cpu, s.guestCPU = rt.guestCPU(), true
	}
	s.output, s.hasOutput = rt.output.Load(), rt.hasOutput.Load()
	return s
}

// guestCPU returns the CPU time in nanoseconds that the guest tells, or 0.
// The answer is untrusted: a wrong value only changes how long the sandbox
// itself runs.
func (rt *runtime) guestCPU() int64 {
	ctx, cancel := context.WithTimeout(rt.ctx, statusTimeout)
	defer cancel()
	resp, err := rt.call(ctx, guestproto.Request{Op: guestproto.OpHealth})
	if err != nil || resp.CPUNanos < 0 || resp.CPUNanos > maxCPUUsage {
		return 0
	}
	return resp.CPUNanos
}

// portsInUse tells if a client is connected to a published port.
func (rt *runtime) portsInUse() bool {
	for _, s := range rt.fwd.Status() {
		if s.Connections > 0 {
			return true
		}
	}
	return false
}

// useLoop measures the use of a running sandbox. It starts the idle stop and
// the automatic removal, and it tells the user about killed processes and
// about a memory use near the limit. A helper sandbox has no useLoop:
// mcphelper.go stops it when nobody needs its server.
func (rt *runtime) useLoop() {
	m, e := rt.m, rt.e
	var prev useSample
	saved := time.Now()
	var saw time.Time
	ended := false
	var kills killAlerts
	var memory memoryAlerts
	for {
		// The interval starts at the end of the work of the last turn. With
		// a ticker, the measurement after a late one comes at once, and it
		// cannot tell if the sandbox works.
		select {
		case <-rt.ctx.Done():
			return
		case <-time.After(m.useInterval):
		}
		now := rt.sampleUse()
		if rt.ctx.Err() != nil {
			return
		}
		if kills.due(now.kill, rt.started, now.at) {
			sb, _ := m.snapshot(e)
			m.alertKilled(sb, now.kill)
		}
		if now.mem > 0 {
			sb, _ := m.snapshot(e)
			if limit := sb.Resources.MemoryBytes; memory.due(now.mem, limit) {
				m.alertMemory(sb.Name, now.mem, limit)
			}
		}
		busy := rt.portsInUse() || worked(prev, now)
		// One measurement alone cannot tell that the sandbox did nothing.
		first := prev.at.IsZero()
		prev = now
		m.mu.Lock()
		if busy || e.users > 0 {
			e.sb.LastUsedAt = time.Now()
		}
		last := e.sb.LastUsedAt
		autoRemove := e.sb.AutoRemove
		m.mu.Unlock()
		if last.After(saw) && time.Since(saved) >= useSaveInterval {
			saw, saved = last, time.Now()
			rt.saveUse()
		}
		idle := rt.idleTime()
		if !first && rt.wantsIdleStop(idle) {
			m.goBackground(func() { m.stopIdle(e, rt) })
			continue
		}
		// The agent must be at its end at two measurements with no use, so
		// that a user who starts it again or connects is in time.
		wasEnded := ended
		ended = autoRemove && !busy && idle >= m.useInterval && rt.agentEnded()
		if ended && wasEnded {
			m.goBackground(func() { m.stopEnded(e, rt) })
		}
	}
}

// saveUse writes the last use of the sandbox to the state file. A client that
// is connected uses the sandbox now. After the end of the run, saveUse does
// nothing: the operation that ended the run saves the state, or removes it.
func (rt *runtime) saveUse() {
	m, e := rt.m, rt.e
	m.mu.Lock()
	if e.rt != rt {
		m.mu.Unlock()
		return
	}
	if e.users > 0 {
		e.sb.LastUsedAt = time.Now()
	}
	m.mu.Unlock()
	if err := m.save(e); err != nil {
		m.log.Warn("cannot write the last use of a sandbox", "sandbox", rt.name, "err", err)
	}
}

// idleTime returns the time since the last use of the sandbox in this run,
// or 0 while a client uses it.
func (rt *runtime) idleTime() time.Duration {
	m := rt.m
	m.mu.Lock()
	defer m.mu.Unlock()
	if rt.e.users > 0 {
		return 0
	}
	from := rt.e.sb.LastUsedAt
	if from.Before(rt.started) {
		from = rt.started
	}
	return max(time.Since(from), 0)
}

// wantsIdleStop tells if the idle timeout of the sandbox ended with the idle
// time idle.
func (rt *runtime) wantsIdleStop(idle time.Duration) bool {
	m := rt.m
	m.mu.Lock()
	defer m.mu.Unlock()
	d := rt.e.sb.IdleTimeout
	return d > 0 && idle >= d && rt.e.rt == rt && !rt.e.gone && rt.e.sb.State == StateRunning
}

// agentEnded tells if the agent session of the sandbox started and ended.
func (rt *runtime) agentEnded() bool {
	ctx, cancel := context.WithTimeout(rt.ctx, statusTimeout)
	defer cancel()
	resp, err := rt.call(ctx, guestproto.Request{Op: guestproto.OpExecStatus, ExecID: guestproto.AgentExecID})
	return err == nil && !resp.Running && resp.ExitCode != nil
}

// stopIdle stops the sandbox of e at the end of its idle timeout. rt is the
// runtime that measured the use.
func (m *manager) stopIdle(e *entry, rt *runtime) {
	if err := lockEntry(m.ctx, e); err != nil {
		return
	}
	defer unlockEntry(e)
	if !rt.wantsIdleStop(rt.idleTime()) {
		// Somebody used the sandbox, or an operation stopped it.
		return
	}
	sb, _ := m.snapshot(e)
	m.log.Info("the idle timeout of a sandbox ended: stopping the sandbox", "sandbox", sb.Name, "timeout", sb.IdleTimeout, "last_used", sb.LastUsedAt)
	msg := fmt.Sprintf("the daemon stopped the sandbox because nobody used it for %s, its idle timeout; start it again with sandpit start %s, or change the timeout with sandpit update %[2]s --idle-timeout TIME",
		shortDuration(sb.IdleTimeout), sb.Name)
	m.checkAtStopFor(m.ctx, e, idleStopTimeout, cloneStopTimeout, StopReasonIdleTimeout, msg, nil)
	if err := m.doStopFor(m.ctx, e, idleStopTimeout, StopReasonIdleTimeout, msg); err != nil {
		m.log.Warn("cannot stop an idle sandbox", "sandbox", sb.Name, "err", err)
		return
	}
	m.autoRemoveLater(e)
}

// stopEnded stops and removes a sandbox with AutoRemove whose agent ended.
func (m *manager) stopEnded(e *entry, rt *runtime) {
	if err := lockEntry(m.ctx, e); err != nil {
		return
	}
	defer unlockEntry(e)
	m.mu.Lock()
	current := e.rt == rt && !e.gone && e.sb.State == StateRunning && e.sb.AutoRemove
	m.mu.Unlock()
	if !current || rt.idleTime() < m.useInterval || !rt.agentEnded() {
		return
	}
	m.log.Info("the agent of a sandbox with automatic removal ended: stopping the sandbox", "sandbox", rt.name)
	m.checkAtStop(m.ctx, e, idleStopTimeout, cloneStopTimeout, nil)
	if err := m.doStopFor(m.ctx, e, idleStopTimeout, "", ""); err != nil {
		m.log.Warn("cannot stop a sandbox whose agent ended", "sandbox", rt.name, "err", err)
		return
	}
	m.autoRemoveLater(e)
}

// autoRemoveLater is autoRemove for a stop with no operation: a reason to
// keep the sandbox goes to the user as an alert.
func (m *manager) autoRemoveLater(e *entry) {
	sb, _ := m.snapshot(e)
	_, keep, err := m.autoRemove(m.ctx, e)
	if err != nil {
		m.log.Warn("cannot remove a sandbox after its stop", "sandbox", sb.Name, "err", err)
		keep = "Sandpit cannot remove sandbox " + sb.Name + " after its stop: " + asError(err, CodeInternal).Message + ". Remove it: sandpit rm -f " + sb.Name
	}
	if keep != "" {
		m.alert(sb.Name, events.AlertAutoRemove, keep, map[string]string{"sandbox": sb.Name})
	}
}

// autoRemove removes the sandbox of e after a stop when it has AutoRemove.
// The stop counted the work that is only on the sandbox disk (checkAtStop).
// autoRemove returns a text for the user when the sandbox stays although it
// has AutoRemove. The caller holds the operation lock.
func (m *manager) autoRemove(ctx context.Context, e *entry) (removed bool, keep string, err error) {
	sb, _ := m.snapshot(e)
	if !sb.AutoRemove || sb.State != StateStopped {
		return false, "", nil
	}
	unchecked := func() bool { return sb.Review == nil || sb.Review.Unchecked }
	if sb.Mode == ModeReview && unchecked() {
		m.countReview(ctx, e)
		sb, _ = m.snapshot(e)
	}
	next := fmt.Sprintf(" To see them, run: sandpit diff %[1]s. To remove the sandbox, run: sandpit rm %[1]s", sb.Name)
	switch {
	case sb.Clone.Lost() != "":
		return false, fmt.Sprintf("The daemon did not remove sandbox %s, because its clone has %s.%s", sb.Name, sb.Clone.Lost(), next), nil
	case sb.Clone.Unknown():
		return false, fmt.Sprintf("The daemon did not remove sandbox %s, because it could not check the commits and the files of its clone.%s", sb.Name, next), nil
	case sb.Mode != ModeReview:
	case sb.Review != nil && sb.Review.Pending > 0:
		return false, fmt.Sprintf("The daemon did not remove sandbox %s, because you did not apply %s of review mode.%s", sb.Name, countChanges(sb.Review.Pending), next), nil
	case unchecked():
		return false, fmt.Sprintf("The daemon did not remove sandbox %s, because it could not count the changes of review mode.%s", sb.Name, next), nil
	}
	m.log.Info("removing a stopped sandbox (automatic removal)", "sandbox", sb.Name)
	if _, err := m.doRemove(ctx, e, false); err != nil {
		return false, "", err
	}
	return true, "", nil
}

// shortDuration returns d with no zero units at its end, for example 30m in
// place of 30m0s.
func shortDuration(d time.Duration) string {
	s := d.String()
	for _, unit := range []string{"0s", "0m"} {
		if n := len(s) - len(unit); n > 0 && s[n:] == unit && (s[n-1] == 'm' || s[n-1] == 'h') {
			s = s[:n]
		}
	}
	return s
}
