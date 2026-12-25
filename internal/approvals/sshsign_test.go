package approvals

import (
	"context"
	"crypto/ed25519"
	"encoding/json"
	"errors"
	"net/netip"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/agent"

	"github.com/itbm-labs/sandpit/internal/events"
	"github.com/itbm-labs/sandpit/internal/policy"
	"github.com/itbm-labs/sandpit/internal/sshagent"
)

const testFP = "SHA256:47DEQpj8HBSa+/TImW+5JCeuQeRkm5NMpJWZG3hSuFU"

type signOutcome struct {
	allow bool
	scope string
	err   error
}

func signReq(sandbox string) Request {
	return Request{
		Sandbox: sandbox,
		Process: &ProcessInfo{PID: 7, Command: "ssh", User: "agent"},
		SSH: &SSHSign{
			KeyFingerprint: testFP,
			KeyType:        "ssh-ed25519",
			KeyComment:     "me@laptop",
			Purpose:        sshagent.PurposeAuth,
			User:           "git",
			ServerHostKey:  "SHA256:host",
			// A verified host key gives no host key warning.
			ServerHostKeyVerified: true,
		},
	}
}

func askSignAsync(m *Manager, ctx context.Context, req Request) <-chan signOutcome {
	ch := make(chan signOutcome, 1)
	go func() {
		a, sc, err := m.AskSignature(ctx, req)
		ch <- signOutcome{a, sc, err}
	}()
	return ch
}

func recvSign(t *testing.T, ch <-chan signOutcome) signOutcome {
	t.Helper()
	select {
	case r := <-ch:
		return r
	case <-time.After(30 * time.Second):
		t.Fatal("AskSignature did not return")
		return signOutcome{}
	}
}

// The scopes of a signature answer: "once" and "sandbox" allow, "always"
// is not valid, and no answer adds a rule.
func TestSignatureScopes(t *testing.T) {
	tests := []struct {
		name    string
		answer  Answer
		wantErr string
		allow   bool
		scope   string
		state   string
	}{
		{"allow once", Answer{Decision: policy.Allow, Scope: ScopeOnce}, "", true, ScopeOnce, StateAllowed},
		{"allow default scope", Answer{Decision: policy.Allow}, "", true, ScopeOnce, StateAllowed},
		{"allow sandbox", Answer{Decision: policy.Allow, Scope: ScopeSandbox}, "", true, ScopeSandbox, StateAllowed},
		{"allow always", Answer{Decision: policy.Allow, Scope: ScopeAlways}, "scope once or sandbox, not always", false, "", ""},
		{"deny", Answer{Decision: policy.Deny}, "", false, ScopeOnce, StateDenied},
		{"deny once", Answer{Decision: policy.Deny, Scope: ScopeOnce}, "", false, ScopeOnce, StateDenied},
		{"deny sandbox", Answer{Decision: policy.Deny, Scope: ScopeSandbox}, "scope must be once", false, "", ""},
		{"deny always", Answer{Decision: policy.Deny, Scope: ScopeAlways}, "scope must be once", false, "", ""},
		{"unknown scope", Answer{Decision: policy.Allow, Scope: "forever"}, "scope must be once, sandbox or always", false, "", ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			rules := &fakeRules{}
			bus := events.NewBus(0)
			evs, cancel := bus.Subscribe(events.Filter{})
			defer cancel()
			m := newTestManager(rules, bus, time.Minute)
			ch := askSignAsync(m, context.Background(), signReq("box"))
			p := waitPending(t, m, 1)[0]
			// Wait for the request event before the answer. The caller
			// publishes it after the approval shows in List, so an early
			// answer could publish its event first.
			nextEvent := func() events.Event {
				t.Helper()
				select {
				case ev := <-evs:
					if pd, ok := ev.Data.(Pending); !ok || pd.ID != p.ID || pd.Kind != KindSSHSign || pd.SSH == nil {
						t.Errorf("event %+v", ev)
					}
					return ev
				case <-time.After(5 * time.Second):
					t.Fatal("no approval event")
					return events.Event{}
				}
			}
			if ev := nextEvent(); ev.Type != events.TypeApprovalRequested {
				t.Errorf("first event %s", ev.Type)
			}
			if p.Kind != KindSSHSign || p.Sandbox != "box" || p.Host != "" || p.IP != "" || p.Port != 0 || p.PathType != "" || p.State != StatePending {
				t.Errorf("pending %+v", p)
			}
			want := SSHSign{KeyFingerprint: testFP, KeyType: "ssh-ed25519", KeyComment: "me@laptop", Purpose: sshagent.PurposeAuth, User: "git", ServerHostKey: "SHA256:host", ServerHostKeyVerified: true}
			if p.SSH == nil || *p.SSH != want {
				t.Errorf("ssh %+v, want %+v", p.SSH, want)
			}
			if p.Process == nil || p.Process.Command != "ssh" || p.Process.PID != 7 {
				t.Errorf("process %+v", p.Process)
			}
			if p.Warning != warnSignScope {
				t.Errorf("warning %q", p.Warning)
			}

			got, err := m.Answer(p.ID, tt.answer)
			if tt.wantErr != "" {
				if !errors.Is(err, ErrInvalidAnswer) || !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("answer: %v, want %q", err, tt.wantErr)
				}
				// The approval keeps waiting for a valid answer.
				if n := len(m.List()); n != 1 {
					t.Fatalf("%d approvals wait after an invalid answer", n)
				}
				if _, err := m.Answer(p.ID, Answer{Decision: policy.Deny}); err != nil {
					t.Fatal(err)
				}
				if r := recvSign(t, ch); r.allow || r.scope != ScopeOnce || r.err != nil {
					t.Errorf("AskSignature = %+v after the deny", r)
				}
				if added := rules.all(); len(added) != 0 {
					t.Errorf("rules added: %+v", added)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if got.State != tt.state || got.Kind != KindSSHSign || got.SSH == nil {
				t.Errorf("answer %+v", got)
			}
			r := recvSign(t, ch)
			if r.allow != tt.allow || r.scope != tt.scope || r.err != nil {
				t.Errorf("AskSignature = %+v, want %v %s", r, tt.allow, tt.scope)
			}
			if added := rules.all(); len(added) != 0 {
				t.Errorf("a signature answer added rules: %+v", added)
			}
			if n := len(m.List()); n != 0 {
				t.Errorf("%d approvals wait after the answer", n)
			}
			if _, err := m.Answer(p.ID, tt.answer); !errors.Is(err, ErrNotFound) {
				t.Errorf("second answer: %v", err)
			}
			if ev := nextEvent(); ev.Type != events.TypeApprovalResolved || ev.Data.(Pending).State != tt.state {
				t.Errorf("second event %s %+v", ev.Type, ev.Data)
			}
		})
	}
}

