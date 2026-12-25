package sandbox

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/agent"

	"github.com/itbm-labs/sandpit/internal/approvals"
	"github.com/itbm-labs/sandpit/internal/backend"
	"github.com/itbm-labs/sandpit/internal/config"
	"github.com/itbm-labs/sandpit/internal/events"
	"github.com/itbm-labs/sandpit/internal/guestproto"
	"github.com/itbm-labs/sandpit/internal/policy"
	"github.com/itbm-labs/sandpit/internal/sshagent"
)

// sshGuest is the SSH agent socket of a fake guest agent. Like sandpit-init,
// it answers an accept call at once, and keeps the call until a guest
// program connects or the daemon ends the call. The test connects guest
// programs with connect.
type sshGuest struct {
	// features are the features of the hello and health answers.
	features []string
	// acceptErr, when it is not empty, is the error answer of each accept
	// call.
	acceptErr string
	// info is the SSHAgentConn frame of each guest connection.
	info guestproto.SSHAgentConn
	// queue holds the guest connections that wait for an accept call.
	queue chan net.Conn

	accepts atomic.Int32 // all accept calls
	times   callTimes    // the times of the accept calls
	waiting atomic.Int32 // accept calls that wait for a guest connection
	active  atomic.Int32 // guest connections that the daemon serves
	ended   atomic.Int32 // accept calls that the daemon ended
}

func newSSHGuest() *sshGuest {
	return &sshGuest{
		features: []string{guestproto.FeaturePortForward, guestproto.FeatureSSHAgent},
		info:     guestproto.SSHAgentConn{PID: 42, Command: "ssh\x1b[31m git@example.com", User: "agent"},
		queue:    make(chan net.Conn, 64),
	}
}

// connect connects a guest program to the socket. The test closes the
// connection.
func (g *sshGuest) connect(t *testing.T) net.Conn {
	t.Helper()
	prog, end := net.Pipe()
	g.queue <- end
	t.Cleanup(func() { prog.Close() })
	return prog
}

type firstRead struct {
	buf []byte
	err error
}

// serveAccept handles guestproto.OpSSHAgentAccept as the guest agent does.
func (g *sshGuest) serveAccept(st net.Conn) {
	g.accepts.Add(1)
	g.times.add()
	if g.acceptErr != "" {
		_ = guestproto.WriteJSON(st, guestproto.Response{Error: g.acceptErr})
		return
	}
	if err := guestproto.WriteJSON(st, guestproto.Response{OK: true}); err != nil {
		return
	}
	// Data or the end of the data from the daemon before the frame ends
	// the call.
	first := make(chan firstRead, 1)
	go func() {
		buf := make([]byte, 32<<10)
		n, err := st.Read(buf)
		first <- firstRead{buf[:n], err}
	}()
	g.waiting.Add(1)
	var c net.Conn
	select {
	case c = <-g.queue:
		g.waiting.Add(-1)
	case <-first:
		g.waiting.Add(-1)
		g.ended.Add(1)
		return
	}
	defer c.Close()
	if err := guestproto.WriteJSON(st, g.info); err != nil {
		return
	}
	g.active.Add(1)
	defer g.active.Add(-1)
	done := make(chan struct{})
	go func() {
		defer close(done)
		r := <-first
		if len(r.buf) > 0 {
			if _, err := c.Write(r.buf); err != nil {
				c.Close()
				return
			}
		}
		if r.err == nil {
			_, _ = io.Copy(c, st)
		}
		c.Close()
	}()
	_, _ = io.Copy(st, c)
	_ = st.Close()
	<-done
}

// sshHandler is the guest agent of a sandbox in sshDriver. It serves hello,
// health and the accept call, and sends the other calls to the fake guest.
type sshHandler struct {
	fake *fakeGuest
	ssh  *sshGuest
}

func (h *sshHandler) Serve(req guestproto.Request, st net.Conn) {
	switch req.Op {
	case guestproto.OpHello, guestproto.OpHealth:
		defer st.Close()
		_ = guestproto.WriteJSON(st, guestproto.Response{OK: true, Version: guestproto.Version, Agent: "fake", Features: h.ssh.features})
	case guestproto.OpSSHAgentAccept:
		defer st.Close()
		if !slices.Contains(h.ssh.features, guestproto.FeatureSSHAgent) {
			_ = guestproto.WriteJSON(st, guestproto.Response{Error: "unknown operation \"ssh-agent.accept\""})
			return
		}
		h.ssh.serveAccept(st)
	default:
		h.fake.Serve(req, st)
	}
}

// sshDriver is a fakeDriver whose guest agent has an SSH agent socket.
type sshDriver struct {
	*fakeDriver
	ssh *sshGuest
}

func (d *sshDriver) DialGuest(_ context.Context, id string) (net.Conn, error) {
	d.guestDials.Add(1)
	d.mu.Lock()
	defer d.mu.Unlock()
	b := d.boxes[id]
	if b == nil || !b.running {
		return nil, backend.ErrNotRunning
	}
	c1, c2 := net.Pipe()
	b.conns = append(b.conns, c2)
	h := &sshHandler{fake: b.guest, ssh: d.ssh}
	go func() {
		_ = guestproto.Serve(c2, h)
		c2.Close()
	}()
	return c1, nil
}

