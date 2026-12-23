package sandbox

import (
	"context"
	"encoding/base64"
	"errors"
	"io"
	"io/fs"
	"log/slog"
	"net"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"golang.org/x/crypto/ssh/agent"

	"github.com/itbm-labs/sandpit/internal/backend"
	"github.com/itbm-labs/sandpit/internal/events"
	"github.com/itbm-labs/sandpit/internal/guestproto"
	"github.com/itbm-labs/sandpit/internal/sshagent"
)

// SSH agent forwarding.
//
// A sandbox with SSHAgentConfig.Enabled has an sshRun in its runtime. The
// sshLoop of the runtime keeps one guestproto.OpSSHAgentAccept call open on
// the guest session. The guest agent answers OK at once. When a guest
// program connects to guestproto.SSHAgentSocket, the guest agent writes one
// guestproto.SSHAgentConn frame. Then the stream carries the raw bytes of
// the SSH agent protocol. The daemon writes nothing on the stream before it
// reads that frame, and it closes the stream to end a call that waits.
//
// For each guest connection, the daemon finds the agent socket of the host
// (sshagent.Discover with the ssh_agent.socket setting), connects to it,
// and serves the guest with an sshagent.Filter over that connection. At
// most maxSSHConns guest connections are served at the same time: the loop
// opens the next accept call only when a slot is free, and the guest agent
// keeps the other guest connections in its queue.
//
// The Grants of the sshRun keep the "sandbox" answers. They belong to the
// runtime, so they stay in memory until the sandbox stops. The end of the
// runtime cancels the context of each Filter, which ends the questions
// that wait, and closes the guest streams and the host connections.

const (
	// maxSSHKeys limits the key selectors of a sandbox.
	maxSSHKeys = 16
	// maxSSHKeyLen limits the length of one key selector, in bytes.
	maxSSHKeyLen = 1024
	// maxSSHConns is the largest number of guest connections to the SSH
	// agent that the daemon serves at the same time for one sandbox.
	maxSSHConns = 8
	// sshBackoffMin and sshBackoffMax limit the wait before a new accept
	// call after a failed one.
	sshBackoffMin = 200 * time.Millisecond
	sshBackoffMax = 30 * time.Second
	// sshWarnFailures is the number of accept calls in a series that the
	// guest agent refuses before the loop logs a warning. With the
	// backoff, that is about 3 seconds.
	sshWarnFailures = 5
	// sshDialTimeout limits a connection to the SSH agent of the host.
	sshDialTimeout = 5 * time.Second
	// sshWarnInterval limits the warnings about a host agent that is not
	// available.
	sshWarnInterval = time.Minute
	// sshSignLogInterval limits the info lines about the signature
	// requests of a sandbox that the user does not answer. The guest can
	// send such requests in a loop, and the daemon log has no size limit.
	sshSignLogInterval = time.Second
	// maxSSHCommand and maxSSHUser limit the process data of a guest
	// connection, in bytes.
	maxSSHCommand = 256
	maxSSHUser    = 64
	// maxGuestPID is the largest PID that the daemon keeps from the
	// guest (the PID limit of Linux).
	maxGuestPID = 1 << 22
	// sshKeyHint is the hint for a key selector that is not correct.
	sshKeyHint = "Give each key as its SHA256 fingerprint (SHA256:...), as the path of its public key file, or as its exact comment. Run ssh-add -l to see them."
)

// errSSHOldGuest tells that the guest agent cannot forward the SSH agent.
var errSSHOldGuest = errors.New("the guest agent does not support SSH agent forwarding")

// errNoConfirmer is the error of the Confirmer of a manager with no
// approvals: nobody can answer, so each signature is refused.
var errNoConfirmer = errors.New("no approvals manager can ask for the signature")