// A timeout and the end of ctx are both a deny. The timeout is an answer;
// the end of ctx is an error.
func TestSignatureTimeout(t *testing.T) {
	tests := []struct {
		name    string
		timeout time.Duration
		cancel  bool
		wantErr error
	}{
		{"timeout", 50 * time.Millisecond, false, nil},
		{"context end", time.Minute, true, context.Canceled},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			bus := events.NewBus(0)
			evs, unsub := bus.Subscribe(events.Filter{Types: []string{events.TypeApprovalResolved}})
			defer unsub()
			m := newTestManager(&fakeRules{}, bus, tt.timeout)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			ch := askSignAsync(m, ctx, signReq("box"))
			if tt.cancel {
				// Only with the long timeout: a short one can end the
				// approval before List shows it.
				waitPending(t, m, 1)
				cancel()
			}
			r := recvSign(t, ch)
			if r.allow || r.scope != ScopeOnce || !errors.Is(r.err, tt.wantErr) || (tt.wantErr == nil) != (r.err == nil) {
				t.Errorf("AskSignature = %+v, want deny with error %v", r, tt.wantErr)
			}
			select {
			case ev := <-evs:
				if p := ev.Data.(Pending); p.State != StateExpired || p.Kind != KindSSHSign {
					t.Errorf("resolved %+v", p)
				}
			case <-time.After(5 * time.Second):
				t.Fatal("no resolved event")
			}
			// Nothing waits: no rule can come from a signature approval.
			if n := len(m.List()); n != 0 {
				t.Errorf("%d approvals wait", n)
			}
		})
	}
}

