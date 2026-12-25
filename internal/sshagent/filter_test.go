package sshagent

import (
	"bytes"
	"context"
	"crypto/rand"
	"errors"
	"io"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/agent"
)

// events collects SignEvents.
type events struct {
	mu  sync.Mutex
	evs []SignEvent
}

func (e *events) add(ev SignEvent) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.evs = append(e.evs, ev)
}

func (e *events) last(t *testing.T) SignEvent {
	t.Helper()
	e.mu.Lock()
	defer e.mu.Unlock()
	if len(e.evs) == 0 {
		t.Fatal("no sign event")
	}
	return e.evs[len(e.evs)-1]
}

func (e *events) count() int {
	e.mu.Lock()
	defer e.mu.Unlock()
	return len(e.evs)
}

// fixture is a host keyring with three keys.
type fixture struct {
	work, personal, rsaKey testKey
	upstream               *recorder
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	f := &fixture{
		work:     newEd25519(t, 1, "work@laptop"),
		personal: newEd25519(t, 2, "personal@laptop"),
		rsaKey:   newRSA(t, "/home/user/.ssh/id_rsa"),
	}
	f.upstream = &recorder{ExtendedAgent: newKeyring(t, f.work, f.personal, f.rsaKey)}
	return f
}

func comments(keys []*agent.Key) []string {
	var out []string
	for _, k := range keys {
		out = append(out, k.Comment)
	}
	slices.Sort(out)
	return out
}

// fromFile returns the comments that a public key file selects: none on
// Windows. Windows gives no user ID for a file, so the Filter cannot check
// the owner and reads no key files there (see the package documentation).
func fromFile(comments ...string) []string {
	if runtime.GOOS == "windows" {
		return nil
	}
	return comments
}

func TestFilterListSelects(t *testing.T) {
	fx := newFixture(t)
	dir := t.TempDir()
	pubPath := filepath.Join(dir, "id_personal.pub")
	if err := os.WriteFile(pubPath, ssh.MarshalAuthorizedKey(fx.personal.pub()), 0o600); err != nil {
		t.Fatal(err)
	}
	privPath := filepath.Join(dir, "id_work")
	if err := os.WriteFile(privPath+".pub", ssh.MarshalAuthorizedKey(fx.work.pub()), 0o600); err != nil {
		t.Fatal(err)
	}
	// The Filter must never read the private key file. A file that is not a
	// public key there shows that it reads only "<path>.pub".
	if err := os.WriteFile(privPath, []byte("not a public key"), 0o600); err != nil {
		t.Fatal(err)
	}

	tests := []struct {
		name string
		keys []string
		want []string
	}{
		{"none", nil, nil},
		{"empty entry", []string{""}, nil},
		{"fingerprint", []string{fx.work.fp()}, []string{"work@laptop"}},
		{"fingerprint with padding", []string{fx.work.fp() + "="}, []string{"work@laptop"}},
		{"comment", []string{"personal@laptop"}, []string{"personal@laptop"}},
		{"comment is a path", []string{"/home/user/.ssh/id_rsa"}, []string{"/home/user/.ssh/id_rsa"}},
		{"public key file", []string{pubPath}, fromFile("personal@laptop")},
		{"private key path", []string{privPath}, fromFile("work@laptop")},
		{"missing file", []string{filepath.Join(dir, "nothing")}, nil},
		{"two entries", []string{fx.work.fp(), "personal@laptop"}, []string{"personal@laptop", "work@laptop"}},
		{"no partial comment", []string{"work"}, nil},
		{"unknown fingerprint", []string{"SHA256:AAAA"}, nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := NewFilter(context.Background(), fx.upstream, Options{Keys: tt.keys})
			keys, err := guestClient(t, f).List()
			if err != nil {
				t.Fatal(err)
			}
			if got := comments(keys); !slices.Equal(got, tt.want) {
				t.Fatalf("keys %q, want %q", got, tt.want)
			}
			// Selects agrees with the filter for each entry.
			all, err := fx.upstream.List()
			if err != nil {
				t.Fatal(err)
			}
			infos := make([]Key, len(all))
			for i, k := range all {
				infos[i] = Key{Fingerprint: keyFingerprint(k.Blob), Comment: k.Comment}
			}
			for _, sel := range tt.keys {
				if got := Selects(sel, infos); got != (len(tt.want) > 0) {
					t.Errorf("Selects(%q) = %v", sel, got)
				}
			}
		})
	}
}