// Check checks the settings and returns them in their normal form. A
// configuration that is off has no keys and gives the zero value. A
// configuration that is on has at least one key, no key twice, and an
// explicit Confirm. The error is an *Error with CodeInvalid and a hint.
func (c SSHAgentConfig) Check() (SSHAgentConfig, error) {
	if !c.Enabled {
		if len(c.Keys) > 0 {
			return SSHAgentConfig{}, errInvalid("Turn on SSH agent forwarding, or give no keys.", "SSH keys need SSH agent forwarding")
		}
		return SSHAgentConfig{}, nil
	}
	if len(c.Keys) == 0 {
		return SSHAgentConfig{}, errInvalid(sshKeyHint, "SSH agent forwarding needs at least one key")
	}
	if len(c.Keys) > maxSSHKeys {
		return SSHAgentConfig{}, errInvalid("Give at most "+strconv.Itoa(maxSSHKeys)+" keys.", "too many SSH keys: %d (the limit is %d)", len(c.Keys), maxSSHKeys)
	}
	out := SSHAgentConfig{Enabled: true, Keys: make([]string, 0, len(c.Keys))}
	for i, k := range c.Keys {
		if xerr := checkSSHKey(i+1, k); xerr != nil {
			return SSHAgentConfig{}, xerr
		}
		if !slices.Contains(out.Keys, k) {
			out.Keys = append(out.Keys, k)
		}
	}
	confirm := c.Confirms()
	out.Confirm = &confirm
	return out, nil
}

// checkSSHKey checks the key selector k, the nth of the list.
func checkSSHKey(n int, k string) *Error {
	switch {
	case strings.TrimSpace(k) == "":
		return errInvalid(sshKeyHint, "SSH key %d is empty", n)
	case len(k) > maxSSHKeyLen:
		return errInvalid(sshKeyHint, "SSH key %d is longer than %d bytes", n, maxSSHKeyLen)
	case cleanText(k, maxSSHKeyLen) != k:
		return errInvalid(sshKeyHint, "SSH key %d has a control character, or a space at the start or the end", n)
	case strings.HasPrefix(k, "MD5:"):
		return errInvalid(sshKeyHint, "SSH key %d is an MD5 fingerprint; give the SHA256 fingerprint", n)
	case strings.HasPrefix(k, "SHA256:"):
		sum, err := base64.RawStdEncoding.DecodeString(strings.TrimRight(strings.TrimPrefix(k, "SHA256:"), "="))
		if err != nil || len(sum) != 32 {
			return errInvalid(sshKeyHint, "SSH key %d is not a correct SHA256 fingerprint: %s", n, cleanText(k, 128))
		}
	}
	return nil
}

// checkSSHRequest checks the SSH agent settings of a create request. It
// returns nil for a request with no settings or with forwarding off.
func checkSSHRequest(c *SSHAgentConfig) (*SSHAgentConfig, *Error) {
	if c == nil {
		return nil, nil
	}
	n, err := c.Check()
	if err != nil {
		return nil, asError(err, CodeInvalid)
	}
	if !n.Enabled {
		return nil, nil
	}
	return &n, nil
}

// sameSSHAgent tells if two normal forms give the same forwarding. Nil is
// off. The order of the keys has no effect on the forwarding, so it is
// not compared.
func sameSSHAgent(a, b *SSHAgentConfig) bool {
	if a == nil || !a.Enabled {
		return b == nil || !b.Enabled
	}
	if b == nil || !b.Enabled {
		return false
	}
	ak, bk := slices.Clone(a.Keys), slices.Clone(b.Keys)
	slices.Sort(ak)
	slices.Sort(bk)
	return slices.Equal(ak, bk) && a.Confirms() == b.Confirms()
}

// checkReuseSSH refuses a create that gives SSH agent settings that are not
// the settings of the sandbox sb that the create uses. want is the normal
// form of the request, and given tells if the request has settings. The
// caller holds m.mu.
func checkReuseSSH(sb *Sandbox, given bool, want *SSHAgentConfig) *Error {
	if !given || sameSSHAgent(sb.SSHAgent, want) {
		return nil
	}
	return newError(CodeConflict,
		"The SSH agent settings are fixed at create. Remove the sandbox (sandpit rm "+sb.Name+") and make it again, or give another name.",
		"sandbox %s exists with other SSH agent settings", sb.Name)
}

// cloneSSHAgent returns a deep copy of c.
func cloneSSHAgent(c *SSHAgentConfig) *SSHAgentConfig {
	if c == nil {
		return nil
	}
	out := *c
	out.Keys = slices.Clone(c.Keys)
	if c.Confirm != nil {
		v := *c.Confirm
		out.Confirm = &v
	}
	return &out
}