// Signature requests are never joined, also when they are the same.
func TestSignatureNeverJoins(t *testing.T) {
	m := newTestManager(&fakeRules{}, nil, time.Minute)
	var chans []<-chan signOutcome
	for range 3 {
		chans = append(chans, askSignAsync(m, context.Background(), signReq("box")))
	}
	list := waitPending(t, m, 3)
	ids := map[string]bool{}
	for _, p := range list {
		ids[p.ID] = true
	}
	if len(ids) != 3 {
		t.Fatalf("IDs %v", ids)
	}
	// An answer to one approval answers one caller only.
	if _, err := m.Answer(list[0].ID, Answer{Decision: policy.Allow, Scope: ScopeSandbox}); err != nil {
		t.Fatal(err)
	}
	waitPending(t, m, 2)
	for _, p := range m.List() {
		if _, err := m.Answer(p.ID, Answer{Decision: policy.Deny}); err != nil {
			t.Fatal(err)
		}
	}
	var allowed, denied int
	for _, ch := range chans {
		if r := recvSign(t, ch); r.allow {
			allowed++
		} else {
			denied++
		}
	}
	if allowed != 1 || denied != 2 {
		t.Errorf("%d allowed, %d denied", allowed, denied)
	}
}

// Signature and network approvals count in one limit for each sandbox.
func TestSignatureLimit(t *testing.T) {
	tests := []struct {
		name       string
		network    []string // hosts of the network approvals that wait first
		signatures int      // signature approvals that wait first
	}{
		{"signatures only", nil, 3},
		{"network first", []string{"a.example", "b.example"}, 1},
		{"one network", []string{"a.example"}, 2},
		{"network only", []string{"a.example", "b.example", "c.example"}, 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			m := NewManager(Options{Rules: &fakeRules{}, Timeout: func() time.Duration { return time.Minute }, MaxPendingPerSandbox: 3})
			var nets []<-chan result
			var signs []<-chan signOutcome
			for _, h := range tt.network {
				nets = append(nets, askAsync(m, context.Background(), Request{Sandbox: "box", Host: h, Port: 443}))
				waitPending(t, m, len(nets))
			}
			for range tt.signatures {
				signs = append(signs, askSignAsync(m, context.Background(), signReq("box")))
				waitPending(t, m, len(nets)+len(signs))
			}
			// The limit is full: a new signature and a new network request
			// get a deny at once.
			start := time.Now()
			if a, sc, err := m.AskSignature(context.Background(), signReq("box")); a || sc != ScopeOnce || !errors.Is(err, ErrTooManyPending) {
				t.Errorf("signature over the limit = %v %s %v", a, sc, err)
			}
			if a, id := m.Ask(context.Background(), Request{Sandbox: "box", Host: "d.example", Port: 443}); a != policy.Deny || id != policy.RuleApprovalDenied {
				t.Errorf("network over the limit = %s %s", a, id)
			}
			if d := time.Since(start); d > 20*time.Second {
				t.Errorf("the requests over the limit waited %v", d)
			}
			// A network request that joins an approval is not limited: it
			// waits until its ctx ends, and it adds no approval. The call
			// is synchronous, so that it cannot join after the answers.
			if len(tt.network) > 0 {
				jctx, jcancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
				a, _ := m.Ask(jctx, Request{Sandbox: "box", Host: tt.network[0], Port: 443})
				if jctx.Err() == nil {
					t.Errorf("a request that joins an approval got %s at once", a)
				}
				jcancel()
				waitPending(t, m, len(tt.network)+tt.signatures)
			}
			// Another sandbox has its own limit.
			other := askSignAsync(m, context.Background(), signReq("box2"))
			waitPending(t, m, 4)
			for _, p := range m.List() {
				if _, err := m.Answer(p.ID, Answer{Decision: policy.Allow}); err != nil {
					t.Fatal(err)
				}
			}
			for _, ch := range nets {
				if r := recv(t, ch); r.action != policy.Allow {
					t.Errorf("Ask = %+v", r)
				}
			}
			for _, ch := range append(signs, other) {
				if r := recvSign(t, ch); !r.allow || r.err != nil {
					t.Errorf("AskSignature = %+v", r)
				}
			}
			// The limit is free again.
			ch := askSignAsync(m, context.Background(), signReq("box"))
			p := waitPending(t, m, 1)[0]
			if _, err := m.Answer(p.ID, Answer{Decision: policy.Deny}); err != nil {
				t.Fatal(err)
			}
			if r := recvSign(t, ch); r.allow || r.err != nil {
				t.Errorf("AskSignature = %+v", r)
			}
		})
	}
}