func TestFilterListHomePath(t *testing.T) {
	fx := newFixture(t)
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home) // the home folder on Windows
	if err := os.MkdirAll(filepath.Join(home, ".ssh"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, ".ssh", "id_ed25519.pub"), ssh.MarshalAuthorizedKey(fx.personal.pub()), 0o600); err != nil {
		t.Fatal(err)
	}
	f := NewFilter(context.Background(), fx.upstream, Options{Keys: []string{"~/.ssh/id_ed25519"}})
	keys, err := f.List()
	if err != nil {
		t.Fatal(err)
	}
	if got := comments(keys); !slices.Equal(got, fromFile("personal@laptop")) {
		t.Fatalf("keys %q", got)
	}
}

func TestFilterKeyFileChecks(t *testing.T) {
	fx := newFixture(t)
	dir := t.TempDir()
	// A named pipe must not block the Filter.
	fifo := filepath.Join(dir, "fifo.pub")
	mkfifo(t, fifo)
	done := make(chan []*agent.Key, 1)
	go func() {
		keys, _ := NewFilter(context.Background(), fx.upstream, Options{Keys: []string{fifo}}).List()
		done <- keys
	}()
	select {
	case keys := <-done:
		if len(keys) != 0 {
			t.Fatalf("fifo selected %d keys", len(keys))
		}
	case <-time.After(10 * time.Second):
		t.Fatal("a named pipe blocks the Filter")
	}

	uid, gid := testUser(t)
	other := filepath.Join(dir, "other.pub")
	if err := os.WriteFile(other, ssh.MarshalAuthorizedKey(fx.work.pub()), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chown(other, uid, gid); err != nil {
		t.Fatal(err)
	}
	keys, err := NewFilter(context.Background(), fx.upstream, Options{Keys: []string{other}}).List()
	if err != nil || len(keys) != 0 {
		t.Fatalf("a key file of another user selected %d keys, %v", len(keys), err)
	}
}

func TestFilterCertificateFingerprint(t *testing.T) {
	ca := newEd25519(t, 9, "ca")
	user := newEd25519(t, 3, "user")
	cert := &ssh.Certificate{
		Key:             user.pub(),
		CertType:        ssh.UserCert,
		KeyId:           "user",
		ValidPrincipals: []string{"git"},
		ValidBefore:     ssh.CertTimeInfinity,
	}
	if err := cert.SignCert(rand.Reader, ca.signer); err != nil {
		t.Fatal(err)
	}
	kr := agent.NewKeyring().(agent.ExtendedAgent)
	if err := kr.Add(agent.AddedKey{PrivateKey: user.priv, Certificate: cert, Comment: "cert"}); err != nil {
		t.Fatal(err)
	}
	// The fingerprint of the certificate and the fingerprint of its key both
	// select the certificate.
	for _, sel := range []string{user.fp(), fingerprint(cert.Marshal())} {
		f := NewFilter(context.Background(), kr, Options{Keys: []string{sel}})
		keys, err := f.List()
		if err != nil {
			t.Fatal(err)
		}
		if len(keys) != 1 || keys[0].Format != ssh.CertAlgoED25519v01 {
			t.Fatalf("%s: got %d keys", sel, len(keys))
		}
	}
	// The reported fingerprint is the one that ssh-add -l shows: the
	// fingerprint of the key in the certificate.
	keys, err := kr.List()
	if err != nil || len(keys) != 1 {
		t.Fatalf("keyring: %d keys, %v", len(keys), err)
	}
	if got := KeyOf(keys[0]).Fingerprint; got != user.fp() {
		t.Fatalf("KeyOf fingerprint %s, want %s", got, user.fp())
	}
	evs := &events{}
	c := &recordConfirm{ans: Answer{Allow: true}}
	f := NewFilter(context.Background(), kr, Options{Keys: []string{"cert"}, Confirmer: c, OnSign: evs.add})
	if _, err := f.Sign(cert, []byte("data")); err != nil {
		t.Fatal(err)
	}
	if ev := evs.last(t); ev.Fingerprint != user.fp() || ev.KeyType != ssh.CertAlgoED25519v01 || c.reqs[0].Fingerprint != user.fp() {
		t.Fatalf("event %+v, request %+v", ev, c.reqs[0])
	}
}

func TestFilterSign(t *testing.T) {
	fx := newFixture(t)
	evs := &events{}
	f := NewFilter(context.Background(), fx.upstream, Options{Keys: []string{"work@laptop"}, OnSign: evs.add})
	g := guestClient(t, f)
	data := []byte("data to sign")

	sig, err := g.Sign(fx.work.pub(), data)
	if err != nil {
		t.Fatal(err)
	}
	if err := fx.work.pub().Verify(data, sig); err != nil {
		t.Fatalf("bad signature: %v", err)
	}
	ev := evs.last(t)
	want := SignEvent{Fingerprint: fx.work.fp(), KeyType: "ssh-ed25519", Comment: "work@laptop", Purpose: PurposeUnknown,
		Decision: DecisionAllowed, Reason: ReasonNoConfirm}
	if ev != want {
		t.Fatalf("event %+v, want %+v", ev, want)
	}

	// A key that the sandbox does not select never reaches the host agent.
	before := len(fx.upstream.callList())
	if _, err := g.Sign(fx.personal.pub(), data); err == nil {
		t.Fatal("sign with a key that is not selected passed")
	}
	if calls := fx.upstream.callList()[before:]; slices.Contains(calls, "sign") {
		t.Fatalf("upstream calls %q", calls)
	}
	ev = evs.last(t)
	if ev.Decision != DecisionDenied || ev.Reason != ReasonNotSelected || ev.Fingerprint != fx.personal.fp() || ev.Comment != "" {
		t.Fatalf("event %+v", ev)
	}

	// A key that the host agent does not have.
	other := newEd25519(t, 7, "other")
	if _, err := f.Sign(other.pub(), data); !errors.Is(err, ErrKeyNotSelected) {
		t.Fatalf("got %v, want ErrKeyNotSelected", err)
	}
}

func TestFilterSignFlags(t *testing.T) {
	fx := newFixture(t)
	f := NewFilter(context.Background(), fx.upstream, Options{Keys: []string{fx.rsaKey.fp()}})
	g := guestClient(t, f)
	data := []byte("rsa data")
	for _, tt := range []struct {
		flags  agent.SignatureFlags
		format string
	}{
		{0, ssh.KeyAlgoRSA},
		{agent.SignatureFlagRsaSha256, ssh.KeyAlgoRSASHA256},
		{agent.SignatureFlagRsaSha512, ssh.KeyAlgoRSASHA512},
		// The reserved flag does not reach the host agent.
		{agent.SignatureFlagReserved | agent.SignatureFlagRsaSha512, ssh.KeyAlgoRSASHA512},
		{1 << 20, ssh.KeyAlgoRSA},
	} {
		sig, err := g.SignWithFlags(fx.rsaKey.pub(), data, tt.flags)
		if err != nil {
			t.Fatalf("flags %d: %v", tt.flags, err)
		}
		if sig.Format != tt.format {
			t.Fatalf("flags %d: format %s, want %s", tt.flags, sig.Format, tt.format)
		}
		if err := fx.rsaKey.pub().Verify(data, sig); err != nil {
			t.Fatalf("flags %d: %v", tt.flags, err)
		}
	}
	for _, fl := range fx.upstream.flags {
		if fl&^(agent.SignatureFlagRsaSha256|agent.SignatureFlagRsaSha512) != 0 {
			t.Fatalf("upstream got flags %d", fl)
		}
	}
}

func TestFilterRefuses(t *testing.T) {
	fx := newFixture(t)
	f := NewFilter(context.Background(), fx.upstream, Options{Keys: []string{"work@laptop"}})
	g := guestClient(t, f)
	extra := newEd25519(t, 5, "extra")

	if err := g.Add(agent.AddedKey{PrivateKey: extra.priv, Comment: "extra"}); err == nil {
		t.Error("add passed")
	}
	if err := g.Add(agent.AddedKey{PrivateKey: extra.priv, Comment: "extra", LifetimeSecs: 60}); err == nil {
		t.Error("add with constraints passed")
	}
	if err := g.Remove(fx.work.pub()); err == nil {
		t.Error("remove passed")
	}
	if err := g.RemoveAll(); err == nil {
		t.Error("remove all passed")
	}
	if err := g.Lock([]byte("pass")); err == nil {
		t.Error("lock passed")
	}
	if err := g.Unlock([]byte("pass")); err == nil {
		t.Error("unlock passed")
	}
	if _, err := g.Extension("query", nil); !errors.Is(err, agent.ErrExtensionUnsupported) {
		t.Errorf("query extension: %v", err)
	}
	if _, err := f.Signers(); !errors.Is(err, ErrNotAllowed) {
		t.Errorf("signers: %v", err)
	}
	for name, err := range map[string]error{
		"add":        f.Add(agent.AddedKey{}),
		"remove":     f.Remove(fx.work.pub()),
		"remove all": f.RemoveAll(),
		"lock":       f.Lock(nil),
		"unlock":     f.Unlock(nil),
	} {
		if !errors.Is(err, ErrNotAllowed) {
			t.Errorf("%s: %v", name, err)
		}
	}

	// The host agent got none of these requests and still has all keys.
	for _, c := range fx.upstream.callList() {
		if c != "list" {
			t.Errorf("upstream got %q", c)
		}
	}
	keys, err := fx.upstream.ExtendedAgent.List()
	if err != nil || len(keys) != 3 {
		t.Fatalf("upstream keys %d, %v", len(keys), err)
	}
}

// rawCall sends one raw agent message to Serve and returns the answer.
func rawCall(t *testing.T, a agent.ExtendedAgent, msg []byte) []byte {
	t.Helper()
	var out bytes.Buffer
	in := bytes.NewReader(appendString(nil, msg))
	if err := Serve(struct {
		io.Reader
		io.Writer
	}{in, &out}, a); err != nil {
		t.Fatal(err)
	}
	ans, err := readFrame(&out)
	if err != nil {
		t.Fatal(err)
	}
	return ans
}

func TestServeRefusesOtherMessages(t *testing.T) {
	fx := newFixture(t)
	f := NewFilter(context.Background(), fx.upstream, Options{Keys: []string{"work@laptop"}})
	for _, typ := range []byte{
		1,  // SSH_AGENTC_REQUEST_RSA_IDENTITIES
		3,  // protocol 1 sign request
		7,  // protocol 1 add
		9,  // SSH_AGENTC_REMOVE_ALL_RSA_IDENTITIES
		17, // SSH_AGENTC_ADD_IDENTITY
		18, // SSH_AGENTC_REMOVE_IDENTITY
		19, // SSH_AGENTC_REMOVE_ALL_IDENTITIES
		20, // SSH_AGENTC_ADD_SMARTCARD_KEY
		21, // SSH_AGENTC_REMOVE_SMARTCARD_KEY
		22, // SSH_AGENTC_LOCK
		23, // SSH_AGENTC_UNLOCK
		25, // SSH_AGENTC_ADD_ID_CONSTRAINED
		26, // SSH_AGENTC_ADD_SMARTCARD_KEY_CONSTRAINED
		99, 255,
	} {
		msg := cat([]byte{typ}, wireString([]byte("pkcs11")), wireString([]byte("1234")))
		if ans := rawCall(t, f, msg); !bytes.Equal(ans, []byte{msgFailure}) {
			t.Errorf("message %d: answer %v", typ, ans)
		}
	}
	if calls := fx.upstream.callList(); len(calls) != 0 {
		t.Fatalf("upstream calls %q", calls)
	}
	// Bad sign requests.
	for name, msg := range map[string][]byte{
		"no flags":    cat([]byte{msgSignRequest}, wireString(fx.work.pub().Marshal()), wireString([]byte("x"))),
		"short":       {msgSignRequest, 0, 0},
		"empty blob":  cat([]byte{msgSignRequest}, wireString(nil), wireString([]byte("x")), []byte{0, 0, 0, 0}),
		"extra bytes": cat([]byte{msgSignRequest}, wireString(fx.work.pub().Marshal()), wireString([]byte("x")), []byte{0, 0, 0, 0, 1}),
		"bad ext":     {msgExtension, 0, 0, 0, 9},
	} {
		if ans := rawCall(t, f, msg); !bytes.Equal(ans, []byte{msgFailure}) {
			t.Errorf("%s: answer %v", name, ans)
		}
	}
}

func TestServeFrames(t *testing.T) {
	fx := newFixture(t)
	f := NewFilter(context.Background(), fx.upstream, Options{Keys: []string{"work@laptop"}})
	serve := func(in []byte) ([]byte, error) {
		var out bytes.Buffer
		err := Serve(struct {
			io.Reader
			io.Writer
		}{bytes.NewReader(in), &out}, f)
		return out.Bytes(), err
	}

	// A message of MaxFrame bytes is read and answered.
	big := make([]byte, MaxFrame)
	big[0] = 99
	out, err := serve(appendString(nil, big))
	if err != nil || !bytes.Equal(out, []byte{0, 0, 0, 1, msgFailure}) {
		t.Fatalf("frame of MaxFrame: %v, %v", err, out)
	}
	// One byte more stops Serve with no answer.
	out, err = serve(appendString(nil, append(big, 0)))
	if !errors.Is(err, ErrFrameTooLarge) || len(out) != 0 {
		t.Fatalf("large frame: %v, %d bytes out", err, len(out))
	}
	// A large length with no data also stops Serve at once.
	_, err = serve([]byte{0xff, 0xff, 0xff, 0xff})
	if !errors.Is(err, ErrFrameTooLarge) {
		t.Fatalf("large length: %v", err)
	}
	if _, err = serve([]byte{0, 0, 0, 0}); !errors.Is(err, errEmptyFrame) {
		t.Fatalf("empty frame: %v", err)
	}
	if _, err = serve([]byte{0, 0, 0, 5, 11}); err == nil {
		t.Fatal("cut frame passed")
	}
	if _, err = serve([]byte{0, 0}); err == nil {
		t.Fatal("cut header passed")
	}
	if _, err = serve(nil); err != nil {
		t.Fatalf("no data: %v", err)
	}
	// Two requests in one stream get two answers.
	req := appendString(nil, []byte{msgRequestIdentities})
	out, err = serve(append(req, req...))
	if err != nil {
		t.Fatal(err)
	}
	r := bytes.NewReader(out)
	for range 2 {
		ans, err := readFrame(r)
		if err != nil || ans[0] != msgIdentitiesAnswer {
			t.Fatalf("answer %v, %v", ans, err)
		}
	}
}

// recordConfirm is a Confirmer that records the requests and gives fixed
// answers.
type recordConfirm struct {
	mu   sync.Mutex
	reqs []SignRequest
	ans  Answer
	err  error
}

func (c *recordConfirm) ConfirmSign(_ context.Context, req SignRequest) (Answer, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.reqs = append(c.reqs, req)
	return c.ans, c.err
}

func (c *recordConfirm) count() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.reqs)
}

