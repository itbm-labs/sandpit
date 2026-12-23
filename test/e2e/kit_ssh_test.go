//go:build e2e

package e2e

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/docker/sandbox-kit-spec/v3/spec"
	"golang.org/x/crypto/ssh"

	"github.com/itbm-labs/sandpit/pkg/api"
	"github.com/itbm-labs/sandpit/pkg/client"
)

// The tests of ssh-agent@1 and git-identity@1. An SSH agent in the test
// process is the agent of the host (newHostAgent). The kit images hold the
// static client testdata/sshagent, so that the hooks can use it too.

const (
	// kitSSHClient is the path of the client in the kit images.
	kitSSHClient = "/usr/local/bin/sshagent"
	// kitSSHServer and kitSSHUser are the server and the user of the
	// authenticate bound of the test kit.
	kitSSHServer = "git.e2e.test"
	kitSSHUser   = "git"
	// The output files of the hooks.
	kitSSHInstallOut = "/var/tmp/kitssh-install.out"
	kitSSHStartupOut = "/var/tmp/kitssh-startup.out"
	// The Git identity of the kit TCK. The name needs quotes in a Git
	// configuration file.
	tckGitName  = `Kit TCK "Author"; $(false)`
	tckGitEmail = "kit-tck-author@example.invalid"
)

// tckGitSource is the Git configuration of the host for git-identity@1.
// Only user.name and user.email can go into a sandbox: each other value
// has "kit-tck-source" in it.
const tckGitSource = "[user]\n\tname = \"Kit TCK \\\"Author\\\"; $(false)\"\n\temail = " + tckGitEmail + "\n" +
	"\tsigningKey = kit-tck-source-signing-key\n[alias]\n\tkit-tck-source = !false\n" +
	"[credential]\n\thelper = kit-tck-source-helper\n[include]\n\tpath = /kit-tck-source-include\n" +
	"[filter \"kit-tck-source\"]\n\tclean = kit-tck-source-filter\n"

// tckGitBlock is the [user] section that the guest writes for the
// identity of tckGitSource.
const tckGitBlock = "[user]\n\tname = \"Kit TCK \\\"Author\\\"; $(false)\"\n\temail = \"" + tckGitEmail + "\"\n"

// newHostKey returns a new Ed25519 server host key and its seed in
// hexadecimal.
func newHostKey(t *testing.T) (ssh.Signer, string) {
	t.Helper()
	seed := make([]byte, ed25519.SeedSize)
	if _, err := rand.Read(seed); err != nil {
		t.Fatal(err)
	}
	s, err := ssh.NewSignerFromKey(ed25519.NewKeyFromSeed(seed))
	if err != nil {
		t.Fatal(err)
	}
	return s, hex.EncodeToString(seed)
}

// kitSSHFiles are the layer files of a kit with the client.
func kitSSHFiles(t *testing.T) []layerFile {
	t.Helper()
	bin, err := os.ReadFile(staticProgram(t, "sshagent"))
	if err != nil {
		t.Fatal(err)
	}
	return []layerFile{
		{name: "usr/local/", mode: 0o755, dir: true},
		{name: "usr/local/bin/", mode: 0o755, dir: true},
		{name: strings.TrimPrefix(kitSSHClient, "/"), mode: 0o755, content: string(bin)},
	}
}

// kitSSHHook returns a hook command that writes the output of script to
// the file out, as the agent user.
func kitSSHHook(script, out string) spec.CommandLine {
	return spec.CommandLine{"/bin/sh", "-c", `out=$1; { ` + script + `; } > "$out" 2>&1`, "sh", out}
}

// guestHas waits until the guest file p has each of the texts.
func guestHas(t *testing.T, d *Daemon, name, p string, texts ...string) string {
	t.Helper()
	var out string
	Poll(t, time.Minute, p+" of "+name, func() error {
		r := d.Exec(t, name, "cat", p)
		out = r.Stdout
		if r.Code != 0 {
			return fmt.Errorf("%s: exit code %d", p, r.Code)
		}
		for _, s := range texts {
			if !strings.Contains(out, s) {
				return fmt.Errorf("%s has no %q:\n%s", p, s, out)
			}
		}
		return nil
	})
	return out
}

// noGitLeak checks that text has none of the other values of
// tckGitSource.
func noGitLeak(t *testing.T, what, text string) {
	t.Helper()
	if strings.Contains(text, "kit-tck-source") || strings.Contains(strings.ToLower(text), "signingkey") {
		t.Errorf("%s has a value of the host Git configuration other than the identity:\n%s", what, text)
	}
}