// sshForwarding tells if the sandbox forwards the SSH agent.
func sshForwarding(sb *Sandbox) bool { return sb.SSHAgent != nil && sb.SSHAgent.Enabled }

// sshRun is the SSH agent forwarding of a running sandbox.
type sshRun struct {
	cfg SSHAgentConfig
	// grants keeps the "sandbox" answers until the sandbox stops. The
	// filters of all guest connections share it.
	grants sshagent.Grants
	// lastWarn is the time of the last warning about the host agent, in
	// Unix nanoseconds.
	lastWarn atomic.Int64
	// lastSignLog is the time of the last info line about a signature
	// request, in Unix nanoseconds. quietSigns counts the signature
	// requests that got only a debug line since then.
	lastSignLog atomic.Int64
	quietSigns  atomic.Int64
}

// newSSHRun returns the sshRun of a sandbox, or nil when the sandbox does
// not forward the SSH agent. A sandbox whose kits get the SSH agent at this
// boot (ssh-agent@1) gets an sshRun with no forwarding of its own.
func newSSHRun(sb *Sandbox) *sshRun {
	if !sshForwarding(sb) {
		if kitSSHGuest(sb.ID) {
			return &sshRun{}
		}
		return nil
	}
	return &sshRun{cfg: *cloneSSHAgent(sb.SSHAgent)}
}

// sshLoop keeps one accept call open while the sandbox runs, and serves
// each guest connection in its own goroutine. It serves at most
// maxSSHConns connections at the same time. It stops when the sessions
// stop, or when the guest agent cannot forward the SSH agent.
func (rt *runtime) sshLoop() {
	m := rt.m
	slots := make(chan struct{}, maxSSHConns)
	backoff := sshBackoffMin
	failures := 0
	for {
		// With all slots in use, no accept call is open. The guest agent
		// keeps new guest connections in its queue.
		select {
		case slots <- struct{}{}:
		case <-rt.ctx.Done():
			return
		}
		st, proc, err := rt.sshAccept()
		if err != nil {
			<-slots
			if rt.ctx.Err() != nil {
				return
			}
			if errors.Is(err, errSSHOldGuest) {
				m.log.Warn("the guest agent does not support SSH agent forwarding; restart the sandbox to use SSH agent forwarding", "sandbox", rt.name)
				return
			}
			// The guest agent can answer before its boot step makes the
			// socket, so a short series of failures is normal at a start.
			failures++
			var gerr *sshGuestError
			if errors.As(err, &gerr) && failures == sshWarnFailures {
				m.log.Warn("the guest agent refuses SSH agent connections", "sandbox", rt.name, "err", gerr.msg)
			} else {
				m.log.Debug("SSH agent accept call failed", "sandbox", rt.name, "err", cleanText(err.Error(), maxErrText))
			}
			select {
			case <-rt.ctx.Done():
				return
			case <-time.After(backoff):
			}
			backoff = min(backoff*2, sshBackoffMax)
			continue
		}
		backoff, failures = sshBackoffMin, 0
		// sshLoop runs as a goroutine of the runtime, so the counters are
		// not zero here.
		m.rtWG.Add(1)
		rt.wg.Add(1)
		go func() {
			defer m.rtWG.Done()
			defer rt.wg.Done()
			defer func() { <-slots }()
			rt.serveSSH(st, proc)
		}()
	}
}

// sshGuestError is an error answer of the guest agent to an accept call.
// msg is cleaned.
type sshGuestError struct{ msg string }

func (e *sshGuestError) Error() string { return "the guest agent refuses the SSH agent call: " + e.msg }

