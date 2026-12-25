package sshagent

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/agent"
	"golang.org/x/crypto/ssh/knownhosts"
)

// boundedFixture is a host keyring, a server host key and a known hosts
// file that gives the host key to github.com.
type boundedFixture struct {
	*fixture
	host  testKey
	known *KnownHosts
	evs   *events
}

func newBoundedFixture(t *testing.T) *boundedFixture {
	t.Helper()
	fx := &boundedFixture{fixture: newFixture(t), host: newEd25519(t, 8, "host"), evs: &events{}}
	fx.known = ParseKnownHosts([]byte(knownhosts.Line([]string{"github.com"}, fx.host.pub()) + "\n"))
	return fx
}

// bounded returns a Bounded agent over the keyring of fx with opts. The
// known hosts and the event recorder of fx apply when opts has none.
func (fx *boundedFixture) bounded(opts BoundedOptions) *Bounded {
	if opts.KnownHosts == nil {
		opts.KnownHosts = fx.known
	}
	if opts.OnSign == nil {
		opts.OnSign = fx.evs.add
	}
	return NewBounded(fx.upstream, opts)
}

// signs counts the sign requests that reached the keyring.
func (fx *boundedFixture) signs() int {
	n := 0
	for _, c := range fx.upstream.callList() {
		if c == "sign" {
			n++
		}
	}
	return n
}

func TestParseDestination(t *testing.T) {
	for in, want := range map[string]Destination{
		"github.com":         {Host: "github.com"},
		"git@github.com":     {User: "git", Host: "github.com"},
		"Git@GitHub.com":     {User: "Git", Host: "github.com"},
		"deploy@example.org": {User: "deploy", Host: "example.org"},
	} {
		got, ok := ParseDestination(in)
		if !ok || got != want {
			t.Errorf("ParseDestination(%q) = %+v, %v; want %+v", in, got, ok, want)
		}
	}
	for _, in := range []string{"", "@github.com", "git@", "a@b@c"} {
		if got, ok := ParseDestination(in); ok {
			t.Errorf("ParseDestination(%q) = %+v, want no destination", in, got)
		}
	}
}

func TestBoundedSignNamespaces(t *testing.T) {
	fx := newBoundedFixture(t)
	b := fx.bounded(BoundedOptions{Sign: []string{"git"}})
	g := guestClient(t, b)

	if _, err := g.Sign(fx.work.pub(), sshsigData("git", "sha512")); err != nil {
		t.Fatalf("git signature: %v", err)
	}
	if fx.signs() != 1 {
		t.Fatalf("the keyring got %d sign requests, want 1", fx.signs())
	}
	if fx.evs.count() != 0 {
		t.Fatalf("an allowed request without ReportAll gave %d events", fx.evs.count())
	}
	for _, tc := range []struct {
		name string
		data []byte
	}{
		{"file namespace", sshsigData("file", "sha512")},
		{"git prefix", sshsigData("gitx", "sha512")},
		{"unknown data", []byte("random data to sign")},
		{"short sshsig", []byte(sshsigMagic)},
		{"sshsig trailing", append(sshsigData("git", "sha512"), 0)},
	} {
		if _, err := g.Sign(fx.work.pub(), tc.data); err == nil {
			t.Errorf("%s: signed", tc.name)
		}
	}
	if fx.signs() != 1 || fx.evs.count() != 5 {
		t.Fatalf("%d sign requests reached the keyring, %d events", fx.signs(), fx.evs.count())
	}
	ev := fx.evs.evs[0]
	if ev.Decision != DecisionDenied || ev.Reason != ReasonOutOfBounds || ev.Purpose != PurposeSSHSig || ev.Namespace != "file" ||
		ev.Fingerprint != fx.work.fp() {
		t.Fatalf("event %+v", ev)
	}

	// No grant of a namespace: no SSHSIG signature.
	b = fx.bounded(BoundedOptions{})
	if _, err := b.Sign(fx.work.pub(), sshsigData("git", "sha512")); !errors.Is(err, ErrOutOfBounds) {
		t.Fatalf("no namespace: %v", err)
	}
}