func TestSignatureBadRequests(t *testing.T) {
	m := newTestManager(&fakeRules{}, nil, time.Minute)
	noKey := signReq("box")
	noKey.SSH.KeyFingerprint = ""
	tests := []struct {
		name string
		req  Request
	}{
		{"no sandbox", signReq("")},
		{"no ssh data", Request{Sandbox: "box"}},
		{"no fingerprint", noKey},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if a, sc, err := m.AskSignature(context.Background(), tt.req); a || sc != ScopeOnce || !errors.Is(err, ErrInvalidRequest) {
				t.Errorf("AskSignature = %v %s %v", a, sc, err)
			}
		})
	}
	done, cancel := context.WithCancel(context.Background())
	cancel()
	if a, _, err := m.AskSignature(done, signReq("box")); a || !errors.Is(err, context.Canceled) {
		t.Errorf("AskSignature with an ended context = %v %v", a, err)
	}
	if n := len(m.List()); n != 0 {
		t.Errorf("%d approvals after bad requests", n)
	}
}

// Ask is for network approvals: a signature kind gets a deny, and the
// network fields of a signature request are not kept.
func TestKindsStaySeparate(t *testing.T) {
	m := newTestManager(&fakeRules{}, nil, time.Minute)
	if a, id := m.Ask(context.Background(), Request{Kind: KindSSHSign, Sandbox: "box", Host: "a.example", Port: 443}); a != policy.Deny || id != policy.RuleApprovalDenied {
		t.Errorf("Ask with the signature kind = %s %s", a, id)
	}
	if n := len(m.List()); n != 0 {
		t.Fatalf("%d approvals", n)
	}

	// A network request with an explicit kind works, and gets no SSH data.
	req := Request{Kind: KindNetwork, Sandbox: "box", Host: "a.example", Port: 443, SSH: &SSHSign{KeyFingerprint: testFP}}
	ch := askAsync(m, context.Background(), req)
	p := waitPending(t, m, 1)[0]
	if p.Kind != KindNetwork || p.SSH != nil {
		t.Errorf("network approval %+v", p)
	}
	// A signature does not join the network approval of the same sandbox.
	sreq := signReq("box")
	sreq.Host, sreq.IP, sreq.Port, sreq.PathType = "a.example", netip.MustParseAddr("1.2.3.4"), 443, "forward"
	sch := askSignAsync(m, context.Background(), sreq)
	list := waitPending(t, m, 2)
	var sp Pending
	for _, x := range list {
		if x.Kind == KindSSHSign {
			sp = x
		}
	}
	if sp.Host != "" || sp.IP != "" || sp.Port != 0 || sp.PathType != "" {
		t.Errorf("signature approval keeps network fields: %+v", sp)
	}
	// The network approval keeps its port check: a "sandbox" answer adds a
	// rule for the host and port only.
	if _, err := m.Answer(p.ID, Answer{Decision: policy.Allow, Scope: ScopeSandbox}); err != nil {
		t.Fatal(err)
	}
	if _, err := m.Answer(sp.ID, Answer{Decision: policy.Allow, Scope: ScopeSandbox}); err != nil {
		t.Fatal(err)
	}
	if r := recv(t, ch); r.action != policy.Allow || r.ruleID == policy.RuleApprovalOnce {
		t.Errorf("Ask = %+v", r)
	}
	if r := recvSign(t, sch); !r.allow || r.scope != ScopeSandbox {
		t.Errorf("AskSignature = %+v", r)
	}
}

func TestSignatureWarning(t *testing.T) {
	tests := []struct {
		name string
		ssh  SSHSign
		want []string
		not  []string
	}{
		{"login with a checked host key", SSHSign{Purpose: sshagent.PurposeAuth, ServerHostKey: "SHA256:h", ServerHostKeyVerified: true},
			[]string{warnSignScope}, []string{warnSignHostKey, warnSignUnknown}},
		{"login with a host key from the guest", SSHSign{Purpose: sshagent.PurposeAuth, ServerHostKey: "SHA256:h"},
			[]string{warnSignHostKey, warnSignScope}, []string{warnSignUnknown}},
		{"login with no host key", SSHSign{Purpose: sshagent.PurposeAuth},
			[]string{warnSignScope}, []string{warnSignHostKey, warnSignUnknown}},
		{"sshsig", SSHSign{Purpose: sshagent.PurposeSSHSig, Namespace: "git"},
			[]string{warnSignScope}, []string{warnSignHostKey, warnSignUnknown}},
		{"unknown", SSHSign{Purpose: sshagent.PurposeUnknown},
			[]string{warnSignUnknown, warnSignScope}, []string{warnSignHostKey}},
		{"no purpose", SSHSign{},
			[]string{warnSignUnknown, warnSignScope}, nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := signWarning(&tt.ssh)
			for _, w := range tt.want {
				if !strings.Contains(got, w) {
					t.Errorf("warning %q has no %q", got, w)
				}
			}
			for _, w := range tt.not {
				if strings.Contains(got, w) {
					t.Errorf("warning %q has %q", got, w)
				}
			}
		})
	}
}