// sshAccept makes one accept call, and waits until a guest program
// connects. It returns the stream and the process data of the guest
// connection. It returns errSSHOldGuest when the guest agent does not list
// guestproto.FeatureSSHAgent or does not know the call.
func (rt *runtime) sshAccept() (net.Conn, *sshagent.Process, error) {
	features, err := rt.guestFeatures(rt.ctx)
	if err != nil {
		return nil, nil, err
	}
	if !slices.Contains(features, guestproto.FeatureSSHAgent) {
		return nil, nil, errSSHOldGuest
	}
	st, resp, err := rt.stream(rt.ctx, guestproto.Request{Op: guestproto.OpSSHAgentAccept})
	if err != nil {
		if oldGuestText(err.Error()) {
			return nil, nil, errSSHOldGuest
		}
		if resp.Error != "" {
			return nil, nil, &sshGuestError{msg: cleanText(resp.Error, maxErrText)}
		}
		return nil, nil, err
	}
	// Write nothing before the frame. A close ends the call that waits.
	stop := context.AfterFunc(rt.ctx, func() { _ = st.Close() })
	proc, err := readSSHConn(st)
	if !stop() {
		_ = st.Close()
		return nil, nil, backend.ErrNotRunning
	}
	if err != nil {
		_ = st.Close()
		return nil, nil, err
	}
	return st, proc, nil
}

// readSSHConn reads the guestproto.SSHAgentConn frame of an accept stream,
// and returns the process data for the Filter. The frame is untrusted
// guest data: the text is cleaned and cut, and a PID that is not possible
// is dropped. It returns nil process data when the frame has none.
func readSSHConn(r io.Reader) (*sshagent.Process, error) {
	var info guestproto.SSHAgentConn
	if err := guestproto.ReadJSON(r, &info); err != nil {
		return nil, err
	}
	p := &sshagent.Process{
		PID:     info.PID,
		Command: cleanText(info.Command, maxSSHCommand),
		User:    cleanText(info.User, maxSSHUser),
	}
	if p.PID < 0 || p.PID > maxGuestPID {
		p.PID = 0
	}
	if p.PID == 0 && p.Command == "" && p.User == "" {
		return nil, nil
	}
	return p, nil
}

// serveSSH serves one guest connection with a Filter over a new connection
// to the SSH agent of the host. It closes the guest stream at the end. The
// end of the sessions ends it.
func (rt *runtime) serveSSH(st net.Conn, proc *sshagent.Process) {
	if rt.serveKitSSH(st, proc) {
		return
	}
	m, s := rt.m, rt.ssh
	ctx, cancel := context.WithCancel(rt.ctx)
	defer cancel()
	defer st.Close()
	// A deadline ends a read that waits. The close after it is a half
	// close: the guest agent then closes the guest connection.
	stopGuest := context.AfterFunc(ctx, func() { _ = st.SetDeadline(time.Now()) })
	defer stopGuest()

	host, err := rt.dialHostAgent(ctx)
	if err != nil {
		if ctx.Err() == nil {
			s.warnHost(rt, err)
		}
		return
	}
	defer host.Close()
	stopHost := context.AfterFunc(ctx, func() { _ = host.Close() })
	defer stopHost()

	name := rt.name
	opts := sshagent.Options{
		Keys:    slices.Clone(s.cfg.Keys),
		Grants:  &s.grants,
		Process: proc,
		OnSign:  func(ev sshagent.SignEvent) { m.publishSSHSign(s, name, ev) },
	}
	if s.cfg.Confirms() {
		opts.Confirmer = m.sshConfirmer(name)
	}
	f := sshagent.NewFilter(ctx, agent.NewClient(host), opts)
	if err := sshagent.Serve(st, f); err != nil && ctx.Err() == nil {
		// The errors of Serve have no guest data.
		m.log.Debug("an SSH agent connection of the guest ended with an error", "sandbox", name, "err", cleanText(err.Error(), maxErrText))
	}
}

// dialHostAgent connects to the SSH agent of the host. It reads the
// ssh_agent.socket setting each time, so that a change has an effect at
// the next guest connection.
func (rt *runtime) dialHostAgent(ctx context.Context) (net.Conn, error) {
	sock, err := sshagent.Discover(rt.m.settings().SSHAgent.Socket)
	if err != nil {
		return nil, err
	}
	dctx, cancel := context.WithTimeout(ctx, sshDialTimeout)
	defer cancel()
	return sock.Dial(dctx)
}