func TestFilterConfirm(t *testing.T) {
	fx := newFixture(t)
	data := []byte("data")
	tests := []struct {
		name      string
		ans       Answer
		err       error
		wantOK    bool
		wantScope string
		reason    string
	}{
		{"allow once", Answer{Allow: true, Scope: ScopeOnce}, nil, true, ScopeOnce, ReasonAnswer},
		{"allow default scope", Answer{Allow: true}, nil, true, ScopeOnce, ReasonAnswer},
		{"allow unknown scope", Answer{Allow: true, Scope: "always"}, nil, true, ScopeOnce, ReasonAnswer},
		{"deny", Answer{}, nil, false, ScopeOnce, ReasonAnswer},
		{"error", Answer{Allow: true}, errors.New("too many approvals"), false, "", ReasonConfirmError},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c := &recordConfirm{ans: tt.ans, err: tt.err}
			evs := &events{}
			grants := &Grants{}
			f := NewFilter(context.Background(), fx.upstream, Options{
				Keys: []string{"work@laptop"}, Confirmer: c, Grants: grants, OnSign: evs.add,
				Process: &Process{PID: 42, Command: "git\x1b[2J push", User: "agent"},
			})
			g := guestClient(t, f)
			before := len(fx.upstream.callList())
			_, err := g.Sign(fx.work.pub(), data)
			if (err == nil) != tt.wantOK {
				t.Fatalf("sign error %v, want ok %v", err, tt.wantOK)
			}
			ev := evs.last(t)
			wantDecision := DecisionDenied
			if tt.wantOK {
				wantDecision = DecisionAllowed
			}
			if ev.Decision != wantDecision || ev.Scope != tt.wantScope || ev.Reason != tt.reason {
				t.Fatalf("event %+v", ev)
			}
			if c.count() != 1 {
				t.Fatalf("%d questions", c.count())
			}
			req := c.reqs[0]
			if req.Fingerprint != fx.work.fp() || req.KeyType != "ssh-ed25519" || req.Comment != "work@laptop" || req.Purpose != PurposeUnknown {
				t.Fatalf("request %+v", req)
			}
			if req.Process == nil || req.Process.PID != 42 || strings.ContainsRune(req.Process.Command, 0x1b) {
				t.Fatalf("process %+v", req.Process)
			}
			if grants.Has(fx.work.fp()) {
				t.Fatal("grant without a sandbox answer")
			}
			if !tt.wantOK && slices.Contains(fx.upstream.callList()[before:], "sign") {
				t.Fatal("a denied signature reached the host agent")
			}
		})
	}
}