func TestBoundedUnrestricted(t *testing.T) {
	fx := newBoundedFixture(t)
	b := fx.bounded(BoundedOptions{Unrestricted: true, ReportAll: true})
	g := guestClient(t, b)
	for name, data := range map[string][]byte{
		"sshsig":  sshsigData("file", "sha512"),
		"unknown": []byte("random data to sign"),
		"login":   userAuthData(bytes.Repeat([]byte{1}, 32), "git", fx.work.pub(), nil),
	} {
		if _, err := g.Sign(fx.work.pub(), data); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
	if fx.signs() != 3 || fx.evs.count() != 3 {
		t.Fatalf("%d sign requests and %d events, want 3 and 3", fx.signs(), fx.evs.count())
	}
	if ev := fx.evs.last(t); ev.Decision != DecisionAllowed || ev.Reason != ReasonNoConfirm {
		t.Fatalf("event %+v", ev)
	}
	// A key that the keyring does not have fails in the keyring.
	other := newEd25519(t, 9, "other")
	if _, err := g.Sign(other.pub(), []byte("x")); err == nil {
		t.Fatal("signed with a key that the keyring does not have")
	}
	if ev := fx.evs.last(t); ev.Decision != DecisionFailed || ev.Reason != ReasonAgentError {
		t.Fatalf("event %+v", ev)
	}
}

// TestBoundedSignFlags checks that only the RSA SHA-2 flags reach the
// inner agent.
func TestBoundedSignFlags(t *testing.T) {
	fx := newBoundedFixture(t)
	g := guestClient(t, fx.bounded(BoundedOptions{Unrestricted: true}))
	data := []byte("rsa data")
	sig, err := g.SignWithFlags(fx.rsaKey.pub(), data, agent.SignatureFlagReserved|agent.SignatureFlagRsaSha512)
	if err != nil {
		t.Fatal(err)
	}
	if sig.Format != ssh.KeyAlgoRSASHA512 {
		t.Fatalf("format %s, want %s", sig.Format, ssh.KeyAlgoRSASHA512)
	}
	if err := fx.rsaKey.pub().Verify(data, sig); err != nil {
		t.Fatal(err)
	}
	for _, fl := range fx.upstream.flags {
		if fl&^(agent.SignatureFlagRsaSha256|agent.SignatureFlagRsaSha512) != 0 {
			t.Fatalf("inner agent got flags %d", fl)
		}
	}
}

func TestBoundedLogin(t *testing.T) {
	fx := newBoundedFixture(t)
	sid := bytes.Repeat([]byte{0xab}, 32)
	bind := sessionBind(t, fx.host, sid, false)
	work := fx.work.pub()
	other := newEd25519(t, 9, "other host")

	type step struct {
		binds [][]byte
		key   ssh.PublicKey
		data  []byte
		flags agent.SignatureFlags
	}
	auth := []Destination{{Host: "github.com"}}
	cases := []struct {
		name  string
		opts  BoundedOptions
		step  step
		allow bool
	}{
		{"bound login", BoundedOptions{Authenticate: auth}, step{binds: [][]byte{bind}, key: work, data: userAuthData(sid, "git", work, nil)}, true},
		{"hostbound login", BoundedOptions{Authenticate: auth}, step{binds: [][]byte{bind}, key: work, data: userAuthData(sid, "git", work, fx.host.pub())}, true},
		{"user of the entry", BoundedOptions{Authenticate: []Destination{{User: "git", Host: "github.com"}}},
			step{binds: [][]byte{bind}, key: work, data: userAuthData(sid, "git", work, nil)}, true},
		{"no binding", BoundedOptions{Authenticate: auth}, step{key: work, data: userAuthData(sid, "git", work, nil)}, false},
		{"other session", BoundedOptions{Authenticate: auth},
			step{binds: [][]byte{bind}, key: work, data: userAuthData(bytes.Repeat([]byte{1}, 32), "git", work, nil)}, false},
		{"forwarding binding", BoundedOptions{Authenticate: auth},
			step{binds: [][]byte{sessionBind(t, fx.host, sid, true)}, key: work, data: userAuthData(sid, "git", work, nil)}, false},
		{"unknown server", BoundedOptions{Authenticate: auth},
			step{binds: [][]byte{sessionBind(t, other, sid, false)}, key: work, data: userAuthData(sid, "git", work, nil)}, false},
		{"other server granted", BoundedOptions{Authenticate: []Destination{{Host: "gitlab.com"}}},
			step{binds: [][]byte{bind}, key: work, data: userAuthData(sid, "git", work, nil)}, false},
		{"other user", BoundedOptions{Authenticate: []Destination{{User: "git", Host: "github.com"}}},
			step{binds: [][]byte{bind}, key: work, data: userAuthData(sid, "root", work, nil)}, false},
		{"no authenticate", BoundedOptions{Sign: []string{"git"}}, step{binds: [][]byte{bind}, key: work, data: userAuthData(sid, "git", work, nil)}, false},
		{"other embedded key", BoundedOptions{Authenticate: auth},
			step{binds: [][]byte{bind}, key: work, data: userAuthData(sid, "git", fx.personal.pub(), nil)}, false},
		{"hostbound other host key", BoundedOptions{Authenticate: auth},
			step{binds: [][]byte{bind}, key: work, data: userAuthData(sid, "git", work, other.pub())}, false},
		{"not a user auth message", BoundedOptions{Authenticate: auth},
			step{binds: [][]byte{bind}, key: work, data: otherMessage(userAuthData(sid, "git", work, nil))}, false},
		{"empty known hosts", BoundedOptions{Authenticate: auth, KnownHosts: ParseKnownHosts(nil)},
			step{binds: [][]byte{bind}, key: work, data: userAuthData(sid, "git", work, nil)}, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fx.upstream.extResult = []byte{msgSuccess}
			b := fx.bounded(tc.opts)
			g := guestClient(t, b)
			for _, bd := range tc.step.binds {
				if _, err := g.Extension(ExtSessionBind, bd); err != nil {
					t.Fatalf("bind: %v", err)
				}
			}
			before := fx.signs()
			_, err := g.SignWithFlags(tc.step.key, tc.step.data, tc.step.flags)
			if (err == nil) != tc.allow {
				t.Fatalf("sign: %v, want allowed %v", err, tc.allow)
			}
			if got := fx.signs() - before; got != map[bool]int{true: 1, false: 0}[tc.allow] {
				t.Fatalf("the keyring got %d sign requests", got)
			}
			if !tc.allow {
				if ev := fx.evs.last(t); ev.Decision != DecisionDenied || ev.Reason != ReasonOutOfBounds {
					t.Fatalf("event %+v", ev)
				}
			}
		})
	}
}