// warnHost logs that the host agent is not available, at most once in
// sshWarnInterval. The log line has no path: run sandpit doctor for the
// details.
func (s *sshRun) warnHost(rt *runtime, err error) {
	now := time.Now().UnixNano()
	last := s.lastWarn.Load()
	if last != 0 && time.Duration(now-last) < sshWarnInterval || !s.lastWarn.CompareAndSwap(last, now) {
		rt.m.log.Debug("cannot connect to the SSH agent of the host", "sandbox", rt.name, "reason", hostAgentReason(err))
		return
	}
	rt.m.log.Warn("cannot connect to the SSH agent of the host; the guest connection is closed (run sandpit doctor for the details)",
		"sandbox", rt.name, "reason", hostAgentReason(err))
}

// signLogLevel returns the log level of a signature request with this
// reason (sshagent.SignEvent.Reason). A request that the user answers
// gets slog.LevelInfo: the approval limits their number. Each other
// request gets slog.LevelInfo at most once in sshSignLogInterval, and
// slog.LevelDebug for the rest of that time. skipped is the number of
// requests that got slog.LevelDebug since the last info line. It is 0 for
// a debug line.
func (s *sshRun) signLogLevel(reason string) (level slog.Level, skipped int64) {
	if reason != sshagent.ReasonAnswer {
		now := time.Now().UnixNano()
		last := s.lastSignLog.Load()
		if last != 0 && time.Duration(now-last) < sshSignLogInterval || !s.lastSignLog.CompareAndSwap(last, now) {
			s.quietSigns.Add(1)
			return slog.LevelDebug, 0
		}
	}
	return slog.LevelInfo, s.quietSigns.Swap(0)
}

// hostAgentReason returns a short text for an error of dialHostAgent. It
// has no path of the host.
func hostAgentReason(err error) string {
	var de *sshagent.DiscoverError
	if errors.As(err, &de) {
		for _, a := range de.Tried {
			if !errors.Is(a.Err, fs.ErrNotExist) {
				return "an SSH agent socket fails a check or does not answer"
			}
		}
		return "found no SSH agent socket"
	}
	if errors.Is(err, fs.ErrNotExist) {
		return "the SSH agent socket does not exist"
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return "the SSH agent does not answer in time"
	}
	return "the SSH agent socket fails a check or does not answer"
}

// sshConfirmer returns the Confirmer for the signatures of the sandbox
// with this name. With no SignConfirmer, nobody can answer, so the
// Confirmer refuses each signature.
func (m *manager) sshConfirmer(name string) sshagent.Confirmer {
	if m.signConfirmer != nil {
		if c := m.signConfirmer(name); c != nil {
			return c
		}
	}
	return sshagent.ConfirmFunc(func(context.Context, sshagent.SignRequest) (sshagent.Answer, error) {
		return sshagent.Answer{}, errNoConfirmer
	})
}

// sshSignEvent is the data of an ssh.signature event
// (events.TypeSSHSignature). It never holds the data to sign.
type sshSignEvent struct {
	Sandbox     string `json:"sandbox"`
	Fingerprint string `json:"fingerprint"`
	Comment     string `json:"comment"`
	Purpose     string `json:"purpose"`
	Decision    string `json:"decision"`
	Scope       string `json:"scope"`
}

// publishSSHSign logs a signature request of the sandbox with this name,
// and sends an ssh.signature event. s is the SSH agent forwarding of the
// sandbox (see signLogLevel).
func (m *manager) publishSSHSign(s *sshRun, name string, ev sshagent.SignEvent) {
	data := sshSignEvent{
		Sandbox:     name,
		Fingerprint: cleanText(ev.Fingerprint, 128),
		Comment:     cleanText(ev.Comment, 256),
		Purpose:     cleanText(ev.Purpose, 32),
		Decision:    cleanText(ev.Decision, 32),
		Scope:       cleanText(ev.Scope, 32),
	}
	level, skipped := s.signLogLevel(ev.Reason)
	m.log.Log(context.Background(), level, "SSH signature request", "sandbox", name, "fingerprint", data.Fingerprint, "purpose", data.Purpose,
		"decision", data.Decision, "scope", data.Scope, "reason", cleanText(ev.Reason, 32), "skipped", skipped)
	if m.bus == nil {
		return
	}
	m.bus.Publish(events.Event{Type: events.TypeSSHSignature, Sandbox: name, Data: data})
}