func TestFilterGrant(t *testing.T) {
	fx := newFixture(t)
	c := &recordConfirm{ans: Answer{Allow: true, Scope: ScopeSandbox}}
	evs := &events{}
	grants := &Grants{}
	opts := Options{Keys: []string{"work@laptop", "personal@laptop"}, Confirmer: c, Grants: grants, OnSign: evs.add}
	g := guestClient(t, NewFilter(context.Background(), fx.upstream, opts))
	if _, err := g.Sign(fx.work.pub(), []byte("a")); err != nil {
		t.Fatal(err)
	}
	if !grants.Has(fx.work.fp()) {
		t.Fatal("no grant after a sandbox answer")
	}
	// A new connection of the same sandbox uses the grant.
	c.ans = Answer{}
	g2 := guestClient(t, NewFilter(context.Background(), fx.upstream, opts))
	if _, err := g2.Sign(fx.work.pub(), []byte("b")); err != nil {
		t.Fatal(err)
	}
	if c.count() != 1 {
		t.Fatalf("%d questions, want 1", c.count())
	}
	if ev := evs.last(t); ev.Decision != DecisionAllowed || ev.Scope != ScopeSandbox || ev.Reason != ReasonGrant {
		t.Fatalf("event %+v", ev)
	}
	// The grant is for one key only.
	if _, err := g2.Sign(fx.personal.pub(), []byte("c")); err == nil {
		t.Fatalf("other key: %v", err)
	}
	if c.count() != 2 {
		t.Fatalf("%d questions, want 2", c.count())
	}
	grants.Clear()
	if grants.Has(fx.work.fp()) {
		t.Fatal("grant after Clear")
	}
}