func TestSignatureTextIsCleaned(t *testing.T) {
	m := newTestManager(&fakeRules{}, nil, time.Minute)
	req := signReq("box")
	req.SSH.KeyComment = "me\x1b[31m@laptop\n" + strings.Repeat("x", 1000)
	req.SSH.User = "git\x00"
	req.SSH.Namespace = "\u009bgit"
	req.SSH.Purpose = "ssh-auth\r"
	req.Process.Command = "ssh\x07"
	ch := askSignAsync(m, context.Background(), req)
	p := waitPending(t, m, 1)[0]
	s := p.SSH
	if strings.ContainsAny(s.KeyComment, "\x1b\n") || len(s.KeyComment) > maxProcessText || s.User != "git?" || s.Namespace != "?git" || s.Purpose != "ssh-auth?" || p.Process.Command != "ssh?" {
		t.Errorf("not clean: %+v, process %+v", s, p.Process)
	}
	// The caller's data is not changed, and List returns copies.
	if req.SSH.User != "git\x00" {
		t.Error("AskSignature changed the request")
	}
	p.SSH.User = "changed"
	if m.List()[0].SSH.User == "changed" {
		t.Error("List returned shared data")
	}
	m.Answer(p.ID, Answer{Decision: policy.Deny}) //nolint:errcheck // The test checks the result of AskSignature.
	recvSign(t, ch)
}

// The JSON of a signature approval has the names of the API model, and a
// host and port that are empty.
func TestSignatureJSON(t *testing.T) {
	m := newTestManager(&fakeRules{}, nil, time.Minute)
	ch := askSignAsync(m, context.Background(), signReq("box"))
	p := waitPending(t, m, 1)[0]
	b, err := json.Marshal(p)
	if err != nil {
		t.Fatal(err)
	}
	var got map[string]any
	if err := json.Unmarshal(b, &got); err != nil {
		t.Fatal(err)
	}
	if got["kind"] != "ssh-sign" || got["host"] != "" || got["port"] != float64(0) {
		t.Errorf("JSON %s", b)
	}
	ssh, _ := got["ssh"].(map[string]any)
	for k, v := range map[string]string{"key_fingerprint": testFP, "key_type": "ssh-ed25519", "key_comment": "me@laptop", "purpose": "ssh-auth", "user": "git", "server_host_key": "SHA256:host"} {
		if ssh[k] != v {
			t.Errorf("ssh.%s = %v, want %s", k, ssh[k], v)
		}
	}
	if _, ok := ssh["server_host_key_verified"]; ok || len(ssh) != 6 {
		t.Errorf("ssh JSON %v", ssh)
	}
	m.Answer(p.ID, Answer{Decision: policy.Deny}) //nolint:errcheck // The test checks the JSON only.
	recvSign(t, ch)

	// A network approval has the kind network.
	nch := askAsync(m, context.Background(), Request{Sandbox: "box", Host: "a.example", Port: 443})
	np := waitPending(t, m, 1)[0]
	b, _ = json.Marshal(np)
	if !strings.Contains(string(b), `"kind":"network"`) || strings.Contains(string(b), `"ssh"`) {
		t.Errorf("network JSON %s", b)
	}
	m.Answer(np.ID, Answer{Decision: policy.Deny}) //nolint:errcheck // The test checks the JSON only.
	recv(t, nch)
}

// The scopes of the two packages are the same strings, so that the answer
// of the user reaches the Filter unchanged.
func TestScopesMatchSSHAgent(t *testing.T) {
	if ScopeOnce != sshagent.ScopeOnce || ScopeSandbox != sshagent.ScopeSandbox {
		t.Errorf("scopes %q %q, sshagent %q %q", ScopeOnce, ScopeSandbox, sshagent.ScopeOnce, sshagent.ScopeSandbox)
	}
}