// hostAgent is an SSH agent of the host on a socket in a new folder.
type hostAgent struct {
	path    string
	keyring agent.Agent
	keys    []ssh.PublicKey
	ln      net.Listener
}

// newHostAgent serves a keyring with the keys "key-one" and "key-two".
func newHostAgent(t *testing.T) *hostAgent {
	t.Helper()
	// A short path: a socket path has at most 108 bytes.
	dir, err := os.MkdirTemp("", "spssh")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	h := &hostAgent{path: filepath.Join(dir, "agent.sock"), keyring: agent.NewKeyring()}
	for _, c := range []string{"key-one", "key-two"} {
		pub, priv, err := ed25519.GenerateKey(rand.Reader)
		if err != nil {
			t.Fatal(err)
		}
		if err := h.keyring.Add(agent.AddedKey{PrivateKey: priv, Comment: c}); err != nil {
			t.Fatal(err)
		}
		sp, err := ssh.NewPublicKey(pub)
		if err != nil {
			t.Fatal(err)
		}
		h.keys = append(h.keys, sp)
	}
	h.listen(t)
	return h
}

func (h *hostAgent) listen(t *testing.T) {
	t.Helper()
	ln, err := net.Listen("unix", h.path)
	if err != nil {
		t.Fatal(err)
	}
	h.ln = ln
	t.Cleanup(func() { ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				defer c.Close()
				_ = agent.ServeAgent(h.keyring, c)
			}()
		}
	}()
}

func (h *hostAgent) fingerprint(i int) string { return ssh.FingerprintSHA256(h.keys[i]) }

// sshEnv is a test environment with an SSH agent socket in the guest and
// an SSH agent on the host.
type sshEnv struct {
	*testEnv
	ssh  *sshGuest
	host *hostAgent
}

func newSSHEnv(t *testing.T, confirmer func(string) sshagent.Confirmer) *sshEnv {
	t.Helper()
	g := newSSHGuest()
	se := &sshEnv{ssh: g, host: newHostAgent(t)}
	se.testEnv = newTestEnv(t, func(te *testEnv, o *Options) {
		o.Drivers = map[string]backend.Driver{"gvisor": &sshDriver{fakeDriver: te.drv, ssh: g}}
		o.SignConfirmer = confirmer
	})
	se.setSettings(func(s *config.Settings) { s.SSHAgent.Socket = se.host.path })
	return se
}

// forwarded makes a running sandbox that forwards the SSH agent with the
// keys.
func (se *sshEnv) forwarded(name string, confirm bool, keys ...string) *Sandbox {
	se.t.Helper()
	return se.create(CreateRequest{
		Agent: "claude", Name: name, Workspace: workspaceDir(se.t, name), Start: true,
		SSHAgent: &SSHAgentConfig{Enabled: true, Keys: keys, Confirm: &confirm},
	})
}

// signEvents subscribes to the ssh.signature events.
func (se *sshEnv) signEvents() (<-chan events.Event, func()) {
	return se.bus.Subscribe(events.Filter{Types: []string{events.TypeSSHSignature}})
}

func nextSignEvent(t *testing.T, ch <-chan events.Event) sshSignEvent {
	t.Helper()
	select {
	case ev := <-ch:
		d, ok := ev.Data.(sshSignEvent)
		if !ok {
			t.Fatalf("event data %T", ev.Data)
		}
		if ev.Sandbox != d.Sandbox {
			t.Errorf("event sandbox %q, data sandbox %q", ev.Sandbox, d.Sandbox)
		}
		return d
	case <-time.After(10 * time.Second):
		t.Fatal("no ssh.signature event")
	}
	return sshSignEvent{}
}