func TestFilterConfirmContext(t *testing.T) {
	fx := newFixture(t)
	ctx, cancel := context.WithCancel(context.Background())
	started := make(chan struct{})
	c := ConfirmFunc(func(ctx context.Context, _ SignRequest) (Answer, error) {
		close(started)
		<-ctx.Done()
		return Answer{}, ctx.Err()
	})
	f := NewFilter(ctx, fx.upstream, Options{Keys: []string{"work@laptop"}, Confirmer: c})
	done := make(chan error, 1)
	go func() {
		_, err := f.Sign(fx.work.pub(), []byte("x"))
		done <- err
	}()
	<-started
	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, ErrDenied) {
			t.Fatalf("got %v, want ErrDenied", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the question did not end with the context")
	}
}

// sessionBind returns the contents of a session-bind request, signed by
// host.
func sessionBind(t testing.TB, host testKey, sid []byte, forwarding bool) []byte {
	t.Helper()
	sig, err := host.signer.Sign(rand.Reader, sid)
	if err != nil {
		t.Fatal(err)
	}
	fwd := byte(0)
	if forwarding {
		fwd = 1
	}
	return cat(wireString(host.pub().Marshal()), wireString(sid), wireString(ssh.Marshal(sig)), []byte{fwd})
}

// userAuthData returns the data to sign of a public key login.
func userAuthData(sid []byte, user string, key ssh.PublicKey, hostKey ssh.PublicKey) []byte {
	method := methodPubkey
	if hostKey != nil {
		method = methodHostKey
	}
	b := cat(wireString(sid), []byte{msgUserAuth}, wireString([]byte(user)), wireString([]byte("ssh-connection")),
		wireString([]byte(method)), []byte{1}, wireString([]byte(key.Type())), wireString(key.Marshal()))
	if hostKey != nil {
		b = append(b, wireString(hostKey.Marshal())...)
	}
	return b
}