func TestSignConfirmer(t *testing.T) {
	m := newTestManager(&fakeRules{}, nil, time.Minute)
	c := m.SignConfirmer("box")
	type res struct {
		a   sshagent.Answer
		err error
	}
	confirm := func(ctx context.Context, req sshagent.SignRequest) <-chan res {
		ch := make(chan res, 1)
		go func() {
			a, err := c.ConfirmSign(ctx, req)
			ch <- res{a, err}
		}()
		return ch
	}
	sreq := sshagent.SignRequest{
		Fingerprint: testFP, KeyType: "ssh-ed25519", Comment: "me@laptop", Purpose: sshagent.PurposeAuth,
		User: "git", ServerHostKey: "SHA256:host", Process: &sshagent.Process{PID: 9, Command: "git", User: "agent"},
	}
	tests := []struct {
		name   string
		answer Answer
		want   sshagent.Answer
	}{
		{"allow once", Answer{Decision: policy.Allow}, sshagent.Answer{Allow: true, Scope: sshagent.ScopeOnce}},
		{"allow sandbox", Answer{Decision: policy.Allow, Scope: ScopeSandbox}, sshagent.Answer{Allow: true, Scope: sshagent.ScopeSandbox}},
		{"deny", Answer{Decision: policy.Deny}, sshagent.Answer{Allow: false, Scope: sshagent.ScopeOnce}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ch := confirm(context.Background(), sreq)
			p := waitPending(t, m, 1)[0]
			want := SSHSign{KeyFingerprint: testFP, KeyType: "ssh-ed25519", KeyComment: "me@laptop", Purpose: sshagent.PurposeAuth, User: "git", ServerHostKey: "SHA256:host"}
			if p.Kind != KindSSHSign || p.Sandbox != "box" || p.SSH == nil || *p.SSH != want {
				t.Errorf("pending %+v ssh %+v", p, p.SSH)
			}
			if p.Process == nil || p.Process.PID != 9 || p.Process.Command != "git" || p.Process.User != "agent" {
				t.Errorf("process %+v", p.Process)
			}
			if !strings.Contains(p.Warning, warnSignHostKey) {
				t.Errorf("warning %q", p.Warning)
			}
			if _, err := m.Answer(p.ID, tt.answer); err != nil {
				t.Fatal(err)
			}
			select {
			case r := <-ch:
				if r.err != nil || r.a != tt.want {
					t.Errorf("ConfirmSign = %+v %v, want %+v", r.a, r.err, tt.want)
				}
			case <-time.After(5 * time.Second):
				t.Fatal("ConfirmSign did not return")
			}
		})
	}

	// An error of AskSignature is an error of ConfirmSign.
	ctx, cancel := context.WithCancel(context.Background())
	ch := confirm(ctx, sreq)
	waitPending(t, m, 1)
	cancel()
	if r := <-ch; r.err == nil || r.a.Allow {
		t.Errorf("ConfirmSign after the end of ctx = %+v %v", r.a, r.err)
	}
	if _, err := c.ConfirmSign(context.Background(), sshagent.SignRequest{}); !errors.Is(err, ErrInvalidRequest) {
		t.Errorf("ConfirmSign with no key: %v", err)
	}
}