func TestSSHAgentConfigCheck(t *testing.T) {
	fp := "SHA256:" + strings.Repeat("A", 43)
	yes, no := true, false
	tests := []struct {
		name    string
		in      SSHAgentConfig
		want    SSHAgentConfig
		wantErr string
	}{
		{name: "off", in: SSHAgentConfig{}, want: SSHAgentConfig{}},
		{name: "off with confirm", in: SSHAgentConfig{Confirm: &no}, want: SSHAgentConfig{}},
		{name: "keys with no forwarding", in: SSHAgentConfig{Keys: []string{fp}}, wantErr: "need SSH agent forwarding"},
		{name: "no keys", in: SSHAgentConfig{Enabled: true}, wantErr: "at least one key"},
		{name: "confirm by default", in: SSHAgentConfig{Enabled: true, Keys: []string{fp}}, want: SSHAgentConfig{Enabled: true, Keys: []string{fp}, Confirm: &yes}},
		{name: "no confirm", in: SSHAgentConfig{Enabled: true, Keys: []string{"me@laptop"}, Confirm: &no}, want: SSHAgentConfig{Enabled: true, Keys: []string{"me@laptop"}, Confirm: &no}},
		{name: "padding", in: SSHAgentConfig{Enabled: true, Keys: []string{fp + "="}}, want: SSHAgentConfig{Enabled: true, Keys: []string{fp + "="}, Confirm: &yes}},
		{name: "paths and duplicates", in: SSHAgentConfig{Enabled: true, Keys: []string{"~/.ssh/id_ed25519", fp, "~/.ssh/id_ed25519"}},
			want: SSHAgentConfig{Enabled: true, Keys: []string{"~/.ssh/id_ed25519", fp}, Confirm: &yes}},
		{name: "empty key", in: SSHAgentConfig{Enabled: true, Keys: []string{fp, "  "}}, wantErr: "SSH key 2 is empty"},
		{name: "control character", in: SSHAgentConfig{Enabled: true, Keys: []string{"me\x1b[2J"}}, wantErr: "control character"},
		{name: "space at the end", in: SSHAgentConfig{Enabled: true, Keys: []string{"me "}}, wantErr: "control character"},
		{name: "not UTF-8", in: SSHAgentConfig{Enabled: true, Keys: []string{"me\xff"}}, wantErr: "control character"},
		{name: "too long", in: SSHAgentConfig{Enabled: true, Keys: []string{strings.Repeat("k", maxSSHKeyLen+1)}}, wantErr: "longer than"},
		{name: "too many", in: SSHAgentConfig{Enabled: true, Keys: slices.Repeat([]string{fp}, maxSSHKeys+1)}, wantErr: "too many SSH keys"},
		{name: "short fingerprint", in: SSHAgentConfig{Enabled: true, Keys: []string{"SHA256:abc"}}, wantErr: "not a correct SHA256 fingerprint"},
		{name: "bad fingerprint", in: SSHAgentConfig{Enabled: true, Keys: []string{"SHA256:" + strings.Repeat("!", 43)}}, wantErr: "not a correct SHA256 fingerprint"},
		{name: "MD5", in: SSHAgentConfig{Enabled: true, Keys: []string{"MD5:aa:bb"}}, wantErr: "MD5"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := tt.in.Check()
			if tt.wantErr != "" {
				xerr := wantCode(t, err, CodeInvalid)
				if !strings.Contains(xerr.Message, tt.wantErr) || xerr.Hint == "" {
					t.Fatalf("error %q (hint %q), want %q and a hint", xerr.Message, xerr.Hint, tt.wantErr)
				}
				if strings.ContainsRune(xerr.Message, 0x1b) {
					t.Errorf("the error has a control character: %q", xerr.Message)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if got.Enabled != tt.want.Enabled || !slices.Equal(got.Keys, tt.want.Keys) || (got.Confirm == nil) != (tt.want.Confirm == nil) ||
				got.Confirm != nil && *got.Confirm != *tt.want.Confirm {
				t.Fatalf("Check() = %+v, want %+v", got, tt.want)
			}
			if got.Confirm != nil && got.Confirm == tt.in.Confirm {
				t.Error("Check shares the Confirm pointer of its input")
			}
		})
	}
}

func TestCreateSSHAgent(t *testing.T) {
	te := newTestEnv(t)
	ctx := context.Background()

	// Off by default: no socket, no variable.
	plain := te.create(CreateRequest{Agent: "claude", Workspace: workspaceDir(t, "plain"), Start: true})
	if plain.SSHAgent != nil {
		t.Errorf("SSHAgent = %+v, want nil", plain.SSHAgent)
	}
	spec := te.drv.spec(plain.ID)
	if spec.Guest.SSHAgent || spec.Guest.Env["SSH_AUTH_SOCK"] != "" {
		t.Errorf("guest of a sandbox with no forwarding: SSHAgent %v, SSH_AUTH_SOCK %q", spec.Guest.SSHAgent, spec.Guest.Env["SSH_AUTH_SOCK"])
	}

	// On: the guest gets the socket. The user environment cannot change
	// SSH_AUTH_SOCK.
	sb := te.create(CreateRequest{
		Agent: "claude", Workspace: workspaceDir(t, "fwd"), Start: true,
		Env:      map[string]string{"SSH_AUTH_SOCK": "/tmp/other"},
		SSHAgent: &SSHAgentConfig{Enabled: true, Keys: []string{"me@laptop", "me@laptop"}},
	})
	if sb.SSHAgent == nil || !sb.SSHAgent.Enabled || !slices.Equal(sb.SSHAgent.Keys, []string{"me@laptop"}) || !sb.SSHAgent.Confirms() || sb.SSHAgent.Confirm == nil {
		t.Fatalf("SSHAgent = %+v", sb.SSHAgent)
	}
	spec = te.drv.spec(sb.ID)
	if !spec.Guest.SSHAgent || spec.Guest.Env["SSH_AUTH_SOCK"] != guestproto.SSHAgentSocket {
		t.Errorf("guest: SSHAgent %v, SSH_AUTH_SOCK %q", spec.Guest.SSHAgent, spec.Guest.Env["SSH_AUTH_SOCK"])
	}
	if len(sb.Warnings) != 0 {
		t.Errorf("warnings %v", sb.Warnings)
	}

	// A reuse with the same settings, or with no settings, is the same
	// sandbox. Other settings are refused: they are fixed at create.
	same := te.create(CreateRequest{Agent: "claude", Workspace: sb.Workspace, SSHAgent: &SSHAgentConfig{Enabled: true, Keys: []string{"me@laptop"}}})
	none := te.create(CreateRequest{Agent: "claude", Workspace: sb.Workspace})
	if same.ID != sb.ID || none.ID != sb.ID {
		t.Fatalf("reuse gave %s and %s, want %s", same.ID, none.ID, sb.ID)
	}
	no := false
	for _, other := range []*SSHAgentConfig{
		{},
		{Enabled: true, Keys: []string{"me@desktop"}},
		{Enabled: true, Keys: []string{"me@laptop"}, Confirm: &no},
	} {
		_, err := te.m.Create(ctx, CreateRequest{Agent: "claude", Workspace: sb.Workspace, SSHAgent: other})
		xerr := wantCode(t, err, CodeConflict)
		if !strings.Contains(xerr.Hint, "fixed at create") || !strings.Contains(xerr.Hint, "sandpit rm "+sb.Name) {
			t.Errorf("hint %q", xerr.Hint)
		}
	}
	_, err := te.m.Create(ctx, CreateRequest{Agent: "claude", Workspace: plain.Workspace, SSHAgent: &SSHAgentConfig{Enabled: true, Keys: []string{"k"}}})
	wantCode(t, err, CodeConflict)

	// Settings that are not valid fail at once.
	_, err = te.m.Create(ctx, CreateRequest{Agent: "claude", Workspace: workspaceDir(t, "bad"), SSHAgent: &SSHAgentConfig{Enabled: true}})
	if xerr := wantCode(t, err, CodeInvalid); xerr.Hint == "" {
		t.Error("no hint")
	}

	// No approval: a warning.
	quiet := te.create(CreateRequest{Agent: "claude", Workspace: workspaceDir(t, "quiet"), SSHAgent: &SSHAgentConfig{Enabled: true, Keys: []string{"k"}, Confirm: &no}})
	if quiet.SSHAgent.Confirms() || len(quiet.Warnings) != 1 || !strings.Contains(quiet.Warnings[0], "no approval") {
		t.Errorf("SSHAgent %+v, warnings %v", quiet.SSHAgent, quiet.Warnings)
	}

	// The settings stay in the state file.
	te.reopen()
	got := te.get(sb.ID)
	if got.SSHAgent == nil || !got.SSHAgent.Enabled || !slices.Equal(got.SSHAgent.Keys, []string{"me@laptop"}) || !got.SSHAgent.Confirms() {
		t.Fatalf("after a restart: SSHAgent = %+v", got.SSHAgent)
	}
	if te.get(quiet.ID).SSHAgent.Confirms() {
		t.Error("after a restart the sandbox with no approval asks for approval")
	}
	if te.get(plain.ID).SSHAgent != nil {
		t.Error("after a restart the sandbox with no forwarding forwards")
	}
}

func TestParseStateSSHAgent(t *testing.T) {
	sb := &Sandbox{ID: "0123456789ab", Name: "box", Mode: ModeMountless, State: StateStopped,
		SSHAgent: &SSHAgentConfig{Enabled: true, Keys: []string{"k"}}}
	data, err := encodeState(sb, agentState{})
	if err != nil {
		t.Fatal(err)
	}
	got, _, err := parseState(data, sb.ID)
	if err != nil {
		t.Fatal(err)
	}
	// A state file with no confirm value asks for approval.
	if got.SSHAgent == nil || !got.SSHAgent.Confirms() || got.SSHAgent.Confirm == nil {
		t.Fatalf("SSHAgent = %+v", got.SSHAgent)
	}
	// Forwarding that is off is nil.
	sb.SSHAgent = &SSHAgentConfig{}
	data, _ = encodeState(sb, agentState{})
	if got, _, err := parseState(data, sb.ID); err != nil || got.SSHAgent != nil {
		t.Fatalf("SSHAgent = %+v, %v", got.SSHAgent, err)
	}
	// Settings that are not valid make the state file not valid.
	sb.SSHAgent = &SSHAgentConfig{Enabled: true}
	data, _ = encodeState(sb, agentState{})
	if _, _, err := parseState(data, sb.ID); err == nil || !strings.Contains(err.Error(), "SSH agent") {
		t.Fatalf("error %v", err)
	}
}

func TestSSHAgentForwarding(t *testing.T) {
	se := newSSHEnv(t, nil)
	ch, unsubscribe := se.signEvents()
	defer unsubscribe()
	sb := se.forwarded("fwd", false, se.host.fingerprint(0))

	c := agent.NewClient(se.ssh.connect(t))
	keys, err := c.List()
	if err != nil {
		t.Fatal(err)
	}
	if len(keys) != 1 || keys[0].Comment != "key-one" || !bytes.Equal(keys[0].Blob, se.host.keys[0].Marshal()) {
		t.Fatalf("the guest sees %v, want only key-one", keys)
	}
	data := []byte("data to sign 7f3a")
	sig, err := c.Sign(se.host.keys[0], data)
	if err != nil {
		t.Fatal(err)
	}
	if err := se.host.keys[0].Verify(data, sig); err != nil {
		t.Fatal(err)
	}
	ev := nextSignEvent(t, ch)
	if ev.Sandbox != sb.Name || ev.Fingerprint != se.host.fingerprint(0) || ev.Comment != "key-one" || ev.Decision != sshagent.DecisionAllowed || ev.Scope != "" || ev.Purpose != sshagent.PurposeUnknown {
		t.Errorf("event %+v", ev)
	}
	// The other key is not selected, and the guest cannot add a key.
	if _, err := c.Sign(se.host.keys[1], data); err == nil {
		t.Error("a signature with a key that the sandbox does not select")
	}
	if ev := nextSignEvent(t, ch); ev.Decision != sshagent.DecisionDenied {
		t.Errorf("event %+v", ev)
	}
	_, priv, _ := ed25519.GenerateKey(rand.Reader)
	if err := c.Add(agent.AddedKey{PrivateKey: priv}); err == nil {
		t.Error("the guest added a key")
	}
	if all, _ := se.host.keyring.List(); len(all) != 2 {
		t.Errorf("the host agent has %d keys", len(all))
	}

	// The event has exactly the documented keys, and no data to sign.
	b, err := json.Marshal(ev)
	if err != nil {
		t.Fatal(err)
	}
	var fields map[string]any
	if err := json.Unmarshal(b, &fields); err != nil {
		t.Fatal(err)
	}
	var names []string
	for k := range fields {
		names = append(names, k)
	}
	slices.Sort(names)
	if want := []string{"comment", "decision", "fingerprint", "purpose", "sandbox", "scope"}; !slices.Equal(names, want) {
		t.Errorf("event keys %v, want %v", names, want)
	}
	if bytes.Contains(b, data) {
		t.Error("the event has the data to sign")
	}
}

func TestSSHAgentNoForwarding(t *testing.T) {
	se := newSSHEnv(t, nil)
	se.create(CreateRequest{Agent: "claude", Workspace: workspaceDir(t, "plain"), Start: true})
	time.Sleep(200 * time.Millisecond)
	if n := se.ssh.accepts.Load(); n != 0 {
		t.Fatalf("%d accept calls for a sandbox with no forwarding", n)
	}
}

func TestSSHAgentOldGuest(t *testing.T) {
	se := newSSHEnv(t, nil)
	se.ssh.features = []string{guestproto.FeaturePortForward}
	sb := se.forwarded("old", false, "key-one")
	time.Sleep(200 * time.Millisecond)
	if n := se.ssh.accepts.Load(); n != 0 {
		t.Fatalf("%d accept calls to a guest agent with no SSH agent feature", n)
	}
	if got := se.get(sb.ID); got.State != StateRunning {
		t.Fatalf("state %s", got.State)
	}
}

func TestSSHAgentGuestError(t *testing.T) {
	se := newSSHEnv(t, nil)
	se.ssh.acceptErr = "the guest agent could not make the SSH agent socket\x1b[2J"
	se.forwarded("broken", false, "key-one")
	// The loop waits longer after each failure.
	se.ssh.times.checkBackoff(t, sshBackoffMin)
}

func TestSSHAgentConnectionLimit(t *testing.T) {
	se := newSSHEnv(t, nil)
	se.forwarded("many", false, "key-one")

	var progs []net.Conn
	for i := range maxSSHConns {
		p := se.ssh.connect(t)
		if keys, err := agent.NewClient(p).List(); err != nil || len(keys) != 1 {
			t.Fatalf("connection %d: %v, %v", i, keys, err)
		}
		progs = append(progs, p)
	}
	eventually(t, "8 active connections", func() bool { return se.ssh.active.Load() == maxSSHConns })
	// With all slots in use, no accept call is open: the next guest
	// connection waits in the queue of the guest agent.
	eventually(t, "no accept call", func() bool { return se.ssh.waiting.Load() == 0 })
	time.Sleep(100 * time.Millisecond)
	if n := se.ssh.waiting.Load(); n != 0 {
		t.Fatalf("%d accept calls wait with %d active connections", n, maxSSHConns)
	}
	ninth := se.ssh.connect(t)
	done := make(chan error, 1)
	go func() {
		_, err := agent.NewClient(ninth).List()
		done <- err
	}()
	select {
	case err := <-done:
		t.Fatalf("the ninth connection was served with 8 active connections: %v", err)
	case <-time.After(300 * time.Millisecond):
	}
	// The end of one connection frees a slot.
	progs[0].Close()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the ninth connection was not served after a connection ended")
	}
	// The daemon frees the slot when it closes the stream. The fake guest
	// sees that end, and changes its own count, a moment later.
	eventually(t, "8 active connections again", func() bool { return se.ssh.active.Load() == maxSSHConns })
}

