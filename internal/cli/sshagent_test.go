package cli

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"io/fs"
	"net"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/agent"

	"github.com/itbm-labs/sandpit/internal/sshagent"
	"github.com/itbm-labs/sandpit/pkg/api"
)

const (
	testFP1 = "SHA256:uNiVztksCsDhcc0u9e8BujQXVUpKZIDTMczCvj3tD2s"
	testFP2 = "SHA256:47DEQpj8HBSa+/TImW+5JCeuQeRkm5NMpJWZG3hSuFU"
)

// sshBody returns the ssh_agent part of the last create request, or nil.
func sshBody(t *testing.T, h *harness) any {
	t.Helper()
	var got map[string]any
	h.body("POST", "/v1/sandboxes", &got)
	return got["ssh_agent"]
}

func TestCreateSSHAgentFlags(t *testing.T) {
	h := newHarness(t)
	h.setSecret("anthropic", nil)
	ws := h.workspace("app")
	home := h.env["HOME"]
	if err := os.WriteFile(filepath.Join(home, "id_ed25519.pub"), []byte("ssh-ed25519 AAAA me\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		name string
		args []string
		want any
		warn string
	}{
		{"off", nil, nil, ""},
		{"fingerprint and comment", []string{"--ssh-agent", "--ssh-key", testFP1, "--ssh-key", "me@laptop"},
			map[string]any{"enabled": true, "keys": []any{testFP1, "me@laptop"}, "confirm": true}, ""},
		{"no confirm", []string{"--ssh-agent", "--ssh-key", testFP1, "--ssh-confirm=false"},
			map[string]any{"enabled": true, "keys": []any{testFP1}, "confirm": false}, ""},
		{"explicit confirm", []string{"--ssh-agent", "--ssh-key", testFP1, "--ssh-confirm"},
			map[string]any{"enabled": true, "keys": []any{testFP1}, "confirm": true}, ""},
		{"home path", []string{"--ssh-agent", "--ssh-key", "~/id_ed25519.pub"},
			map[string]any{"enabled": true, "keys": []any{filepath.Join(home, "id_ed25519.pub")}, "confirm": true}, ""},
		{"private key path", []string{"--ssh-agent", "--ssh-key", "~/id_ed25519"},
			map[string]any{"enabled": true, "keys": []any{filepath.Join(home, "id_ed25519")}, "confirm": true}, ""},
		{"relative path", []string{"--ssh-agent", "--ssh-key", "./keys/work.pub"},
			map[string]any{"enabled": true, "keys": []any{filepath.Join(h.wd, "keys", "work.pub")}, "confirm": true},
			"the public key file " + filepath.Join(h.wd, "keys", "work.pub") + " does not exist"},
		{"absolute path", []string{"--ssh-agent", "--ssh-key", "/nonexistent/id_rsa"},
			map[string]any{"enabled": true, "keys": []any{"/nonexistent/id_rsa"}, "confirm": true},
			"the public key file /nonexistent/id_rsa.pub does not exist"},
		{"explicit off", []string{"--ssh-agent=false"}, map[string]any{"enabled": false}, ""},
	} {
		args := append([]string{"create", "claude", ws, "--name", "box-" + strings.ReplaceAll(c.name, " ", "-")}, c.args...)
		h.mustRun(0, args...)
		if got := sshBody(t, h); !reflect.DeepEqual(got, c.want) {
			t.Errorf("%s: ssh_agent = %#v, want %#v", c.name, got, c.want)
		}
		if c.warn == "" && strings.Contains(h.errs(), "Warning") {
			t.Errorf("%s: a warning: %q", c.name, h.errs())
		}
		if c.warn != "" && !strings.Contains(h.errs(), "Warning: "+c.warn) {
			t.Errorf("%s: stderr %q has no warning %q", c.name, h.errs(), c.warn)
		}
	}

	// Usage errors give exit code 125 and send no request.
	before := len(h.srv.RequestsTo("POST", "/v1/sandboxes"))
	for _, c := range []struct {
		args []string
		want string
	}{
		{[]string{"--ssh-key", testFP1}, "--ssh-key needs --ssh-agent"},
		{[]string{"--ssh-agent=false", "--ssh-key", testFP1}, "--ssh-key needs --ssh-agent"},
		{[]string{"--ssh-confirm=false"}, "--ssh-confirm needs --ssh-agent"},
		{[]string{"--ssh-agent"}, "--ssh-agent needs at least one --ssh-key"},
		{[]string{"--ssh-agent", "--ssh-key", " "}, "--ssh-key is empty"},
	} {
		args := append([]string{"create", "claude", ws}, c.args...)
		if code := h.run(args...); code != 125 || !strings.Contains(h.errs(), c.want) {
			t.Errorf("%v: exit %d, stderr %q, want %q", c.args, code, h.errs(), c.want)
		}
	}
	if n := len(h.srv.RequestsTo("POST", "/v1/sandboxes")); n != before {
		t.Errorf("usage errors sent %d create requests", n-before)
	}

	// Run sends the same request.
	h.mustRun(0, "run", "claude", h.workspace("other"), "--detach", "--ssh-agent", "--ssh-key", testFP2)
	if got, want := sshBody(t, h), (map[string]any{"enabled": true, "keys": []any{testFP2}, "confirm": true}); !reflect.DeepEqual(got, want) {
		t.Errorf("run: ssh_agent = %#v", got)
	}
}

// TestRunSSHAgentExisting checks that run tells the user when the SSH agent
// flags have no effect, because the sandbox exists.
func TestRunSSHAgentExisting(t *testing.T) {
	h := newHarness(t)
	ws := h.workspace("app")
	h.srv.AddSandbox(api.Sandbox{Name: "claude-app", Agent: "claude", Workspace: &ws, State: api.SandboxStateRunning})
	h.mustRun(0, "run", "claude", ws, "--detach", "--ssh-agent", "--ssh-key", testFP1)
	if !strings.Contains(h.errs(), "sandbox claude-app exists, so these options have no effect: --ssh-agent.") {
		t.Errorf("no warning about the SSH flags: %q", h.errs())
	}
	// With no -f, so that rm asks before it deletes work of the agent.
	if !strings.Contains(h.errs(), "remove this sandbox first with: sandpit rm claude-app\n") {
		t.Errorf("the hint is not the remove with a question: %q", h.errs())
	}
	if n := len(h.srv.RequestsTo("POST", "/v1/sandboxes")); n != 0 {
		t.Errorf("%d create requests", n)
	}
}

func TestInspectSSHAgent(t *testing.T) {
	h := newHarness(t)
	h.srv.AddSandbox(api.Sandbox{Name: "on", Agent: "claude",
		SshAgent: &api.SSHAgentConfig{Enabled: ptr(true), Keys: &[]string{testFP1, "me\x1b[31m@laptop"}, Confirm: ptr(true)}})
	h.srv.AddSandbox(api.Sandbox{Name: "quiet", Agent: "claude",
		SshAgent: &api.SSHAgentConfig{Enabled: ptr(true), Keys: &[]string{"me@laptop"}, Confirm: ptr(false)}})
	h.srv.AddSandbox(api.Sandbox{Name: "off", Agent: "claude", SshAgent: &api.SSHAgentConfig{Enabled: ptr(false)}})
	h.srv.AddSandbox(api.Sandbox{Name: "old", Agent: "claude"})
	for name, want := range map[string]string{
		"on":    "on: " + testFP1 + `, me\x1b[31m@laptop (approval for each signature)`,
		"quiet": "on: me@laptop (no approval)",
		"off":   "off",
	} {
		h.mustRun(0, "inspect", name)
		if got := inspectRow(h.out(), "SSH agent:"); got != want {
			t.Errorf("inspect %s: SSH agent row %q, want %q:\n%s", name, got, want, h.out())
		}
		if strings.Contains(h.out(), "\x1b") {
			t.Errorf("inspect %s has an escape character: %q", name, h.out())
		}
	}
	h.mustRun(0, "inspect", "old")
	if strings.Contains(h.out(), "SSH agent") {
		t.Errorf("a daemon with no ssh_agent gives a row:\n%s", h.out())
	}
}

// inspectRow returns the value of the inspect row with the label, or "".
func inspectRow(out, label string) string {
	for _, l := range strings.Split(out, "\n") {
		if rest, ok := strings.CutPrefix(l, label); ok {
			return strings.TrimSpace(rest)
		}
	}
	return ""
}

// sshHost sets the SSH agent of the fake doctor host.
func sshHost(t *testing.T, h *harness, probe sshagent.Info, found sshagent.Socket, discoverErr error) {
	t.Helper()
	p := newFakeHost(t).probes(t)
	p.sshProbe = func(context.Context, string) sshagent.Info { return probe }
	p.sshDiscover = func(string) (sshagent.Socket, error) { return found, discoverErr }
	h.probes = p
}

// sshCheck runs doctor with --format json and returns the SSH agent
// check.
func sshCheck(t *testing.T, h *harness) check {
	t.Helper()
	h.mustRun(0, "--format", "json", "doctor")
	var checks []check
	if err := json.Unmarshal([]byte(h.out()), &checks); err != nil {
		t.Fatalf("doctor json: %v\n%s", err, h.out())
	}
	for _, c := range checks {
		if c.Name == "ssh agent" {
			return c
		}
	}
	t.Fatalf("no ssh agent check:\n%s", h.out())
	return check{}
}

func TestDoctorSSHAgent(t *testing.T) {
	notExist := &sshagent.SocketError{Path: "/run/user/1000/ssh-agent.socket", Reason: "does not exist", Err: fs.ErrNotExist}
	otherUser := &sshagent.SocketError{Path: "/run/user/1000/gcr/ssh", Reason: "belongs to another user (uid 1001)"}
	noneFound := sshagent.Info{Error: "found no SSH agent socket; set ssh_agent.socket in settings.yaml"}
	twoKeys := &[]api.SSHKey{
		{Fingerprint: ptr(testFP1), Type: ptr("ssh-ed25519"), Comment: ptr("me@laptop")},
		{Fingerprint: ptr(testFP2), Type: ptr("ssh-rsa"), Comment: ptr("work\x1b]0;x\a")},
	}
	const sock = "/run/user/1000/ssh-agent.socket"

	h := newHarness(t)
	sshHost(t, h, noneFound, sshagent.Socket{}, &sshagent.DiscoverError{})

	// The daemon finds an agent with two keys, the same as the shell.
	h.srv.Lock()
	h.srv.Info.SshAgent = &api.SSHAgentInfo{Available: true, Socket: ptr(sock), Source: ptr(sshagent.SourceSystemd), Keys: twoKeys}
	h.srv.Unlock()
	h.env["SSH_AUTH_SOCK"] = sock
	h.mustRun(0, "doctor")
	for _, want := range []string{
		"ok    ssh agent        " + sock + " from the ssh-agent service of systemd (the same as SSH_AUTH_SOCK), 2 keys\n",
		"Key: " + testFP1 + " me@laptop (ssh-ed25519)\n",
		"Key: " + testFP2 + ` work\x1b]0;x\a (ssh-rsa)` + "\n",
	} {
		if !strings.Contains(h.out(), want) {
			t.Errorf("doctor output has no %q:\n%s", want, h.out())
		}
	}
	if strings.Contains(h.out(), "\x1b") || strings.Contains(h.out(), "\a") {
		t.Errorf("doctor output has a control character: %q", h.out())
	}
	c := sshCheck(t, h)
	if c.Status != checkOK || c.Hint != "" || len(c.Keys) != 2 || c.Keys[0] != (sshKeyInfo{testFP1, "ssh-ed25519", "me@laptop"}) {
		t.Errorf("json check = %+v", c)
	}

	// The shell uses another agent.
	h.env["SSH_AUTH_SOCK"] = "/tmp/ssh-abc/agent.42"
	c = sshCheck(t, h)
	if c.Status != checkWarn || !strings.Contains(c.Hint, "the daemon does not read SSH_AUTH_SOCK") ||
		!strings.Contains(c.Hint, "run: sandpit settings set ssh_agent.socket /tmp/ssh-abc/agent.42") {
		t.Errorf("another agent in the shell: %+v", c)
	}

	// An agent with no keys.
	delete(h.env, "SSH_AUTH_SOCK")
	h.srv.Lock()
	h.srv.Info.SshAgent = &api.SSHAgentInfo{Available: true, Socket: ptr(sock), Source: ptr(sshagent.SourceSettings)}
	h.srv.Unlock()
	c = sshCheck(t, h)
	if c.Status != checkWarn || c.Message != sock+" from ssh_agent.socket in settings.yaml, 0 keys" || !strings.Contains(c.Hint, "ssh-add") {
		t.Errorf("no keys: %+v", c)
	}

	// A socket that passes the checks, but the agent does not answer.
	h.srv.Lock()
	h.srv.Info.SshAgent = &api.SSHAgentInfo{Socket: ptr(sock), Source: ptr(sshagent.SourceSystemd), Error: ptr("the SSH agent does not list its keys: EOF")}
	h.srv.Unlock()
	c = sshCheck(t, h)
	if c.Status != checkWarn || c.Message != "the SSH agent does not list its keys: EOF" || !strings.Contains(c.Hint, "Make sure that the SSH agent runs") {
		t.Errorf("agent does not answer: %+v", c)
	}

	// No socket at all: info, not a failure.
	h.srv.Lock()
	h.srv.Info.SshAgent = &api.SSHAgentInfo{Error: ptr(noneFound.Error)}
	h.srv.Unlock()
	sshHost(t, h, noneFound, sshagent.Socket{}, &sshagent.DiscoverError{Tried: []sshagent.Attempt{{Socket: sshagent.Socket{Path: sock}, Err: notExist}}})
	c = sshCheck(t, h)
	if c.Status != checkInfo || !strings.Contains(c.Message, "found no SSH agent socket") || !strings.HasPrefix(c.Hint, "Start an SSH agent, or give the socket of your agent: sandpit settings set ssh_agent.socket ") {
		t.Errorf("no socket: %+v", c)
	}
	h.env["SSH_AUTH_SOCK"] = "/tmp/ssh-abc/agent.42"
	c = sshCheck(t, h)
	if c.Status != checkInfo || c.Hint != "The daemon does not read SSH_AUTH_SOCK. To forward the agent of this shell, run: sandpit settings set ssh_agent.socket /tmp/ssh-abc/agent.42" {
		t.Errorf("no socket, SSH_AUTH_SOCK set: %+v", c)
	}
	delete(h.env, "SSH_AUTH_SOCK")

	// A socket that exists but fails a check.
	sshHost(t, h, noneFound, sshagent.Socket{}, &sshagent.DiscoverError{Tried: []sshagent.Attempt{
		{Socket: sshagent.Socket{Path: sock}, Err: notExist},
		{Socket: sshagent.Socket{Path: otherUser.Path}, Err: otherUser},
	}})
	c = sshCheck(t, h)
	if c.Status != checkWarn || c.Message != "found no usable SSH agent socket: SSH agent socket /run/user/1000/gcr/ssh belongs to another user (uid 1001)" {
		t.Errorf("socket of another user: %+v", c)
	}

	// The CLI finds a socket, but the daemon does not.
	sshHost(t, h, noneFound, sshagent.Socket{Path: "/run/user/1000/gcr/ssh", Source: sshagent.SourceGCR}, nil)
	c = sshCheck(t, h)
	if c.Status != checkWarn || !strings.Contains(c.Message, "but doctor finds /run/user/1000/gcr/ssh from GNOME Keyring") ||
		!strings.Contains(c.Hint, "Run: sandpit settings set ssh_agent.socket /run/user/1000/gcr/ssh") {
		t.Errorf("different views: %+v", c)
	}

	// ssh_agent.socket names a socket that does not exist.
	if err := os.MkdirAll(h.paths.ConfigDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(h.paths.SettingsFile(), []byte("ssh_agent:\n  socket: /nonexistent/agent.sock\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	h.srv.Lock()
	h.srv.Info.SshAgent = &api.SSHAgentInfo{Error: ptr("SSH agent socket /nonexistent/agent.sock does not exist (ssh_agent.socket in settings.yaml)")}
	h.srv.Unlock()
	h.env["SSH_AUTH_SOCK"] = "/tmp/ssh-abc/agent.42"
	c = sshCheck(t, h)
	if c.Status != checkWarn || !strings.Contains(c.Message, "/nonexistent/agent.sock does not exist") ||
		!strings.HasPrefix(c.Hint, "Correct the setting ssh_agent.socket.") || !strings.Contains(c.Hint, "/tmp/ssh-abc/agent.42") {
		t.Errorf("bad setting: %+v", c)
	}
	// With a setting, a socket that the shell does not use is no warning.
	h.srv.Lock()
	h.srv.Info.SshAgent = &api.SSHAgentInfo{Available: true, Socket: ptr("/nonexistent/agent.sock"), Source: ptr(sshagent.SourceSettings), Keys: twoKeys}
	h.srv.Unlock()
	if c = sshCheck(t, h); c.Status != checkOK {
		t.Errorf("setting and another shell agent: %+v", c)
	}
}

// TestDoctorSSHAgentNoDaemon checks that doctor probes the agent itself
// when the daemon does not run, with the ssh_agent.socket setting. The
// agent is a real agent on a Unix socket.
func TestDoctorSSHAgentNoDaemon(t *testing.T) {
	h := newHarness(t)
	noSocket(t, h)
	p := newFakeHost(t).probes(t)
	p.sshProbe, p.sshDiscover = nil, nil
	h.probes = p

	dir, err := os.MkdirTemp("", "sa")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	sock := filepath.Join(dir, "agent.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	keyring := agent.NewKeyring()
	_, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	if err := keyring.Add(agent.AddedKey{PrivateKey: priv, Comment: "doctor@test"}); err != nil {
		t.Fatal(err)
	}
	signer, err := ssh.NewSignerFromKey(priv)
	if err != nil {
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
	if err := os.MkdirAll(h.paths.ConfigDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(h.paths.SettingsFile(), []byte("ssh_agent:\n  socket: "+sock+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	h.mustRun(0, "doctor")
	fp := ssh.FingerprintSHA256(signer.PublicKey())
	for _, want := range []string{
		"ok    ssh agent        " + sock + " from ssh_agent.socket in settings.yaml, 1 key\n",
		"Key: " + fp + " doctor@test (ssh-ed25519)\n",
	} {
		if !strings.Contains(h.out(), want) {
			t.Errorf("doctor output has no %q:\n%s", want, h.out())
		}
	}

	// A socket that does not exist.
	if err := os.WriteFile(h.paths.SettingsFile(), []byte("ssh_agent:\n  socket: "+sock+".gone\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	h.mustRun(0, "doctor")
	if !strings.Contains(h.out(), "warn  ssh agent        SSH agent socket "+sock+".gone does not exist (ssh_agent.socket in settings.yaml)\n") {
		t.Errorf("doctor output has no warning for the setting:\n%s", h.out())
	}
}

func TestSSHSourceText(t *testing.T) {
	for _, s := range []string{sshagent.SourceSettings, sshagent.SourceSystemd, sshagent.SourceGCR, sshagent.SourceGnomeKeyring,
		sshagent.SourceGPGAgent, sshagent.Source1Password, sshagent.SourceBitwarden, sshagent.SourceLaunchd} {
		if got := sshSourceText(s); got == s || got == "" {
			t.Errorf("source %q has no text: %q", s, got)
		}
	}
	if got := sshSourceText("new\x1b"); got != `new\x1b` {
		t.Errorf("unknown source = %q", got)
	}
}
