package server

import (
	"crypto/ed25519"
	"crypto/rand"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/agent"

	"github.com/itbm-labs/sandpit/internal/sandbox"
	"github.com/itbm-labs/sandpit/pkg/api"
)

func TestCreateSSHAgent(t *testing.T) {
	h := newHarness(t)
	mgr := h.withFakeManager()
	fp := "SHA256:" + strings.Repeat("B", 43)

	// No ssh_agent: forwarding is off.
	h.expect(http.StatusAccepted, "POST", "/v1/sandboxes", map[string]any{"agent": "claude"}, nil)
	if mgr.lastReq.SSHAgent != nil {
		t.Errorf("SSHAgent = %+v, want nil", mgr.lastReq.SSHAgent)
	}
	// On with the default confirm.
	h.expect(http.StatusAccepted, "POST", "/v1/sandboxes", map[string]any{"agent": "claude", "ssh_agent": map[string]any{"enabled": true, "keys": []string{fp, "me@laptop"}}}, nil)
	got := mgr.lastReq.SSHAgent
	if got == nil || !got.Enabled || !slices.Equal(got.Keys, []string{fp, "me@laptop"}) || got.Confirm != nil || !got.Confirms() {
		t.Fatalf("SSHAgent = %+v", got)
	}
	// Confirm off.
	h.expect(http.StatusAccepted, "POST", "/v1/sandboxes", map[string]any{"agent": "claude", "ssh_agent": map[string]any{"enabled": true, "keys": []string{fp}, "confirm": false}}, nil)
	if got := mgr.lastReq.SSHAgent; got == nil || got.Confirms() {
		t.Fatalf("SSHAgent = %+v", got)
	}

	// Settings that are not valid: 400 with a hint, and no create.
	before := mgr.creates
	for _, body := range []map[string]any{
		{"enabled": true},
		{"enabled": true, "keys": []string{}},
		{"keys": []string{fp}},
		{"enabled": true, "keys": []string{"SHA256:short"}},
		{"enabled": true, "keys": []string{"me\x1b[2J"}},
		{"enabled": true, "keys": []string{""}},
		{"enabled": true, "keys": []string{"MD5:aa:bb"}},
		{"enabled": "yes"},
	} {
		e := h.expectError(http.StatusBadRequest, "invalid_argument", "POST", "/v1/sandboxes", map[string]any{"agent": "claude", "ssh_agent": body})
		if _, typeErr := body["enabled"].(string); !typeErr && (e.Hint == nil || *e.Hint == "") {
			t.Errorf("%v: no hint in %+v", body, e)
		}
		if strings.ContainsRune(e.Message, 0x1b) {
			t.Errorf("%v: the message has a control character: %q", body, e.Message)
		}
	}
	if mgr.creates != before {
		t.Errorf("Create was called %d times for settings that are not valid", mgr.creates-before)
	}
}

func TestSandboxSSHAgent(t *testing.T) {
	h := newHarness(t)
	mgr := h.withFakeManager()
	no := false
	mgr.add(&sandbox.Sandbox{ID: "0123456789ab", Name: "fwd", SSHAgent: &sandbox.SSHAgentConfig{Enabled: true, Keys: []string{"me@laptop"}, Confirm: &no}})
	mgr.add(&sandbox.Sandbox{ID: "0123456789ac", Name: "plain"})

	var sb api.Sandbox
	h.expect(http.StatusOK, "GET", "/v1/sandboxes/fwd", nil, &sb)
	a := sb.SshAgent
	if a == nil || a.Enabled == nil || !*a.Enabled || a.Keys == nil || !slices.Equal(*a.Keys, []string{"me@laptop"}) || a.Confirm == nil || *a.Confirm {
		t.Fatalf("ssh_agent %+v", a)
	}
	sb = api.Sandbox{}
	h.expect(http.StatusOK, "GET", "/v1/sandboxes/plain", nil, &sb)
	a = sb.SshAgent
	if a == nil || a.Enabled == nil || *a.Enabled || a.Keys != nil || a.Confirm != nil {
		t.Fatalf("ssh_agent of a sandbox with no forwarding %+v", a)
	}
}

// setSSHSocket writes ssh_agent.socket to the settings file and reloads it.
func (h *harness) setSSHSocket(path string) {
	h.t.Helper()
	if err := os.WriteFile(h.paths.SettingsFile(), []byte("ssh_agent:\n  socket: "+path+"\n"), 0o600); err != nil {
		h.t.Fatal(err)
	}
	if err := h.live.Reload(); err != nil {
		h.t.Fatal(err)
	}
}

// agentSocket listens on a socket in a new folder with a short path.
func agentSocket(t *testing.T) (string, net.Listener) {
	t.Helper()
	dir, err := os.MkdirTemp("", "spssh")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	p := filepath.Join(dir, "agent.sock")
	ln, err := net.Listen("unix", p)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	return p, ln
}