// TestBoundedLoginInnerNoBind checks a login when the inner agent does not
// know session-bind@openssh.com, as the agent of x/crypto: the guest gets
// SSH_AGENT_FAILURE, and Bounded keeps the binding for its own checks.
func TestBoundedLoginInnerNoBind(t *testing.T) {
	fx := newBoundedFixture(t)
	sid := bytes.Repeat([]byte{0xcd}, 48)
	b := fx.bounded(BoundedOptions{Authenticate: []Destination{{Host: "github.com"}}})
	if ans := rawCall(t, b, cat([]byte{msgExtension}, wireString([]byte(ExtSessionBind)), sessionBind(t, fx.host, sid, false))); !bytes.Equal(ans, []byte{msgFailure}) {
		t.Fatalf("bind answer %v, want SSH_AGENT_FAILURE", ans)
	}
	if !slices.Contains(fx.upstream.callList(), "extension "+ExtSessionBind) {
		t.Fatalf("the bind did not reach the inner agent: %q", fx.upstream.callList())
	}
	if _, err := b.Sign(fx.work.pub(), userAuthData(sid, "git", fx.work.pub(), nil)); err != nil {
		t.Fatalf("login after the bind: %v", err)
	}
}

// The answers to extensions are SSH_AGENT_FAILURE or SSH_AGENT_SUCCESS with
// no body, never SSH_AGENT_EXTENSION_FAILURE.
func TestBoundedExtensionAnswers(t *testing.T) {
	fx := newBoundedFixture(t)
	sid := bytes.Repeat([]byte{0xef}, 32)
	good := sessionBind(t, fx.host, sid, false)
	bad := slices.Clone(good)
	bad[len(bad)-2] ^= 1

	fx.upstream.extResult = []byte{msgSuccess}
	b := fx.bounded(BoundedOptions{Authenticate: []Destination{{Host: "github.com"}}})
	ext := func(name string, contents []byte) []byte {
		return rawCall(t, b, cat([]byte{msgExtension}, wireString([]byte(name)), contents))
	}
	if ans := ext(ExtSessionBind, good); !bytes.Equal(ans, []byte{msgSuccess}) {
		t.Fatalf("good bind: answer %v", ans)
	}
	before := len(fx.upstream.callList())
	for name, ans := range map[string][]byte{
		"bad signature": ext(ExtSessionBind, bad),
		"bad data":      ext(ExtSessionBind, []byte{1, 2, 3}),
		"other":         ext("query", nil),
		"restrict":      ext("restrict-destination-v00@openssh.com", []byte{0, 0, 0, 0}),
	} {
		if !bytes.Equal(ans, []byte{msgFailure}) {
			t.Errorf("%s: answer %v, want SSH_AGENT_FAILURE", name, ans)
		}
	}
	if calls := fx.upstream.callList()[before:]; len(calls) != 0 {
		t.Fatalf("refused extensions reached the inner agent: %q", calls)
	}
	// An inner agent that fails the bind gives SSH_AGENT_FAILURE too.
	fx.upstream.extResult, fx.upstream.extErr = nil, errors.New("inner failure")
	if ans := ext(ExtSessionBind, sessionBind(t, fx.host, bytes.Repeat([]byte{1}, 32), false)); !bytes.Equal(ans, []byte{msgFailure}) {
		t.Fatalf("inner failure: answer %v", ans)
	}

	// At most maxBinds bindings on one connection.
	fx.upstream.extResult, fx.upstream.extErr = []byte{msgSuccess}, nil
	b2 := fx.bounded(BoundedOptions{})
	for i := range maxBinds + 1 {
		_, err := b2.Extension(ExtSessionBind, sessionBind(t, fx.host, bytes.Repeat([]byte{byte(i + 1)}, 32), false))
		if (err == nil) != (i < maxBinds) {
			t.Fatalf("bind %d: %v", i, err)
		}
	}
}

