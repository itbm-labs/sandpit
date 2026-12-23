package sshagent

import (
	"crypto/ed25519"
	"crypto/rand"
	"crypto/rsa"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"sync"
	"testing"

	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/agent"
)

// testKey is a private key in the test keyring.
type testKey struct {
	priv    any
	signer  ssh.Signer
	comment string
}

func (k testKey) pub() ssh.PublicKey { return k.signer.PublicKey() }
func (k testKey) fp() string         { return ssh.FingerprintSHA256(k.pub()) }

// newEd25519 returns an Ed25519 key from a fixed seed, so that fuzz runs are
// repeatable.
func newEd25519(t testing.TB, seed byte, comment string) testKey {
	t.Helper()
	s := make([]byte, ed25519.SeedSize)
	for i := range s {
		s[i] = seed
	}
	priv := ed25519.NewKeyFromSeed(s)
	signer, err := ssh.NewSignerFromKey(priv)
	if err != nil {
		t.Fatal(err)
	}
	return testKey{priv: priv, signer: signer, comment: comment}
}

var (
	rsaOnce sync.Once
	rsaPriv *rsa.PrivateKey
)

func newRSA(t testing.TB, comment string) testKey {
	t.Helper()
	rsaOnce.Do(func() {
		var err error
		rsaPriv, err = rsa.GenerateKey(rand.Reader, 2048)
		if err != nil {
			panic(err)
		}
	})
	signer, err := ssh.NewSignerFromKey(rsaPriv)
	if err != nil {
		t.Fatal(err)
	}
	return testKey{priv: rsaPriv, signer: signer, comment: comment}
}

// newKeyring returns a keyring agent with the keys.
func newKeyring(t testing.TB, keys ...testKey) agent.ExtendedAgent {
	t.Helper()
	kr := agent.NewKeyring().(agent.ExtendedAgent)
	for _, k := range keys {
		if err := kr.Add(agent.AddedKey{PrivateKey: k.priv, Comment: k.comment}); err != nil {
			t.Fatal(err)
		}
	}
	return kr
}

// sockTempDir returns a new temporary folder for Unix sockets. A socket path
// has a limit of 104 bytes on macOS, and t.TempDir gives a long path there.
func sockTempDir(t testing.TB) string {
	t.Helper()
	base := ""
	if runtime.GOOS == "darwin" {
		base = "/tmp"
	}
	d, err := os.MkdirTemp(base, "sshagent-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(d) })
	return d
}

// listenAgent serves a on a new Unix socket in a private folder and returns
// the path of the socket.
func listenAgent(t testing.TB, dir string, a agent.Agent) string {
	t.Helper()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(dir, "agent.sock")
	serveAgentAt(t, p, a)
	return p
}

// serveAgentAt serves a on a new Unix socket at path p.
func serveAgentAt(t testing.TB, p string, a agent.Agent) {
	t.Helper()
	ln, err := net.Listen("unix", p)
	if err != nil {
		t.Fatal(err)
	}
	serveListener(t, ln, a)
}

// serveAgent serves a at a new path that the checks of this system accept
// (listenEndpoint), and returns the path.
func serveAgent(t testing.TB, a agent.Agent) string {
	t.Helper()
	ln, p := listenEndpoint(t)
	serveListener(t, ln, a)
	return p
}

// serveListener serves a on ln until the test ends.
func serveListener(t testing.TB, ln net.Listener, a agent.Agent) {
	t.Helper()
	t.Cleanup(func() { ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				defer c.Close()
				if a != nil {
					agent.ServeAgent(a, c) //nolint:errcheck // The connection ends with an error.
				}
			}()
		}
	}()
}

// recorder wraps an upstream agent and records the calls that reach it.
type recorder struct {
	agent.ExtendedAgent

	mu        sync.Mutex
	calls     []string
	flags     []agent.SignatureFlags
	signed    [][]byte
	extResult []byte
	extErr    error
}

func (r *recorder) record(c string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.calls = append(r.calls, c)
}

func (r *recorder) callList() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]string(nil), r.calls...)
}

func (r *recorder) List() ([]*agent.Key, error) {
	r.record("list")
	return r.ExtendedAgent.List()
}

func (r *recorder) SignWithFlags(key ssh.PublicKey, data []byte, flags agent.SignatureFlags) (*ssh.Signature, error) {
	r.record("sign")
	r.mu.Lock()
	r.flags = append(r.flags, flags)
	r.signed = append(r.signed, key.Marshal())
	r.mu.Unlock()
	return r.ExtendedAgent.SignWithFlags(key, data, flags)
}

func (r *recorder) Extension(name string, contents []byte) ([]byte, error) {
	r.record("extension " + name)
	if r.extResult != nil || r.extErr != nil {
		return r.extResult, r.extErr
	}
	return r.ExtendedAgent.Extension(name, contents)
}

func (r *recorder) Add(k agent.AddedKey) error { r.record("add"); return r.ExtendedAgent.Add(k) }
func (r *recorder) Remove(k ssh.PublicKey) error {
	r.record("remove")
	return r.ExtendedAgent.Remove(k)
}
func (r *recorder) RemoveAll() error      { r.record("remove-all"); return r.ExtendedAgent.RemoveAll() }
func (r *recorder) Lock(p []byte) error   { r.record("lock"); return r.ExtendedAgent.Lock(p) }
func (r *recorder) Unlock(p []byte) error { r.record("unlock"); return r.ExtendedAgent.Unlock(p) }

// guestClient serves f with Serve on one end of a pipe, and returns an agent
// client on the other end, as a guest SSH client would use it.
func guestClient(t testing.TB, f agent.ExtendedAgent) agent.ExtendedAgent {
	t.Helper()
	g, h := net.Pipe()
	done := make(chan error, 1)
	go func() { done <- Serve(h, f) }()
	t.Cleanup(func() {
		g.Close()
		<-done
		h.Close()
	})
	return agent.NewClient(g)
}

// wireString encodes an SSH wire string.
func wireString(s []byte) []byte { return appendString(nil, s) }

// cat joins byte slices.
func cat(parts ...[]byte) []byte {
	var b []byte
	for _, p := range parts {
		b = append(b, p...)
	}
	return b
}