func TestFilterSessionBind(t *testing.T) {
	fx := newFixture(t)
	host := newEd25519(t, 8, "host")
	sid := bytes.Repeat([]byte{0xab}, 32)
	c := &recordConfirm{ans: Answer{Allow: true}}
	fx.upstream.extResult = []byte{msgSuccess}
	f := NewFilter(context.Background(), fx.upstream, Options{Keys: []string{"work@laptop"}, Confirmer: c})
	g := guestClient(t, f)

	// A login before a bind shows the host key of the data, as not
	// checked.
	other := newEd25519(t, 6, "other host")
	if _, err := g.Sign(fx.work.pub(), userAuthData(bytes.Repeat([]byte{1}, 32), "git", fx.work.pub(), other.pub())); err != nil {
		t.Fatal(err)
	}
	if r := c.reqs[0]; r.Purpose != PurposeAuth || r.User != "git" || r.ServerHostKey != other.fp() || r.ServerHostKeyVerified {
		t.Fatalf("request %+v", r)
	}

	if _, err := g.Extension(ExtSessionBind, sessionBind(t, host, sid, false)); err != nil {
		t.Fatal(err)
	}
	if calls := fx.upstream.callList(); !slices.Contains(calls, "extension "+ExtSessionBind) {
		t.Fatalf("upstream calls %q", calls)
	}
	if _, err := g.Sign(fx.work.pub(), userAuthData(sid, "git", fx.work.pub(), nil)); err != nil {
		t.Fatal(err)
	}
	if r := c.reqs[1]; r.Purpose != PurposeAuth || r.ServerHostKey != host.fp() || !r.ServerHostKeyVerified {
		t.Fatalf("request %+v", r)
	}

	// A bind with a bad signature does not reach the host agent.
	before := len(fx.upstream.callList())
	bad := sessionBind(t, host, sid, false)
	bad[len(bad)-2] ^= 1
	if _, err := g.Extension(ExtSessionBind, bad); err == nil || errors.Is(err, agent.ErrExtensionUnsupported) {
		t.Fatalf("bad bind: %v", err)
	}
	if _, err := g.Extension(ExtSessionBind, []byte{1, 2, 3}); err == nil {
		t.Fatal("bad data passed")
	}
	if calls := fx.upstream.callList()[before:]; len(calls) != 0 {
		t.Fatalf("upstream calls %q", calls)
	}

	// An agent with no session-bind support gives "unsupported".
	fx.upstream.extResult = nil
	if _, err := g.Extension(ExtSessionBind, sessionBind(t, host, bytes.Repeat([]byte{2}, 32), true)); !errors.Is(err, agent.ErrExtensionUnsupported) {
		t.Fatalf("got %v", err)
	}

	// At most maxBinds binds on one connection.
	fx.upstream.extResult = []byte{msgSuccess}
	f2 := NewFilter(context.Background(), fx.upstream, Options{})
	for i := range maxBinds + 1 {
		_, err := f2.Extension(ExtSessionBind, sessionBind(t, host, bytes.Repeat([]byte{byte(i + 1)}, 32), true))
		if (err == nil) != (i < maxBinds) {
			t.Fatalf("bind %d: %v", i, err)
		}
	}
}

