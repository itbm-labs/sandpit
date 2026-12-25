//go:build linux

package agent

import (
	"net"
	"time"

	"github.com/itbm-labs/sandpit/internal/guestproto"
)

// readyTimeout limits how long a request waits for the boot steps.
const readyTimeout = 5 * time.Minute

// bootStep runs one boot step, as step does. The health answer names the
// step while it runs (guestproto.Response.Boot).
func (a *agent) bootStep(name string, fn func()) {
	a.booting.Store(&name)
	a.step(name, fn)
}

// bootDone ends the boot steps: the requests that wait run now.
func (a *agent) bootDone() {
	a.booting.Store(nil)
	close(a.ready)
}

// bootStepName returns the boot step that runs, or "" after the boot steps.
func (a *agent) bootStepName() string {
	if name := a.booting.Load(); name != nil {
		return *name
	}
	return ""
}

// waitReady waits until the boot steps end, and returns the stream for the
// rest of the request. It returns nil when the request must not run: the
// client closed the stream or lost its connection, the guest stops, or the
// boot steps take too long. A command of a client that has gone must not
// run later, when nobody waits for it.
func (a *agent) waitReady(req guestproto.Request, st net.Conn) net.Conn {
	select {
	case <-a.ready:
		return st
	default:
	}
	// The client sends nothing before the response, so this read ends only
	// when the client closes the stream. Data can only come from a client
	// of another version: it goes back in front of the stream.
	first := make(chan streamRead, 1)
	go func() {
		buf := make([]byte, 4<<10)
		n, err := st.Read(buf)
		first <- streamRead{buf: buf[:n], err: err}
	}()
	limit := time.NewTimer(readyTimeout)
	defer limit.Stop()
	var r streamRead
	select {
	case r = <-first:
		if len(r.buf) == 0 {
			a.dropRequest(req)
			return nil
		}
		select {
		case <-a.ready:
		case <-a.quit:
			_ = guestproto.WriteJSON(st, errResp("the guest is shutting down"))
			return nil
		case <-limit.C:
			_ = guestproto.WriteJSON(st, errResp("the guest is not ready"))
			return nil
		}
	case <-a.ready:
		// Stop the read, but keep what it got.
		_ = st.SetReadDeadline(time.Unix(1, 0))
		r = <-first
		_ = st.SetReadDeadline(time.Time{})
	case <-a.quit:
		_ = guestproto.WriteJSON(st, errResp("the guest is shutting down"))
		return nil
	case <-limit.C:
		_ = guestproto.WriteJSON(st, errResp("the guest is not ready"))
		return nil
	}
	if len(r.buf) > 0 {
		r.err = nil // the next read gives it again
		data := make(chan streamRead, 1)
		data <- r
		return &prefixConn{Conn: st, first: data}
	}
	if !isTimeout(r.err) {
		a.dropRequest(req)
		return nil
	}
	return st
}

// dropRequest logs a request that does not run because its client has gone.
func (a *agent) dropRequest(req guestproto.Request) {
	a.log.printf("dropped the request %q: the client closed it before the boot steps ended", req.Op)
}