// fakeConfirmer records the questions and answers them with answer.
type fakeConfirmer struct {
	mu      sync.Mutex
	asked   []sshagent.SignRequest
	answer  sshagent.Answer
	sandbox []string
	// hold makes each question wait until ctx ends.
	hold    bool
	holding chan struct{}
}

func (f *fakeConfirmer) confirmer(sandbox string) sshagent.Confirmer {
	f.mu.Lock()
	f.sandbox = append(f.sandbox, sandbox)
	f.mu.Unlock()
	return sshagent.ConfirmFunc(func(ctx context.Context, req sshagent.SignRequest) (sshagent.Answer, error) {
		f.mu.Lock()
		f.asked = append(f.asked, req)
		hold, holding, ans := f.hold, f.holding, f.answer
		f.mu.Unlock()
		if hold {
			close(holding)
			<-ctx.Done()
			return sshagent.Answer{}, ctx.Err()
		}
		return ans, nil
	})
}

func (f *fakeConfirmer) questions() []sshagent.SignRequest {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.asked)
}

func TestSSHAgentConfirmGrants(t *testing.T) {
	fc := &fakeConfirmer{answer: sshagent.Answer{Allow: true, Scope: sshagent.ScopeSandbox}}
	se := newSSHEnv(t, fc.confirmer)
	ch, unsubscribe := se.signEvents()
	defer unsubscribe()
	sb := se.forwarded("ask", true, "key-one")
	data := []byte("data")

	sign := func() error {
		t.Helper()
		_, err := agent.NewClient(se.ssh.connect(t)).Sign(se.host.keys[0], data)
		return err
	}
	if err := sign(); err != nil {
		t.Fatal(err)
	}
	q := fc.questions()
	if len(q) != 1 {
		t.Fatalf("%d questions, want 1", len(q))
	}
	if q[0].Fingerprint != se.host.fingerprint(0) || q[0].Comment != "key-one" || q[0].Process == nil ||
		q[0].Process.PID != 42 || strings.ContainsRune(q[0].Process.Command, 0x1b) || q[0].Process.User != "agent" {
		t.Errorf("question %+v, process %+v", q[0], q[0].Process)
	}
	if ev := nextSignEvent(t, ch); ev.Decision != sshagent.DecisionAllowed || ev.Scope != sshagent.ScopeSandbox {
		t.Errorf("event %+v", ev)
	}
	// The "sandbox" answer keeps a grant for all guest connections.
	if err := sign(); err != nil {
		t.Fatal(err)
	}
	if n := len(fc.questions()); n != 1 {
		t.Fatalf("%d questions after a sandbox answer, want 1", n)
	}
	if ev := nextSignEvent(t, ch); ev.Decision != sshagent.DecisionAllowed || ev.Scope != sshagent.ScopeSandbox {
		t.Errorf("event %+v", ev)
	}

	// A stop removes the grants.
	se.mustOp(se.m.Stop(context.Background(), sb.Name, 0))
	se.mustOp(se.m.Start(context.Background(), sb.Name))
	if err := sign(); err != nil {
		t.Fatal(err)
	}
	if n := len(fc.questions()); n != 2 {
		t.Fatalf("%d questions after a restart of the sandbox, want 2", n)
	}
	nextSignEvent(t, ch)

	// A deny refuses the signature.
	fc.mu.Lock()
	fc.answer = sshagent.Answer{Allow: false, Scope: sshagent.ScopeOnce}
	fc.mu.Unlock()
	se.mustOp(se.m.Stop(context.Background(), sb.Name, 0))
	se.mustOp(se.m.Start(context.Background(), sb.Name))
	if err := sign(); err == nil {
		t.Fatal("a denied signature")
	}
	if ev := nextSignEvent(t, ch); ev.Decision != sshagent.DecisionDenied || ev.Scope != sshagent.ScopeOnce {
		t.Errorf("event %+v", ev)
	}
	fc.mu.Lock()
	for _, s := range fc.sandbox {
		if s != sb.Name {
			t.Errorf("confirmer for sandbox %q", s)
		}
	}
	fc.mu.Unlock()
}

