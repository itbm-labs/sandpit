package cli

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"time"

	"github.com/itbm-labs/sandpit/pkg/api"
	"github.com/itbm-labs/sandpit/pkg/client"
)

// This file has the keys of "sandpit approvals --follow" in a terminal. The
// command shows one request at a time, and one key answers it.

// keyGuard is the time after a new request in which a key has no effect. A
// key that the user pressed for the last request must not answer the next
// one: the sandbox selects the time of its requests. Tests change it.
var keyGuard = 400 * time.Millisecond

// The keys that the terminal sends in raw mode for Ctrl+C and Ctrl+D.
const (
	keyCtrlC = 0x03
	keyCtrlD = 0x04
	keyEsc   = 0x1b
)

// keyDecoder finds the keys in the bytes of a terminal in raw mode. It
// drops the sequences of the arrow keys and of the other special keys: the
// sequence of the arrow up ends with "A", which is also a key.
type keyDecoder struct {
	// state is 0 for a key, keyEsc after ESC, '[' in a CSI sequence and 'O'
	// before the last byte of an SS3 sequence.
	state byte
}

// add returns the keys of b.
func (d *keyDecoder) add(b []byte) []byte {
	var out []byte
	for _, c := range b {
		if c == keyCtrlC || c == keyCtrlD {
			d.state = 0
			out = append(out, c)
			continue
		}
		switch d.state {
		case keyEsc:
			switch c {
			case '[', 'O':
				d.state = c
			case keyEsc:
			default:
				d.state = 0 // Alt and a key.
			}
		case '[':
			// The Linux console sends ESC [ [ A for F1.
			if c >= 0x40 && c <= 0x7e && c != '[' {
				d.state = 0
			}
		case 'O':
			d.state = 0
		default:
			if c == keyEsc {
				d.state = keyEsc
				continue
			}
			out = append(out, c)
		}
	}
	return out
}

// rawWriter writes text to a terminal in raw mode, which needs a carriage
// return before each new line.
type rawWriter struct{ w io.Writer }

func (r rawWriter) Write(p []byte) (int, error) {
	if _, err := r.w.Write(bytes.ReplaceAll(p, []byte("\n"), []byte("\r\n"))); err != nil {
		return 0, err
	}
	return len(p), nil
}

// answersKeys tells if approvals --follow reads keys: a person sits at the
// terminal, and the output is for a person.
func (a *app) answersKeys() bool {
	return a.canAsk() && a.term.StdoutIsTerminal() && !a.jsonOut() && !a.quiet
}

// approvalScopes returns the scopes that an allow of ap can have.
func approvalScopes(ap api.Approval) []api.ApprovalAnswerScope {
	switch {
	case isSSHSign(ap), isBrowser(ap):
		return []api.ApprovalAnswerScope{api.ApprovalAnswerScopeOnce, api.ApprovalAnswerScopeSandbox}
	case isKit(ap):
		return []api.ApprovalAnswerScope{api.ApprovalAnswerScopeOnce, api.ApprovalAnswerScopeAlways}
	}
	return []api.ApprovalAnswerScope{api.ApprovalAnswerScopeOnce, api.ApprovalAnswerScopeSandbox, api.ApprovalAnswerScopeAlways}
}

// approvalWants tells what the sandbox of ap wants, for the text "SANDBOX
// wants ...".
func approvalWants(ap api.Approval) string {
	what := approvalTarget(ap)
	switch {
	case isSSHSign(ap):
		return "a signature with " + sshSignTarget(ap.Ssh, true)
	case isBrowser(ap):
		return "to open " + what + " in the browser of the host"
	case isKit(ap):
		return "to use the kits " + what + " with more permissions than their grant"
	}
	return what
}

// approvalPrompt is approvals --follow with keys.
type approvalPrompt struct {
	a *app
	c *client.Client
	// queue has the requests that wait. The command shows the first one.
	queue []api.Approval
	// shown is the ID of the request on the screen, and at the time when
	// the command showed it.
	shown string
	at    time.Time
	// answered has the IDs of the answers of this command: their events
	// are not news.
	answered map[string]bool
}

// answerApprovals shows the requests of list and of stream one at a time,
// and answers them with keys, until the user stops it. The terminal is in
// raw mode.
func (a *app) answerApprovals(ctx context.Context, c *client.Client, stream *client.EventStream, list []api.Approval) error {
	out, errOut := a.out, a.errOut
	a.out, a.errOut = rawWriter{out}, rawWriter{errOut}
	defer func() { a.out, a.errOut = out, errOut }()

	// The end of parent ends the stream. The stream can fail before the end
	// comes to ctx.
	parent := ctx
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	type streamEvent struct {
		ev  api.Event
		err error
	}
	events := make(chan streamEvent)
	go func() {
		for {
			ev, err := stream.Next()
			select {
			case events <- streamEvent{ev, err}:
			case <-ctx.Done():
				return
			}
			if err != nil {
				return
			}
		}
	}()
	keys := make(chan byte)
	go func() {
		// The read of the terminal ends only with the command.
		defer close(keys)
		var dec keyDecoder
		b := make([]byte, 64)
		for {
			n, err := a.stdin.Read(b)
			for _, k := range dec.add(b[:n]) {
				select {
				case keys <- k:
				case <-ctx.Done():
					return
				}
			}
			if err != nil {
				return
			}
		}
	}()

	p := &approvalPrompt{a: a, c: c, queue: slices.Clone(list), answered: map[string]bool{}}
	if len(list) == 0 {
		a.approvalsState(ctx, c)
		fmt.Fprintln(a.out, "Waiting for requests. To stop, press q.")
	}
	p.show()
	for {
		select {
		case <-ctx.Done():
			return nil
		case e := <-events:
			if e.err != nil {
				if parent.Err() != nil {
					return nil
				}
				return e.err
			}
			p.event(e.ev)
		case k, ok := <-keys:
			if !ok {
				return nil // The terminal is gone.
			}
			if k == 'q' || k == keyCtrlC || k == keyCtrlD {
				if n := len(p.queue); n > 0 {
					a.infof("%s without an answer. To see the list, run: %s", plural(n, "request"), a.sandpitCmd("approvals"))
				}
				return nil
			}
			if err := p.key(ctx, k); err != nil {
				return err
			}
		}
	}
}