func TestBoundedRefusesKeyChanges(t *testing.T) {
	fx := newBoundedFixture(t)
	b := fx.bounded(BoundedOptions{Unrestricted: true})
	for _, typ := range []byte{17, 18, 19, 22, 23, 25} {
		msg := cat([]byte{typ}, wireString([]byte("x")), wireString([]byte("y")))
		if ans := rawCall(t, b, msg); !bytes.Equal(ans, []byte{msgFailure}) {
			t.Errorf("message %d: answer %v", typ, ans)
		}
	}
	if err := b.Add(agent.AddedKey{}); !errors.Is(err, ErrNotAllowed) {
		t.Errorf("Add: %v", err)
	}
	if err := b.Remove(fx.work.pub()); !errors.Is(err, ErrNotAllowed) {
		t.Errorf("Remove: %v", err)
	}
	if err := b.RemoveAll(); !errors.Is(err, ErrNotAllowed) {
		t.Errorf("RemoveAll: %v", err)
	}
	if err := b.Lock(nil); !errors.Is(err, ErrNotAllowed) {
		t.Errorf("Lock: %v", err)
	}
	if err := b.Unlock(nil); !errors.Is(err, ErrNotAllowed) {
		t.Errorf("Unlock: %v", err)
	}
	if s, err := b.Signers(); s != nil || !errors.Is(err, ErrNotAllowed) {
		t.Errorf("Signers: %v, %v", s, err)
	}
	if calls := fx.upstream.callList(); len(calls) != 0 {
		t.Fatalf("the inner agent got %q", calls)
	}
	keys, err := b.List()
	if err != nil || len(keys) != 3 {
		t.Fatalf("List: %d keys, %v", len(keys), err)
	}
}