func TestSystemInfoSSHAgent(t *testing.T) {
	h := newHarness(t)
	var info api.SystemInfo

	// No socket.
	missing := filepath.Join(t.TempDir(), "none.sock")
	h.setSSHSocket(missing)
	h.expect(http.StatusOK, "GET", "/v1/system/info", nil, &info)
	if a := info.SshAgent; a == nil || a.Available || a.Error == nil || *a.Error == "" {
		t.Fatalf("ssh_agent %+v", a)
	}

	// An agent with one key.
	p, ln := agentSocket(t)
	keyring := agent.NewKeyring()
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	if err := keyring.Add(agent.AddedKey{PrivateKey: priv, Comment: "me@laptop\x1b[2J"}); err != nil {
		t.Fatal(err)
	}
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				defer c.Close()
				_ = agent.ServeAgent(keyring, c)
			}()
		}
	}()
	h.setSSHSocket(p)
	info = api.SystemInfo{}
	h.expect(http.StatusOK, "GET", "/v1/system/info", nil, &info)
	a := info.SshAgent
	if a == nil || !a.Available || a.Error != nil || a.Socket == nil || *a.Socket != p || a.Source == nil || *a.Source != "settings" {
		t.Fatalf("ssh_agent %+v", a)
	}
	sp, _ := ssh.NewPublicKey(pub)
	if a.Keys == nil || len(*a.Keys) != 1 {
		t.Fatalf("keys %+v", a.Keys)
	}
	k := (*a.Keys)[0]
	if k.Fingerprint == nil || *k.Fingerprint != ssh.FingerprintSHA256(sp) || k.Type == nil || *k.Type != "ssh-ed25519" ||
		k.Comment == nil || strings.ContainsRune(*k.Comment, 0x1b) || !strings.HasPrefix(*k.Comment, "me@laptop") {
		t.Fatalf("key %+v", k)
	}
}

func TestSystemInfoSSHAgentTimeout(t *testing.T) {
	h := newHarness(t)
	// A socket that takes connections and never answers.
	p, ln := agentSocket(t)
	go func() {
		var held []net.Conn
		defer func() {
			for _, c := range held {
				c.Close()
			}
		}()
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			held = append(held, c)
		}
	}()
	h.setSSHSocket(p)
	start := time.Now()
	var info api.SystemInfo
	h.expect(http.StatusOK, "GET", "/v1/system/info", nil, &info)
	if d := time.Since(start); d > sshInfoTimeout+2*time.Second {
		t.Fatalf("the system information took %v", d)
	}
	if a := info.SshAgent; a == nil || a.Available || a.Error == nil || *a.Error == "" {
		t.Fatalf("ssh_agent %+v", a)
	}
}

// TestRealManagerSSHAgent creates sandboxes with a real sandbox.Manager.
func TestRealManagerSSHAgent(t *testing.T) {
	e := newRealEnv(t)
	cfg := map[string]any{"enabled": true, "keys": []string{"me@laptop"}}
	var op api.Operation
	e.expect(http.StatusAccepted, http.MethodPost, "/v1/sandboxes", map[string]any{"agent": "claude", "start": false, "ssh_agent": cfg}, &op)
	op = e.waitOp(op)
	a := op.Sandbox.SshAgent
	if a == nil || a.Enabled == nil || !*a.Enabled || a.Confirm == nil || !*a.Confirm || a.Keys == nil || !slices.Equal(*a.Keys, []string{"me@laptop"}) {
		t.Fatalf("ssh_agent %+v", a)
	}
	// The same settings, or none, use the same sandbox. Other settings
	// are refused, because they are fixed at create.
	for _, body := range []map[string]any{
		{"agent": "claude", "start": false, "ssh_agent": cfg},
		{"agent": "claude", "start": false},
	} {
		var again api.Operation
		e.expect(http.StatusAccepted, http.MethodPost, "/v1/sandboxes", body, &again)
		if again = e.waitOp(again); again.Sandbox == nil || again.Sandbox.Id != op.Sandbox.Id {
			t.Fatalf("operation %+v, want sandbox %s", again, op.Sandbox.Id)
		}
	}
	er := e.expectError(http.StatusConflict, "conflict", http.MethodPost, "/v1/sandboxes",
		map[string]any{"agent": "claude", "ssh_agent": map[string]any{"enabled": true, "keys": []string{"me@desktop"}}})
	if er.Hint == nil || !strings.Contains(*er.Hint, "fixed at create") {
		t.Errorf("hint %v", er.Hint)
	}
	e.expectError(http.StatusBadRequest, "invalid_argument", http.MethodPost, "/v1/sandboxes",
		map[string]any{"agent": "claude", "name": "other", "ssh_agent": map[string]any{"enabled": true}})
}