// The Filter of package sshagent asks through SignConfirmer, and keeps the
// grant of a "sandbox" answer.
func TestSignConfirmerWithFilter(t *testing.T) {
	seed := make([]byte, ed25519.SeedSize)
	priv := ed25519.NewKeyFromSeed(seed)
	signer, err := ssh.NewSignerFromKey(priv)
	if err != nil {
		t.Fatal(err)
	}
	kr := agent.NewKeyring().(agent.ExtendedAgent)
	if err := kr.Add(agent.AddedKey{PrivateKey: priv, Comment: "work"}); err != nil {
		t.Fatal(err)
	}
	fp := ssh.FingerprintSHA256(signer.PublicKey())

	bus := events.NewBus(0)
	evs, unsub := bus.Subscribe(events.Filter{Types: []string{events.TypeApprovalRequested}})
	defer unsub()
	m := newTestManager(&fakeRules{}, bus, time.Minute)
	var grants sshagent.Grants
	signed := make(chan sshagent.SignEvent, 4)
	f := sshagent.NewFilter(context.Background(), kr, sshagent.Options{
		Keys:      []string{fp},
		Confirmer: m.SignConfirmer("box"),
		Grants:    &grants,
		OnSign:    func(ev sshagent.SignEvent) { signed <- ev },
	})
	data := []byte("data to sign")
	type res struct {
		sig *ssh.Signature
		err error
	}
	sign := func() <-chan res {
		ch := make(chan res, 1)
		go func() {
			sig, err := f.Sign(signer.PublicKey(), data)
			ch <- res{sig, err}
		}()
		return ch
	}

	// A deny gives an error, and keeps no grant.
	ch := sign()
	p := waitPending(t, m, 1)[0]
	if p.SSH == nil || p.SSH.KeyFingerprint != fp || p.SSH.KeyComment != "work" || p.SSH.Purpose != sshagent.PurposeUnknown || !strings.Contains(p.Warning, warnSignUnknown) {
		t.Errorf("pending %+v ssh %+v", p, p.SSH)
	}
	if _, err := m.Answer(p.ID, Answer{Decision: policy.Deny}); err != nil {
		t.Fatal(err)
	}
	if r := <-ch; !errors.Is(r.err, sshagent.ErrDenied) {
		t.Errorf("Sign after a deny: %v", r.err)
	}
	if ev := <-signed; ev.Decision != sshagent.DecisionDenied || ev.Reason != sshagent.ReasonAnswer {
		t.Errorf("sign event %+v", ev)
	}

	// A "sandbox" allow signs, and the next signature needs no question.
	ch = sign()
	p = waitPending(t, m, 1)[0]
	if _, err := m.Answer(p.ID, Answer{Decision: policy.Allow, Scope: ScopeSandbox}); err != nil {
		t.Fatal(err)
	}
	r := <-ch
	if r.err != nil {
		t.Fatal(r.err)
	}
	if err := signer.PublicKey().Verify(data, r.sig); err != nil {
		t.Errorf("signature: %v", err)
	}
	if ev := <-signed; ev.Decision != sshagent.DecisionAllowed || ev.Scope != sshagent.ScopeSandbox {
		t.Errorf("sign event %+v", ev)
	}
	if !grants.Has(fp) {
		t.Error("no grant after a sandbox answer")
	}
	if r := <-sign(); r.err != nil {
		t.Fatalf("Sign with a grant: %v", r.err)
	}
	if ev := <-signed; ev.Reason != sshagent.ReasonGrant {
		t.Errorf("sign event %+v", ev)
	}
	// Two questions only: the grant asked no third one.
	if n := len(evs); n != 2 {
		t.Errorf("%d approval requests, want 2", n)
	}
}

// FuzzSignatureText checks that the text of a signature approval from any
// guest data has no control characters, is valid UTF-8 and has a length
// limit.
func FuzzSignatureText(f *testing.F) {
	f.Add("SHA256:abc", "me@laptop", "ssh-auth", "git", "git", "SHA256:host", "ssh", false)
	f.Add("\x1b[31m", "\n\r\x00", "\u009b", "\xff\xfe", strings.Repeat("é", 300), "", "\x7f", true)
	f.Fuzz(func(t *testing.T, fp, comment, purpose, user, ns, hostKey, cmd string, verified bool) {
		s := cleanSSH(&SSHSign{KeyFingerprint: fp, KeyType: fp, KeyComment: comment, Purpose: purpose, User: user, Namespace: ns, ServerHostKey: hostKey, ServerHostKeyVerified: verified})
		pi := cleanProcess(&ProcessInfo{Command: cmd, User: user})
		for _, v := range []string{s.KeyFingerprint, s.KeyType, s.KeyComment, s.Purpose, s.User, s.Namespace, s.ServerHostKey, pi.Command, pi.User, signWarning(s)} {
			if !utf8.ValidString(v) {
				t.Fatalf("not valid UTF-8: %q", v)
			}
			for _, r := range v {
				if r < 0x20 || r == 0x7f || r >= 0x80 && r < 0xa0 {
					t.Fatalf("control character in %q", v)
				}
			}
		}
		for _, v := range []string{s.KeyFingerprint, s.KeyComment, s.Purpose, s.User, s.Namespace, s.ServerHostKey, pi.Command} {
			// cleanText cuts at maxProcessText bytes, and "?" can replace
			// each byte of a cut rune.
			if len(v) > maxProcessText {
				t.Fatalf("text of %d bytes", len(v))
			}
		}
		if s.ServerHostKeyVerified != verified {
			t.Fatal("the verified flag changed")
		}
	})
}