func TestLoginAlgorithm(t *testing.T) {
	rsaKey := newRSA(t, "rsa").pub()
	ed := newEd25519(t, 1, "ed").pub()
	for _, tc := range []struct {
		key   ssh.PublicKey
		alg   string
		flags agent.SignatureFlags
		want  bool
	}{
		{ed, ssh.KeyAlgoED25519, 0, true},
		{ed, ssh.KeyAlgoRSA, 0, false},
		{rsaKey, ssh.KeyAlgoRSA, 0, true},
		{rsaKey, ssh.KeyAlgoRSASHA256, agent.SignatureFlagRsaSha256, true},
		{rsaKey, ssh.KeyAlgoRSASHA512, agent.SignatureFlagRsaSha512, true},
		{rsaKey, ssh.KeyAlgoRSASHA512, 0, false},
		{rsaKey, ssh.KeyAlgoRSASHA256, agent.SignatureFlagRsaSha512, false},
		{rsaKey, ssh.KeyAlgoRSA, agent.SignatureFlagRsaSha256, false},
		{rsaKey, ssh.KeyAlgoED25519, 0, false},
	} {
		if got := loginAlgorithm(tc.key, tc.alg, tc.flags); got != tc.want {
			t.Errorf("loginAlgorithm(%s, %s, %d) = %v", tc.key.Type(), tc.alg, tc.flags, got)
		}
	}
}

func TestKnownHosts(t *testing.T) {
	host := newEd25519(t, 8, "host").pub()
	other := newEd25519(t, 9, "other").pub()
	line := func(pattern string, k ssh.PublicKey) string { return knownhosts.Line([]string{pattern}, k) }
	hashed := knownhosts.HashHostname("hashed.example")
	cases := []struct {
		name string
		file string
		host string
		want bool
	}{
		{"plain", line("github.com", host), "github.com", true},
		{"case", line("GitHub.COM", host), "github.com", true},
		{"query case", line("github.com", host), "GitHub.com", true},
		{"other name", line("github.com", host), "gitlab.com", false},
		{"other key", line("github.com", other), "github.com", false},
		{"list", knownhosts.Line([]string{"a.example", "github.com"}, host), "github.com", true},
		{"wildcard", line("*.example.org", host), "git.example.org", true},
		{"wildcard no match", line("*.example.org", host), "example.org", false},
		{"one character", line("git?.example", host), "git1.example", true},
		{"negation", "*.example.org,!bad.example.org " + strings.TrimPrefix(line("x", host), "x "), "bad.example.org", false},
		{"negation other", "*.example.org,!bad.example.org " + strings.TrimPrefix(line("x", host), "x "), "good.example.org", true},
		{"port 22", line("[github.com]:22", host), "github.com", true},
		{"other port", line("[github.com]:2222", host), "github.com", false},
		{"hashed", hashed + " " + strings.TrimPrefix(line("x", host), "x "), "hashed.example", true},
		{"hashed other", hashed + " " + strings.TrimPrefix(line("x", host), "x "), "other.example", false},
		{"revoked", line("github.com", host) + "\n@revoked * " + strings.TrimPrefix(line("x", host), "x "), "github.com", false},
		{"revoked first", "@revoked * " + strings.TrimPrefix(line("x", host), "x ") + "\n" + line("github.com", host), "github.com", false},
		{"revoked other key", line("github.com", host) + "\n@revoked * " + strings.TrimPrefix(line("x", other), "x "), "github.com", true},
		{"cert authority", "@cert-authority *.example " + strings.TrimPrefix(line("x", host), "x "), "a.example", false},
		{"comment and bad lines", "# github.com\nnot a line\n\n" + line("github.com", host), "github.com", true},
		{"CRLF", line("github.com", host) + "\r\n", "github.com", true},
		{"bracket pattern", line("git[hub].com", host), "github.com", false},
		{"empty host", line("*", host), "", false},
	}
	for _, tc := range cases {
		kh := ParseKnownHosts([]byte(tc.file))
		if got := kh.Trusts(tc.host, host.Marshal()); got != tc.want {
			t.Errorf("%s: Trusts = %v, want %v", tc.name, got, tc.want)
		}
	}
	// A line that is too long is skipped, and the next line is read.
	long := strings.Repeat("a", maxKnownHostsLine+1) + "\n" + line("github.com", host)
	if !ParseKnownHosts([]byte(long)).Trusts("github.com", host.Marshal()) {
		t.Error("the line after a long line was not read")
	}
	var nilKH *KnownHosts
	if nilKH.Trusts("github.com", host.Marshal()) {
		t.Error("nil known hosts trust a key")
	}
}