// TestSSHAgentApprovals uses the approvals manager of the daemon, as
// internal/daemon/run.go does.
func TestSSHAgentApprovals(t *testing.T) {
	var timeout atomic.Int64
	timeout.Store(int64(10 * time.Second))
	appr := approvals.NewManager(approvals.Options{Timeout: func() time.Duration { return time.Duration(timeout.Load()) }})
	se := newSSHEnv(t, appr.SignConfirmer)
	sb := se.forwarded("appr", true, "key-one")

	pending := func() approvals.Pending {
		t.Helper()
		var p approvals.Pending
		eventually(t, "an ssh-sign approval", func() bool {
			list := appr.List()
			if len(list) == 1 {
				p = list[0]
				return true
			}
			return false
		})
		return p
	}
	sign := func() chan error {
		done := make(chan error, 1)
		c := agent.NewClient(se.ssh.connect(t))
		go func() {
			_, err := c.Sign(se.host.keys[0], []byte("data"))
			done <- err
		}()
		return done
	}
	wait := func(done chan error) error {
		t.Helper()
		select {
		case err := <-done:
			return err
		case <-time.After(10 * time.Second):
			t.Fatal("the signature did not end")
		}
		return nil
	}

	// Allow once: the next signature asks again.
	done := sign()
	p := pending()
	if p.Kind != approvals.KindSSHSign || p.Sandbox != sb.Name || p.SSH == nil || p.SSH.KeyFingerprint != se.host.fingerprint(0) {
		t.Fatalf("approval %+v", p)
	}
	if _, err := appr.Answer(p.ID, approvals.Answer{Decision: policy.Allow, Scope: approvals.ScopeOnce}); err != nil {
		t.Fatal(err)
	}
	if err := wait(done); err != nil {
		t.Fatal(err)
	}
	// Deny.
	done = sign()
	p = pending()
	if _, err := appr.Answer(p.ID, approvals.Answer{Decision: policy.Deny}); err != nil {
		t.Fatal(err)
	}
	if err := wait(done); err == nil {
		t.Fatal("a denied signature")
	}
	// No answer before the timeout is a deny.
	timeout.Store(int64(200 * time.Millisecond))
	if err := wait(sign()); err == nil {
		t.Fatal("a signature with no answer")
	}
	// A sandbox answer asks no more until the sandbox stops.
	timeout.Store(int64(10 * time.Second))
	done = sign()
	p = pending()
	if _, err := appr.Answer(p.ID, approvals.Answer{Decision: policy.Allow, Scope: approvals.ScopeSandbox}); err != nil {
		t.Fatal(err)
	}
	if err := wait(done); err != nil {
		t.Fatal(err)
	}
	if err := wait(sign()); err != nil {
		t.Fatal(err)
	}
	if n := len(appr.List()); n != 0 {
		t.Fatalf("%d approvals after a sandbox answer", n)
	}
}