// show writes the first request of the queue with its keys, when it is not
// on the screen.
func (p *approvalPrompt) show() {
	if len(p.queue) == 0 || p.queue[0].Id == p.shown {
		return
	}
	a, ap := p.a, p.queue[0]
	more := ""
	if n := len(p.queue) - 1; n > 0 {
		more = fmt.Sprintf(" (%d more after it)", n)
	}
	proc := ""
	if ap.Process != nil && str(ap.Process.Command) != "" {
		proc = " [" + oneLine(str(ap.Process.Command))
		if ap.Process.Pid != nil {
			proc += fmt.Sprintf(", PID %d", *ap.Process.Pid)
		}
		proc += "]"
	}
	fmt.Fprintf(a.out, "\n%s wants %s%s. It waits until %s%s.\n",
		clean(ap.Sandbox), oneLine(approvalWants(ap)), proc, ap.ExpiresAt.Local().Format("15:04:05"), more)
	if isKit(ap) {
		a.printKitApproval(ap)
	}
	if w := str(ap.Warning); w != "" {
		a.warnf("%s", oneLine(w))
	}
	var keys []string
	for _, s := range approvalScopes(ap) {
		switch s {
		case api.ApprovalAnswerScopeOnce:
			keys = append(keys, "o: allow once")
		case api.ApprovalAnswerScopeSandbox:
			keys = append(keys, "s: allow for the sandbox")
		case api.ApprovalAnswerScopeAlways:
			keys = append(keys, "A: allow always")
		}
	}
	fmt.Fprintf(a.out, "  %s   d: deny   q: stop\n", strings.Join(keys, "   "))
	p.shown, p.at = ap.Id, time.Now()
}

// remove removes the request id from the queue. It returns false when the
// queue does not have it.
func (p *approvalPrompt) remove(id string) bool {
	n := len(p.queue)
	p.queue = slices.DeleteFunc(p.queue, func(ap api.Approval) bool { return ap.Id == id })
	return len(p.queue) < n
}

// event handles an approval event of the daemon.
func (p *approvalPrompt) event(ev api.Event) {
	var ap api.Approval
	if err := remarshal(ev.Data, &ap); err != nil || ap.Id == "" {
		return
	}
	if ev.Type == "approval.requested" {
		if !p.answered[ap.Id] && !slices.ContainsFunc(p.queue, func(q api.Approval) bool { return q.Id == ap.Id }) {
			p.queue = append(p.queue, ap)
		}
		p.show()
		return
	}
	had := p.remove(ap.Id)
	if p.answered[ap.Id] {
		delete(p.answered, ap.Id)
		return
	}
	if had {
		text := "is " + clean(string(ap.State))
		if ap.State == api.ApprovalStateExpired {
			text = "got no answer in time, so the daemon denied it"
		}
		fmt.Fprintf(p.a.out, "%s for %s %s.\n", oneLine(approvalSubject(ap)), clean(ap.Sandbox), text)
	}
	p.show()
}

// key answers the request on the screen.
func (p *approvalPrompt) key(ctx context.Context, k byte) error {
	a := p.a
	if len(p.queue) == 0 || time.Since(p.at) < keyGuard {
		return nil
	}
	ap := p.queue[0]
	answer := api.ApprovalAnswer{Decision: api.ApprovalAnswerDecisionAllow}
	var scope api.ApprovalAnswerScope
	switch k {
	case 'o':
		scope = api.ApprovalAnswerScopeOnce
	case 's':
		scope = api.ApprovalAnswerScopeSandbox
	case 'A':
		scope = api.ApprovalAnswerScopeAlways
	case 'a':
		if slices.Contains(approvalScopes(ap), api.ApprovalAnswerScopeAlways) {
			a.infof("  To allow always, press A (Shift and a).")
		}
		return nil
	case 'd':
		answer.Decision, scope = api.ApprovalAnswerDecisionDeny, api.ApprovalAnswerScopeOnce
	default:
		return nil
	}
	if !slices.Contains(approvalScopes(ap), scope) {
		a.infof("  This key does not apply to a request of the kind %s.", approvalKind(ap))
		return nil
	}
	answer.Scope = &scope
	p.answered[ap.Id] = true
	res, err := p.c.AnswerApproval(ctx, ap.Id, answer)
	if ctx.Err() != nil {
		return nil
	}
	if client.IsNotFound(err) {
		delete(p.answered, ap.Id)
		if p.remove(ap.Id) {
			fmt.Fprintln(a.out, "The request does not wait now.")
		}
		p.show()
		return nil
	}
	if err != nil {
		// The request can still wait. Show the error and let the user press
		// a key again.
		delete(p.answered, ap.Id)
		var un *client.UnreachableError
		if errors.As(err, &un) {
			return err
		}
		_, msg, hint := classify(err)
		fmt.Fprintf(a.errOut, "Error: %s\n", clean(msg))
		if hint != "" {
			fmt.Fprintf(a.errOut, "Hint: %s\n", clean(hint))
		}
		return nil
	}
	a.printAnswer(res, answer.Decision, scope)
	p.remove(ap.Id)
	p.show()
	return nil
}