func TestReadKnownHosts(t *testing.T) {
	host := newEd25519(t, 8, "host").pub()
	dir := t.TempDir()
	good := filepath.Join(dir, "known_hosts")
	if err := os.WriteFile(good, []byte(knownhosts.Line([]string{"github.com"}, host)+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	missing := filepath.Join(dir, "missing")
	kh, err := ReadKnownHosts(missing, good)
	if runtime.GOOS != "linux" && runtime.GOOS != "darwin" {
		// fileOwner refuses all files on this OS.
		if err == nil {
			t.Fatal("no error on an OS with no file owners")
		}
		return
	}
	if err != nil || !kh.Trusts("github.com", host.Marshal()) {
		t.Fatalf("ReadKnownHosts: %v, trusts %v", err, kh.Trusts("github.com", host.Marshal()))
	}

	// A folder fails the check; the keys of the other files stay.
	kh, err = ReadKnownHosts(dir, good)
	if !errors.Is(err, errKnownHostsFile) || !kh.Trusts("github.com", host.Marshal()) {
		t.Fatalf("folder: %v", err)
	}
	if strings.Contains(err.Error(), dir) {
		t.Fatal("the error names the path")
	}

	// A file that is too large fails the check.
	big := filepath.Join(dir, "big")
	if err := os.WriteFile(big, bytes.Repeat([]byte("#\n"), MaxKnownHostsFile/2+1), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadKnownHosts(big); !errors.Is(err, errKnownHostsFile) {
		t.Fatalf("large file: %v", err)
	}

	// A symbolic link to a good file is read: the target is a regular file
	// of the user.
	link := filepath.Join(dir, "link")
	if err := os.Symlink(good, link); err != nil {
		t.Fatal(err)
	}
	if kh, err := ReadKnownHosts(link); err != nil || !kh.Trusts("github.com", host.Marshal()) {
		t.Fatalf("link: %v", err)
	}

	// A file of another user fails the check.
	if os.Geteuid() == 0 {
		foreign := filepath.Join(dir, "foreign")
		if err := os.WriteFile(foreign, []byte(knownhosts.Line([]string{"github.com"}, host)+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.Chown(foreign, 12345, 12345); err != nil {
			t.Fatal(err)
		}
		if kh, err := ReadKnownHosts(foreign); !errors.Is(err, errKnownHostsFile) || kh.Trusts("github.com", host.Marshal()) {
			t.Fatalf("file of another user: %v", err)
		}
	}

	// A named pipe fails the check, and the read does not wait for a
	// writer.
	fifo := filepath.Join(dir, "fifo")
	mkfifo(t, fifo)
	if _, err := ReadKnownHosts(fifo); !errors.Is(err, errKnownHostsFile) {
		t.Fatalf("named pipe: %v", err)
	}
}

func FuzzBoundedSign(f *testing.F) {
	key := newEd25519(f, 1, "k")
	host := newEd25519(f, 8, "host")
	sid := bytes.Repeat([]byte{3}, 32)
	f.Add(userAuthData(sid, "git", key.pub(), nil), uint32(0))
	f.Add(userAuthData(sid, "git", key.pub(), host.pub()), uint32(0))
	f.Add(userAuthData(sid, "root", key.pub(), nil), uint32(agent.SignatureFlagRsaSha256))
	f.Add(sshsigData("git", "sha512"), uint32(0))
	f.Add(sshsigData("file", "sha256"), uint32(0))
	f.Add([]byte(sshsigMagic), uint32(0))
	f.Add([]byte{}, uint32(0))
	known := ParseKnownHosts([]byte(knownhosts.Line([]string{"github.com"}, host.pub()) + "\n"))
	bind := sessionBind(f, host, sid, false)
	upstream := newKeyring(f, key)
	f.Fuzz(func(t *testing.T, data []byte, flags uint32) {
		fl := agent.SignatureFlags(flags)
		// No bounds: no signature at all.
		var evs events
		b := NewBounded(upstream, BoundedOptions{KnownHosts: known, OnSign: evs.add})
		if _, err := b.SignWithFlags(key.pub(), data, fl); !errors.Is(err, ErrOutOfBounds) {
			t.Fatalf("no bounds: %v", err)
		}
		if ev := evs.last(t); ev.Decision != DecisionDenied || ev.Reason != ReasonOutOfBounds {
			t.Fatalf("event %+v", ev)
		}
		checkClean(t, "namespace", evs.last(t).Namespace, maxNameText)

		// With bounds, an admitted request is a git signature or a login of
		// the bound session to github.com.
		b = NewBounded(upstream, BoundedOptions{Sign: []string{"git"}, Authenticate: []Destination{{User: "git", Host: "github.com"}}, KnownHosts: known})
		if _, err := b.Extension(ExtSessionBind, bind); err == nil {
			t.Fatal("the keyring accepted the bind")
		}
		purpose, ns, ok := b.admit(key.pub(), data, fl)
		if !ok {
			return
		}
		switch purpose {
		case PurposeSSHSig:
			if ns != "git" {
				t.Fatalf("admitted namespace %q", ns)
			}
		case PurposeAuth:
			l, isLogin := parseLogin(data)
			if !isLogin || !bytes.Equal(l.sid, sid) || l.user != "git" || !bytes.Equal(l.key, key.pub().Marshal()) {
				t.Fatalf("admitted login %+v", l)
			}
			if l.hostbound && !bytes.Equal(l.hostKey, host.pub().Marshal()) {
				t.Fatal("admitted a hostbound login with another host key")
			}
		default:
			t.Fatalf("admitted purpose %q", purpose)
		}
	})
}

func FuzzKnownHosts(f *testing.F) {
	host := newEd25519(f, 8, "host").pub()
	tail := strings.TrimPrefix(knownhosts.Line([]string{"x"}, host), "x ")
	f.Add([]byte(knownhosts.Line([]string{"github.com"}, host)), "github.com")
	f.Add([]byte(knownhosts.HashHostname("a.example")+" "+tail), "a.example")
	f.Add([]byte("*.example,!b.example "+tail+"\n@revoked * "+tail), "b.example")
	f.Add([]byte("[github.com]:22 "+tail), "github.com")
	f.Add([]byte("@cert-authority * "+tail), "x")
	f.Add([]byte("|1|AAAA|BBBB "+tail), "x")
	f.Add([]byte{}, "")
	f.Fuzz(func(t *testing.T, data []byte, name string) {
		kh := ParseKnownHosts(data)
		got := kh.Trusts(name, host.Marshal())
		//lint:ignore SA6005 EqualFold also accepts letters that ToLower does not map to one letter, for example "ſ" and "S".
		if got != kh.Trusts(strings.ToUpper(name), host.Marshal()) && strings.ToLower(strings.ToUpper(name)) == strings.ToLower(name) {
			t.Fatal("Trusts depends on the case of the name")
		}
		// A known hosts file that revokes the key trusts it for no host.
		if ParseKnownHosts(append(slices.Clone(data), []byte("\n@revoked * "+tail)...)).Trusts(name, host.Marshal()) {
			t.Fatal("a revoked key is trusted")
		}
	})
}