func TestSSHAgentStopEndsConnections(t *testing.T) {
	fc := &fakeConfirmer{hold: true, holding: make(chan struct{})}
	se := newSSHEnv(t, fc.confirmer)
	sb := se.forwarded("stop", true, "key-one")

	// One connection waits for an answer, and the loop keeps an accept
	// call open.
	prog := se.ssh.connect(t)
	done := make(chan error, 1)
	go func() {
		_, err := agent.NewClient(prog).Sign(se.host.keys[0], []byte("data"))
		done <- err
	}()
	select {
	case <-fc.holding:
	case <-time.After(10 * time.Second):
		t.Fatal("no question")
	}
	eventually(t, "an open accept call", func() bool { return se.ssh.waiting.Load() == 1 })

	se.mustOp(se.m.Stop(context.Background(), sb.Name, 0))
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("a signature after the stop")
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the signature still waits after the stop")
	}
	eventually(t, "no accept call", func() bool { return se.ssh.waiting.Load() == 0 && se.ssh.active.Load() == 0 })
}

func TestSSHAgentDaemonRestart(t *testing.T) {
	se := newSSHEnv(t, nil)
	se.forwarded("again", false, "key-one")
	if _, err := agent.NewClient(se.ssh.connect(t)).List(); err != nil {
		t.Fatal(err)
	}
	// A new manager finds the running sandbox and serves the SSH agent
	// again.
	if err := se.m.Close(); err != nil {
		t.Fatal(err)
	}
	eventually(t, "no accept call", func() bool { return se.ssh.waiting.Load() == 0 })
	o := se.options()
	o.Drivers = map[string]backend.Driver{"gvisor": &sshDriver{fakeDriver: se.drv, ssh: se.ssh}}
	se.open(o)
	keys, err := agent.NewClient(se.ssh.connect(t)).List()
	if err != nil || len(keys) != 1 {
		t.Fatalf("keys %v, %v", keys, err)
	}
}