// kitSelection returns the selection record of the kits of the sandbox
// name as JSON text, and the number of selected and skipped requests.
func kitSelection(ctx context.Context, t *testing.T, d *Daemon, name string) (raw string, selected, skipped int) {
	t.Helper()
	k := sandboxKit(ctx, t, d, name)
	if k.Selection == nil {
		t.Fatalf("the sandbox %s has no selection record", name)
	}
	b, err := json.Marshal(k.Selection)
	if err != nil {
		t.Fatal(err)
	}
	if k.Selection.Selected != nil {
		selected = len(*k.Selection.Selected)
	}
	if k.Selection.Skipped != nil {
		skipped = len(*k.Selection.Skipped)
	}
	return string(b), selected, skipped
}

// TestKitSSH checks ssh-agent@1 and git-identity@1 on a real sandbox:
//
//   - Kit options with host paths need the scope admin.
//   - A bounded runtime grant: the hooks and the workload get the agent in
//     the runtime phase only. The agent signs SSHSIG data only in the
//     namespaces of the bound, and a login only after a session binding
//     to a host key that the known hosts file of the host gives to a
//     server of the bound, for its user. The guest cannot change the
//     agent. Each request gives an ssh.signature event with no data.
//   - The Git identity of the host is in the global Git configuration of
//     the workload user before the hooks, with no other value. A restart
//     and a recreate keep the identity of the create.
//   - An install grant: the install hooks get the agent, and the socket
//     closes before the startup hooks and the workload. A restart gives
//     no socket.
//   - A required request with no agent of the host, or with the Git
//     identity off, stops the create.
func TestKitSSH(t *testing.T) {
	ha := newHostAgent(t)
	d := NewDaemon(t, WithSettings(ha.sshSettings(sshApprovalTimeout)))
	events := collectEvents(t, d, "ssh.signature")
	ctx, cancel := context.WithTimeout(context.Background(), kitTestTimeout)
	defer cancel()

	hostKey, hostSeed := newHostKey(t)
	_, strangerSeed := newHostKey(t)
	dir := t.TempDir()
	known := filepath.Join(dir, "known_hosts")
	if err := os.WriteFile(known, []byte(kitSSHServer+" "+string(ssh.MarshalAuthorizedKey(hostKey.PublicKey()))), 0o600); err != nil {
		t.Fatal(err)
	}
	gitSrc := filepath.Join(dir, "gitconfig")
	if err := os.WriteFile(gitSrc, []byte(tckGitSource), 0o600); err != nil {
		t.Fatal(err)
	}
	files := kitSSHFiles(t)

	// The kit with a bounded runtime grant and the Git identity. The hooks
	// write SSH_AUTH_SOCK and the global Git configuration of the agent
	// user; the startup hook also counts the keys of the agent.
	no := false
	runtimeRef := newRuntimeKit(t, d, e2eKit{caps: []spec.Capability{
		configRequest(t, "ssh-agent@1", false, spec.SSHAgent{
			Phase: spec.SSHAgentPhases{"runtime"}, Unrestricted: &no,
			Sign: []string{"git"}, Authenticate: []string{kitSSHUser + "@" + kitSSHServer},
		}),
		e2eCap(t, "git-identity@1", false),
		lifecycleRequest(t, spec.Lifecycle{
			Install: []spec.InstallHook{{
				Command: kitSSHHook(`echo "sock=$SSH_AUTH_SOCK"; cat "$HOME/.gitconfig"`, kitSSHInstallOut),
				User:    "agent", Env: []string{"SSH_AUTH_SOCK"},
			}},
			Startup: []spec.StartupHook{{
				Command: kitSSHHook(`echo "sock=$SSH_AUTH_SOCK"; echo "keys=$(`+kitSSHClient+` list | grep -c fingerprint)"; cat "$HOME/.gitconfig"`, kitSSHStartupOut),
				User:    "agent", Env: []string{"SSH_AUTH_SOCK"},
			}},
		}),
	}}, files, nil)
	runtimeRefs := []api.KitRefArgs{{Ref: runtimeRef}}

	t.Run("admin", func(t *testing.T) {
		// Each host path in the kit options needs the scope admin.
		ws := NewWorkspace(t)
		tok, err := d.Client().CreateToken(ctx, api.TokenCreate{Name: "e2e-kitssh", Scope: api.TokenScopeRun, Roots: &[]string{ws}})
		if err != nil {
			t.Fatal(err)
		}
		run, err := client.New(hostURL(d.Paths.Socket()), client.WithToken(tok.Value), client.WithUserAgent("sandpit-e2e"))
		if err != nil {
			t.Fatal(err)
		}
		for _, o := range []api.KitOptions{{SshAgentSocket: &ha.sock}, {SshKnownHosts: &known}, {GitIdentityConfig: &gitSrc}} {
			name := UniqueName("kitsshrun")
			_, err := run.CreateSandbox(ctx, api.SandboxCreate{Agent: "shell", Name: &name, Kits: &runtimeRefs, Workspace: &ws, KitOptions: &o})
			if err == nil {
				d.CleanupSandbox(t, name)
			}
			var e *client.Error
			if !client.IsForbidden(err) || !errors.As(err, &e) || e.Reason != client.ReasonInsufficientScope {
				t.Errorf("a create with the kit options %+v and a run token: %v, want 403 insufficient_scope", o, err)
			}
		}
	})

	if _, err := d.Client().PutKitGrant(ctx, api.KitGrantRequest{Kits: runtimeRefs}); err != nil {
		t.Fatalf("PutKitGrant: %v", err)
	}
	name := UniqueName("kitssh")
	opts := &api.KitOptions{SshAgentSocket: &ha.sock, SshKnownHosts: &known, GitIdentityConfig: &gitSrc}
	if err := createContextSandbox(ctx, t, d, name, opts, runtimeRefs...); err != nil {
		t.Fatalf("create a sandbox with ssh-agent@1 and git-identity@1: %v", err)
	}
	d.WaitState(t, name, api.SandboxStateRunning, stateTimeout)
	sign := func(fp string, args ...string) signResult {
		t.Helper()
		return parseSign(d.RunWith(t, RunOptions{Timeout: 60 * time.Second}, append([]string{"exec", name, "--", kitSSHClient, "sign", fp}, args...)...))
	}
	login := func(seed, user string, args ...string) Result {
		t.Helper()
		return d.Exec(t, name, append([]string{kitSSHClient, "login", seed, user, ha.selectedFP}, args...)...)
	}

	t.Run("hooks", func(t *testing.T) {
		// The install hooks run before the runtime phase: no agent. The
		// Git identity is there before the first hook.
		out := guestHas(t, d, name, kitSSHInstallOut, "sock=\n", tckGitBlock)
		noGitLeak(t, "the Git configuration of the install hook", out)
		out = guestHas(t, d, name, kitSSHStartupOut, "sock="+guestSSHSocket+"\n", "keys=2\n", tckGitBlock)
		noGitLeak(t, "the Git configuration of the startup hook", out)
	})

	t.Run("workload", func(t *testing.T) {
		if out := d.Sh(t, name, `echo "sock=$SSH_AUTH_SOCK"; test -S "$SSH_AUTH_SOCK" && echo socket`); out != "sock="+guestSSHSocket+"\nsocket\n" {
			t.Errorf("the agent of the workload: %q", out)
		}
		out := d.Sh(t, name, `cat "$HOME/.gitconfig"`)
		if strings.Count(out, "[user]") != 1 || !strings.Contains(out, tckGitBlock) {
			t.Errorf("the global Git configuration of the workload user:\n%s", out)
		}
		noGitLeak(t, "the global Git configuration", out)
		// The selection has the three requests of the kit, and skips none.
		if raw, selected, skipped := kitSelection(ctx, t, d, name); selected != 3 || skipped != 0 {
			t.Errorf("the selection record: %s", raw)
		}
	})

	t.Run("bounds", func(t *testing.T) {
		// The bounded agent lists the keys of the host agent.
		r := d.Exec(t, name, kitSSHClient, "list")
		if r.Code != 0 || !strings.Contains(r.Stdout, ha.selectedFP) || !strings.Contains(r.Stdout, ha.otherFP) {
			t.Fatalf("list: %s", r)
		}
		// SSHSIG in the namespace of the bound, with no question.
		if s := sign(ha.selectedFP); s.Code != 0 || !s.OK {
			t.Errorf("a signature in the namespace git: %s", s.Result)
		}
		if list := d.sshApprovals(t, name); len(list) != 0 {
			t.Errorf("a signature of the kits asks for approval: %+v", list)
		}
		// Another namespace is out of bounds.
		if s := sign(ha.selectedFP, "file"); s.Code == 0 || s.OK {
			t.Errorf("a signature in the namespace file: %s", s.Result)
		}
		// The guest cannot change the agent.
		if r := d.Exec(t, name, kitSSHClient, "modify"); r.Code != 0 || r.Stdout != "add refused\nremove-all refused\nlock refused\n" {
			t.Errorf("modify the agent: %s", r)
		}
		if keys, err := ha.keyring.List(); err != nil || len(keys) != 2 {
			t.Errorf("the host agent has %d keys (%v), want 2", len(keys), err)
		}
		// A login of the user of the bound to a host key of the known
		// hosts file.
		if r := login(hostSeed, kitSSHUser); r.Code != 0 || !strings.Contains(r.Stdout, `"ok":true`) {
			t.Errorf("a login to %s as %s: %s", kitSSHServer, kitSSHUser, r)
		}
		// Another user, a host key that the known hosts file does not
		// have, and a forwarding binding are out of bounds.
		for _, c := range []struct {
			what string
			r    Result
		}{
			{"another user", login(hostSeed, "root")},
			{"an unknown host key", login(strangerSeed, kitSSHUser)},
			{"a forwarding binding", login(hostSeed, kitSSHUser, "forwarding")},
		} {
			if c.r.Code == 0 || strings.Contains(c.r.Stdout, `"ok":true`) {
				t.Errorf("a login with %s: %s", c.what, c.r)
			}
		}
	})

	t.Run("events", func(t *testing.T) {
		// Each sign request gives an ssh.signature event with the key and
		// the decision, and with no other data.
		allowed := map[string]bool{"sandbox": true, "fingerprint": true, "comment": true, "purpose": true, "decision": true, "scope": true}
		var decisions []string
		Poll(t, 30*time.Second, "the ssh.signature events of "+name, func() error {
			evs, _ := events.events()
			decisions = decisions[:0]
			for _, ev := range evs {
				for k := range ev.Data {
					if !allowed[k] {
						return fmt.Errorf("an ssh.signature event has the key %q: %v", k, ev.Data)
					}
				}
				if ev.Data["sandbox"] == name {
					decisions = append(decisions, fmt.Sprint(ev.Data["decision"]))
				}
			}
			// git, file, login, and three logins out of bounds.
			if len(decisions) < 6 {
				return fmt.Errorf("%d events: %v", len(decisions), decisions)
			}
			return nil
		})
		if want := []string{"allowed", "denied", "allowed", "denied", "denied", "denied"}; !slices.Equal(decisions, want) {
			t.Errorf("the decisions of the events are %v, want %v", decisions, want)
		}
		_, raw := events.events()
		for _, e := range raw {
			if strings.Contains(e, "SSHSIG") || strings.Contains(e, kitSSHServer) || strings.Contains(e, "ssh-connection") {
				t.Errorf("an event has the data to sign: %s", e)
			}
		}
	})

	t.Run("restart", func(t *testing.T) {
		// A new identity on the host does not change the identity of the
		// sandbox: the create pinned it.
		if err := os.WriteFile(gitSrc, []byte("[user]\n\tname = Changed Name\n\temail = changed@example.invalid\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		d.MustRun(t, "stop", name)
		d.MustRun(t, "start", name)
		d.WaitState(t, name, api.SandboxStateRunning, stateTimeout)
		out := d.Sh(t, name, `cat "$HOME/.gitconfig"`)
		if !strings.Contains(out, tckGitBlock) || strings.Contains(out, "Changed Name") {
			t.Errorf("the Git configuration after a restart:\n%s", out)
		}
		if s := sign(ha.selectedFP); s.Code != 0 || !s.OK {
			t.Errorf("a signature after a restart: %s", s.Result)
		}

		// A recreate makes a new root disk. The install hooks run again
		// and see the pinned identity.
		recreate(ctx, t, d, name, api.SandboxRecreate{})
		d.WaitState(t, name, api.SandboxStateRunning, stateTimeout)
		out = guestHas(t, d, name, kitSSHInstallOut, "sock=\n", tckGitBlock)
		if strings.Contains(out, "Changed Name") {
			t.Errorf("the recreate took the new identity of the host:\n%s", out)
		}
		guestHas(t, d, name, kitSSHStartupOut, "sock="+guestSSHSocket+"\n", "keys=2\n")
	})

	t.Run("install only", func(t *testing.T) {
		// An install grant with the agent of the ssh_agent.socket setting.
		// The startup hook tries the socket after the install hooks.
		ref := newRuntimeKit(t, d, e2eKit{version: "1.0.1", caps: []spec.Capability{
			configRequest(t, "ssh-agent@1", false, spec.SSHAgent{Phase: spec.SSHAgentPhases{"install"}}),
			lifecycleRequest(t, spec.Lifecycle{
				Install: []spec.InstallHook{{
					Command: kitSSHHook(`echo "sock=$SSH_AUTH_SOCK"; echo "keys=$(`+kitSSHClient+` list | grep -c fingerprint)"`, kitSSHInstallOut),
					User:    "agent", Env: []string{"SSH_AUTH_SOCK"},
				}},
				Startup: []spec.StartupHook{{
					Command: kitSSHHook(`echo "sock=$SSH_AUTH_SOCK"; SSH_AUTH_SOCK=`+guestSSHSocket+` `+kitSSHClient+` list; echo "exit $?"`, kitSSHStartupOut),
					User:    "agent", Env: []string{"SSH_AUTH_SOCK"},
				}},
			}),
		}}, files, nil)
		refs := []api.KitRefArgs{{Ref: ref}}
		if _, err := d.Client().PutKitGrant(ctx, api.KitGrantRequest{Kits: refs}); err != nil {
			t.Fatalf("PutKitGrant: %v", err)
		}
		inst := UniqueName("kitsshinst")
		if err := createContextSandbox(ctx, t, d, inst, nil, refs...); err != nil {
			t.Fatalf("create a sandbox with an install grant: %v", err)
		}
		d.WaitState(t, inst, api.SandboxStateRunning, stateTimeout)
		guestHas(t, d, inst, kitSSHInstallOut, "sock="+guestSSHSocket+"\n", "keys=2\n")
		out := guestHas(t, d, inst, kitSSHStartupOut, "exit ")
		if !strings.HasPrefix(out, "sock=\n") || !strings.HasSuffix(out, "exit 1\n") || strings.Contains(out, "fingerprint") {
			t.Errorf("the startup hook after an install grant:\n%s", out)
		}
		noSocket := `echo "sock=$SSH_AUTH_SOCK"; if [ -e ` + guestSSHSocket + ` ]; then echo socket; fi`
		if out := d.Sh(t, inst, noSocket); out != "sock=\n" {
			t.Errorf("the workload after an install grant: %q", out)
		}
		// With no git-identity@1, the kits write no Git identity.
		if out := d.Sh(t, inst, `cat "$HOME/.gitconfig" 2>/dev/null || true`); strings.Contains(out, "[user]") {
			t.Errorf("a sandbox with no git-identity@1 has a Git identity:\n%s", out)
		}
		d.MustRun(t, "stop", inst)
		d.MustRun(t, "start", inst)
		d.WaitState(t, inst, api.SandboxStateRunning, stateTimeout)
		if out := d.Sh(t, inst, noSocket); out != "sock=\n" {
			t.Errorf("the workload after a restart: %q", out)
		}
	})

	t.Run("refused", func(t *testing.T) {
		// A required request that the host cannot give stops the create,
		// and the error names the type and no host path.
		missing := filepath.Join(dir, "no-agent.sock")
		err := createContextSandbox(ctx, t, d, UniqueName("kitsshno"), &api.KitOptions{SshAgentSocket: &missing, SshKnownHosts: &known, GitIdentityConfig: &gitSrc}, runtimeRefs...)
		e := wantClientErr(t, err, client.CodeInvalid, client.ReasonKitCapabilityUnsupported)
		if !strings.Contains(e.Message, "ssh-agent@1") || strings.Contains(e.Message, missing) {
			t.Errorf("the error with no agent: %q", e.Message)
		}
		off := "off"
		err = createContextSandbox(ctx, t, d, UniqueName("kitsshoff"), &api.KitOptions{SshAgentSocket: &ha.sock, SshKnownHosts: &known, GitIdentityConfig: &off}, runtimeRefs...)
		e = wantClientErr(t, err, client.CodeInvalid, client.ReasonKitCapabilityUnsupported)
		if !strings.Contains(e.Message, "git-identity@1") {
			t.Errorf("the error with the Git identity off: %q", e.Message)
		}
	})
}