// TestFilterSSHLogin runs a real SSH login with the x/crypto client and
// server through the Filter, as a guest SSH client would do it.
func TestFilterSSHLogin(t *testing.T) {
	fx := newFixture(t)
	host := newEd25519(t, 8, "host")
	c := &recordConfirm{ans: Answer{Allow: true}}
	f := NewFilter(context.Background(), fx.upstream, Options{Keys: []string{"work@laptop"}, Confirmer: c})
	g := guestClient(t, f)

	srvConf := &ssh.ServerConfig{
		PublicKeyCallback: func(_ ssh.ConnMetadata, k ssh.PublicKey) (*ssh.Permissions, error) {
			if bytes.Equal(k.Marshal(), fx.work.pub().Marshal()) {
				return nil, nil
			}
			return nil, errors.New("unknown key")
		},
	}
	srvConf.AddHostKey(host.signer)
	// The SSH handshake needs a buffered connection: both ends write first.
	cc, sc := socketPair(t)
	srvErr := make(chan error, 1)
	go func() {
		conn, chans, reqs, err := ssh.NewServerConn(sc, srvConf)
		if err == nil {
			go ssh.DiscardRequests(reqs)
			go func() {
				for ch := range chans {
					ch.Reject(ssh.Prohibited, "no")
				}
			}()
			conn.Close()
		}
		srvErr <- err
	}()
	conn, _, _, err := ssh.NewClientConn(cc, "pipe", &ssh.ClientConfig{
		User:            "git",
		Auth:            []ssh.AuthMethod{ssh.PublicKeysCallback(g.Signers)},
		HostKeyCallback: ssh.FixedHostKey(host.pub()),
	})
	if err != nil {
		t.Fatalf("login: %v", err)
	}
	conn.Close()
	if err := <-srvErr; err != nil {
		t.Fatalf("server: %v", err)
	}
	if c.count() == 0 {
		t.Fatal("no question")
	}
	if r := c.reqs[c.count()-1]; r.Purpose != PurposeAuth || r.User != "git" || r.Fingerprint != fx.work.fp() {
		t.Fatalf("request %+v", r)
	}
}