func TestSSHAgentNoConfirmer(t *testing.T) {
	se := newSSHEnv(t, nil)
	se.forwarded("nobody", true, "key-one")
	if _, err := agent.NewClient(se.ssh.connect(t)).Sign(se.host.keys[0], []byte("data")); err == nil {
		t.Fatal("a signature that nobody approved")
	}
}

func TestSSHAgentHostUnavailable(t *testing.T) {
	se := newSSHEnv(t, nil)
	se.host.ln.Close()
	os.Remove(se.host.path)
	se.forwarded("later", false, "key-one")

	// With no host agent, the daemon closes the guest connection.
	if _, err := agent.NewClient(se.ssh.connect(t)).List(); err == nil {
		t.Fatal("a list with no host agent")
	}
	// The next guest connection finds the agent that starts later.
	se.host.listen(t)
	keys, err := agent.NewClient(se.ssh.connect(t)).List()
	if err != nil || len(keys) != 1 {
		t.Fatalf("keys %v, %v", keys, err)
	}
}

func TestReadSSHConn(t *testing.T) {
	frame := func(v any) io.Reader {
		var b bytes.Buffer
		if err := guestproto.WriteJSON(&b, v); err != nil {
			t.Fatal(err)
		}
		return &b
	}
	p, err := readSSHConn(frame(guestproto.SSHAgentConn{PID: 7, Command: "git\x00push\x1b[2J" + strings.Repeat("x", 1000), User: "agent\u202e"}))
	if err != nil {
		t.Fatal(err)
	}
	if p.PID != 7 || len(p.Command) > maxSSHCommand+3 || strings.ContainsAny(p.Command, "\x00\x1b") || p.User != "agent" {
		t.Errorf("process %+v", p)
	}
	if p, err := readSSHConn(frame(guestproto.SSHAgentConn{PID: -1})); err != nil || p != nil {
		t.Errorf("process %+v, %v", p, err)
	}
	if p, err := readSSHConn(frame(guestproto.SSHAgentConn{PID: maxGuestPID + 1, User: "u"})); err != nil || p.PID != 0 {
		t.Errorf("process %+v, %v", p, err)
	}
	if _, err := readSSHConn(strings.NewReader("\x00\x00\x00\x02{")); err == nil {
		t.Error("no error for a bad frame")
	}
	if _, err := readSSHConn(strings.NewReader("")); !errors.Is(err, io.EOF) {
		t.Errorf("error %v, want EOF", err)
	}
}

// FuzzSSHAgentConn reads the first frame of an accept stream, which comes
// from the guest.
func FuzzSSHAgentConn(f *testing.F) {
	var b bytes.Buffer
	_ = guestproto.WriteJSON(&b, guestproto.SSHAgentConn{PID: 7, Command: "ssh", User: "agent"})
	f.Add(b.Bytes())
	f.Add([]byte("\x00\x00\x00\x02{}"))
	f.Add([]byte("\x00\x00\x00\x10{\"pid\":-99999999}"))
	f.Add([]byte("\xff\xff\xff\xff"))
	f.Fuzz(func(t *testing.T, data []byte) {
		p, err := readSSHConn(bytes.NewReader(data))
		if err != nil || p == nil {
			return
		}
		if p.PID < 0 || p.PID > maxGuestPID {
			t.Fatalf("PID %d", p.PID)
		}
		if len(p.Command) > maxSSHCommand+3 || len(p.User) > maxSSHUser+3 {
			t.Fatalf("text too long: %d, %d", len(p.Command), len(p.User))
		}
		if cleanText(p.Command, maxSSHCommand+3) != p.Command || cleanText(p.User, maxSSHUser+3) != p.User {
			t.Fatalf("text not clean: %q, %q", p.Command, p.User)
		}
	})
}

// TestSSHSignLogLevel checks that a loop of signature requests in the guest
// cannot fill the daemon log with info lines.
func TestSSHSignLogLevel(t *testing.T) {
	var s sshRun
	info := 0
	for range 100 {
		if level, _ := s.signLogLevel(sshagent.ReasonNotSelected); level == slog.LevelInfo {
			info++
		}
	}
	if info != 1 {
		t.Fatalf("%d info lines for 100 requests in a loop, want 1", info)
	}
	// A request that the user answers always gets an info line, with the
	// number of the requests that got a debug line only.
	if level, skipped := s.signLogLevel(sshagent.ReasonAnswer); level != slog.LevelInfo || skipped != 99 {
		t.Fatalf("answer: level %v, skipped %d, want info and 99", level, skipped)
	}
	if level, skipped := s.signLogLevel(sshagent.ReasonAnswer); level != slog.LevelInfo || skipped != 0 {
		t.Fatalf("second answer: level %v, skipped %d, want info and 0", level, skipped)
	}
	// After the interval, a request that nobody answers gets an info line
	// again.
	s.lastSignLog.Store(time.Now().Add(-sshSignLogInterval).UnixNano())
	if level, _ := s.signLogLevel(sshagent.ReasonGrant); level != slog.LevelInfo {
		t.Fatalf("level %v after the interval, want info", level)
	}
}

func TestSameSSHAgent(t *testing.T) {
	yes, no := true, false
	ab := &SSHAgentConfig{Enabled: true, Keys: []string{"a", "b"}, Confirm: &yes}
	tests := []struct {
		name string
		a, b *SSHAgentConfig
		want bool
	}{
		{"both off", nil, &SSHAgentConfig{}, true},
		{"off and on", nil, ab, false},
		{"on and off", ab, nil, false},
		{"same", ab, &SSHAgentConfig{Enabled: true, Keys: []string{"a", "b"}}, true},
		{"other order", ab, &SSHAgentConfig{Enabled: true, Keys: []string{"b", "a"}, Confirm: &yes}, true},
		{"other keys", ab, &SSHAgentConfig{Enabled: true, Keys: []string{"a", "c"}, Confirm: &yes}, false},
		{"fewer keys", ab, &SSHAgentConfig{Enabled: true, Keys: []string{"a"}, Confirm: &yes}, false},
		{"no confirm", ab, &SSHAgentConfig{Enabled: true, Keys: []string{"a", "b"}, Confirm: &no}, false},
	}
	for _, tt := range tests {
		if got := sameSSHAgent(tt.a, tt.b); got != tt.want {
			t.Errorf("%s: sameSSHAgent = %v, want %v", tt.name, got, tt.want)
		}
	}
	if !slices.Equal(ab.Keys, []string{"a", "b"}) {
		t.Errorf("sameSSHAgent changed the keys: %v", ab.Keys)
	}
}