// socketPair returns the two ends of a Unix socket connection.
func socketPair(t *testing.T) (net.Conn, net.Conn) {
	t.Helper()
	ln, err := net.Listen("unix", filepath.Join(sockTempDir(t), "pair.sock"))
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	accepted := make(chan net.Conn, 1)
	go func() {
		c, err := ln.Accept()
		if err != nil {
			c = nil
		}
		accepted <- c
	}()
	cc, err := net.Dial("unix", ln.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	sc := <-accepted
	if sc == nil {
		t.Fatal("accept failed")
	}
	t.Cleanup(func() {
		cc.Close()
		sc.Close()
	})
	return cc, sc
}

// TestFilterOverSocket connects the parts as the daemon does: Discover finds
// the socket of a keyring agent, Socket.Dial connects to it, and the Filter
// serves a guest client over that connection.
func TestFilterOverSocket(t *testing.T) {
	fx := newFixture(t)
	e := testEnv(t)
	e.first = []Candidate{{Path: serveAgent(t, fx.upstream), Source: SourceOpenSSH}}
	ctx := context.Background()
	s, err := e.discover(ctx, "")
	if err != nil || s.Source != SourceOpenSSH {
		t.Fatalf("discover: %+v, %v", s, err)
	}
	conn, err := s.Dial(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close() })

	evs := &events{}
	f := NewFilter(ctx, agent.NewClient(conn), Options{Keys: []string{"work@laptop"}, OnSign: evs.add})
	g := guestClient(t, f)
	keys, err := g.List()
	if err != nil {
		t.Fatal(err)
	}
	if got := comments(keys); !slices.Equal(got, []string{"work@laptop"}) {
		t.Fatalf("keys %q", got)
	}
	data := []byte("data over the socket")
	sig, err := g.Sign(fx.work.pub(), data)
	if err != nil {
		t.Fatal(err)
	}
	if err := fx.work.pub().Verify(data, sig); err != nil {
		t.Fatalf("bad signature: %v", err)
	}
	if ev := evs.last(t); ev.Decision != DecisionAllowed || ev.Fingerprint != fx.work.fp() {
		t.Fatalf("event %+v", ev)
	}
	if _, err := g.Sign(fx.personal.pub(), data); err == nil {
		t.Fatal("sign with a key that is not selected passed")
	}
	if err := g.RemoveAll(); err == nil {
		t.Fatal("remove all passed")
	}
	for _, c := range fx.upstream.callList() {
		if c != "list" && c != "sign" {
			t.Fatalf("upstream got %q", c)
		}
	}
	if keys, err := fx.upstream.ExtendedAgent.List(); err != nil || len(keys) != 3 {
		t.Fatalf("upstream keys %d, %v", len(keys), err)
	}
}
