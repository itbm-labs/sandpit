//go:build e2e

package e2e

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/agent"

	"github.com/itbm-labs/sandpit/pkg/api"
)

// The tests of SSH agent forwarding (docs/credentials.md). An SSH agent in
// the test process is the agent of the host. The static client
// testdata/sshagent runs in the sandbox and uses SSH_AUTH_SOCK.

const (
	// sshagentGuest is the path of the client in a sandbox.
	sshagentGuest = "/tmp/sshagent"
	// guestSSHSocket is the agent socket of the guest.
	guestSSHSocket = "/run/sandpit-ssh/agent.sock"
	// sshApprovalTimeout is the approval timeout of the test daemon. It
	// is long, so that a slow host has the time to answer.
	sshApprovalTimeout = "90s"
)

// hostAgent is an SSH agent on a Unix socket in the test process. It has
// two keys: the key that the sandboxes select, and another key.
type hostAgent struct {
	sock    string
	keyring agent.Agent
	// The fingerprints and the comments of the keys.
	selectedFP, otherFP string
	// otherLine is the authorized_keys line of the other key.
	otherLine string
}

const (
	selectedComment = "selected@e2e"
	otherComment    = "other@e2e"
)

// newHostAgent starts an agent in a new folder with mode 0700. The daemon
// checks that its user owns the socket and the folder.
func newHostAgent(t *testing.T) *hostAgent {
	t.Helper()
	// A short path, because a Unix socket path must be shorter than 108
	// bytes.
	dir, err := os.MkdirTemp("", "sa")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	ha := &hostAgent{sock: filepath.Join(dir, "agent.sock"), keyring: agent.NewKeyring()}
	for _, comment := range []string{selectedComment, otherComment} {
		_, priv, err := ed25519.GenerateKey(rand.Reader)
		if err != nil {
			t.Fatal(err)
		}
		if err := ha.keyring.Add(agent.AddedKey{PrivateKey: priv, Comment: comment}); err != nil {
			t.Fatal(err)
		}
		signer, err := ssh.NewSignerFromKey(priv)
		if err != nil {
			t.Fatal(err)
		}
		fp := ssh.FingerprintSHA256(signer.PublicKey())
		if comment == selectedComment {
			ha.selectedFP = fp
		} else {
			ha.otherFP = fp
			ha.otherLine = strings.TrimSpace(string(ssh.MarshalAuthorizedKey(signer.PublicKey())))
		}
	}
	ln, err := net.Listen("unix", ha.sock)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				defer c.Close()
				_ = agent.ServeAgent(ha.keyring, c)
			}()
		}
	}()
	return ha
}

// sshSettings are the settings of the test daemon for the agent.
func (ha *hostAgent) sshSettings(timeout string) map[string]any {
	return map[string]any{
		"ssh_agent": map[string]any{"socket": ha.sock},
		"approvals": map[string]any{"timeout": timeout},
	}
}

// copySSHAgent copies the client into the sandbox when it is not there. A
// stop can remove it, because /tmp can be a tmpfs.
func (d *Daemon) copySSHAgent(t testing.TB, sandbox, bin string) {
	t.Helper()
	if r := d.Exec(t, sandbox, "test", "-x", sshagentGuest); r.Code != 0 {
		d.MustRun(t, "cp", bin, sandbox+":"+sshagentGuest)
	}
}

// guestKeys runs "sshagent list" in the sandbox and returns the
// fingerprint and the comment of each key.
func (d *Daemon) guestKeys(t testing.TB, sandbox string) [][2]string {
	t.Helper()
	r := d.Exec(t, sandbox, sshagentGuest, "list")
	if r.Code != 0 {
		t.Fatalf("list the keys in the sandbox: %s", r)
	}
	var out [][2]string
	for _, l := range strings.Split(strings.TrimSpace(r.Stdout), "\n") {
		if l == "" {
			continue
		}
		var k struct{ Fingerprint, Comment string }
		if err := json.Unmarshal([]byte(l), &k); err != nil {
			t.Fatalf("read the key list: %v\n%s", err, r)
		}
		out = append(out, [2]string{k.Fingerprint, k.Comment})
	}
	return out
}

// signResult is the result of "sshagent sign" in a sandbox.
type signResult struct {
	Result
	// PID is the process ID that the client wrote, or 0.
	PID int
	// OK is true when the agent signed and the signature is correct.
	OK bool
}

func parseSign(r Result) signResult {
	s := signResult{Result: r}
	for _, l := range strings.Split(r.Stdout, "\n") {
		var v struct {
			PID int  `json:"pid"`
			OK  bool `json:"ok"`
		}
		if json.Unmarshal([]byte(l), &v) == nil {
			s.PID = max(s.PID, v.PID)
			s.OK = s.OK || v.OK
		}
	}
	return s
}

// signAsync starts "sshagent sign FP" in the sandbox. Read the result from
// the channel.
func (d *Daemon) signAsync(sandbox, fp string) <-chan signResult {
	ch := make(chan signResult, 1)
	go func() { ch <- parseSign(d.run(RunOptions{}, "exec", sandbox, "--", sshagentGuest, "sign", fp)) }()
	return ch
}

// signWait waits for the result of signAsync.
func signWait(t testing.TB, ch <-chan signResult) signResult {
	t.Helper()
	select {
	case s := <-ch:
		return s
	case <-time.After(cliTimeout + 30*time.Second):
		t.Fatalf("the signature in the sandbox did not end")
	}
	return signResult{}
}

// sshApprovals returns the ssh-sign approvals of the sandbox that wait.
func (d *Daemon) sshApprovals(t testing.TB, sandbox string) []api.Approval {
	t.Helper()
	r := d.Run(t, "--format", "json", "approvals")
	if r.Code != 0 {
		t.Fatalf("list the approvals: %s", r)
	}
	var list []api.Approval
	if err := json.Unmarshal([]byte(r.Stdout), &list); err != nil {
		t.Fatalf("read the approvals: %v\n%s", err, r)
	}
	var out []api.Approval
	for _, ap := range list {
		if ap.Sandbox == sandbox && ap.Kind != nil && *ap.Kind == api.ApprovalKindSSHSign && ap.State == api.ApprovalStatePending {
			out = append(out, ap)
		}
	}
	return out
}

// waitSignApproval waits until a signature of the sandbox waits for
// approval, and returns it.
func (d *Daemon) waitSignApproval(t testing.TB, sandbox string) api.Approval {
	t.Helper()
	var found api.Approval
	Poll(t, 60*time.Second, "an ssh-sign approval of "+sandbox, func() error {
		if list := d.sshApprovals(t, sandbox); len(list) > 0 {
			found = list[0]
			return nil
		}
		return errors.New("no signature waits")
	})
	return found
}

// TestSSHAgent checks SSH agent forwarding through the filter agent: only
// the selected key shows in the guest, the guest cannot change the agent,
// and each signature waits for an approval.
func TestSSHAgent(t *testing.T) {
	ha := newHostAgent(t)
	bin := staticProgram(t, "sshagent")
	d := NewDaemon(t, WithSettings(ha.sshSettings(sshApprovalTimeout)))
	events := collectEvents(t, d, "ssh.signature")

	// Doctor shows the agent of the daemon and its keys.
	r := d.Run(t, "--format", "json", "doctor")
	var checks []struct {
		Name, Status, Message string
		Keys                  []struct{ Fingerprint, Comment string }
	}
	if err := json.Unmarshal([]byte(r.Stdout), &checks); err != nil {
		t.Fatalf("read the doctor output: %v\n%s", err, r)
	}
	i := slices.IndexFunc(checks, func(c struct {
		Name, Status, Message string
		Keys                  []struct{ Fingerprint, Comment string }
	}) bool {
		return c.Name == "ssh agent"
	})
	if i < 0 {
		t.Fatalf("doctor has no ssh agent check:\n%s", r)
	}
	if c := checks[i]; c.Status != "ok" || !strings.Contains(c.Message, ha.sock+" from ssh_agent.socket in settings.yaml") || len(c.Keys) != 2 {
		t.Errorf("doctor ssh agent check: %+v", c)
	}

	// With no forwarding, the guest has no SSH_AUTH_SOCK and no socket.
	off := d.CreateShell(t, "")
	if off.SshAgent == nil || off.SshAgent.Enabled == nil || *off.SshAgent.Enabled {
		t.Errorf("a sandbox with no forwarding: ssh_agent = %+v", off.SshAgent)
	}
	if out := d.Sh(t, off.Name, `echo "sock=$SSH_AUTH_SOCK"; if [ -e `+guestSSHSocket+` ]; then echo socket; fi`); out != "sock=\n" {
		t.Errorf("a sandbox with no forwarding has an agent: %q", out)
	}

	// Forwarding of one key, with an approval for each signature.
	sb := d.CreateShell(t, "", "--ssh-agent", "--ssh-key", ha.selectedFP)
	if c := sb.SshAgent; c == nil || c.Enabled == nil || !*c.Enabled || c.Confirm == nil || !*c.Confirm || !slices.Equal(strs(c.Keys), []string{ha.selectedFP}) {
		t.Errorf("ssh_agent = %+v", sb.SshAgent)
	}
	if out := d.Sh(t, sb.Name, `echo "sock=$SSH_AUTH_SOCK"; test -S "$SSH_AUTH_SOCK" && echo socket`); out != "sock="+guestSSHSocket+"\nsocket\n" {
		t.Errorf("the guest socket: %q", out)
	}
	if r := d.MustRun(t, "inspect", sb.Name); !strings.Contains(r.Stdout, "on: "+ha.selectedFP+" (approval for each signature)") {
		t.Errorf("inspect has no SSH agent row:\n%s", r.Stdout)
	}
	d.copySSHAgent(t, sb.Name, bin)

	// Only the selected key shows.
	if keys := d.guestKeys(t, sb.Name); !slices.Equal(keys, [][2]string{{ha.selectedFP, selectedComment}}) {
		t.Errorf("the guest sees the keys %v, want only %s", keys, ha.selectedFP)
	}
	// The guest cannot add, remove or lock keys.
	if r := d.Exec(t, sb.Name, sshagentGuest, "modify"); r.Code != 0 || r.Stdout != "add refused\nremove-all refused\nlock refused\n" {
		t.Errorf("modify the agent: %s", r)
	}
	if keys, err := ha.keyring.List(); err != nil || len(keys) != 2 {
		t.Errorf("the host agent has %d keys (%v), want 2", len(keys), err)
	}
	// A key that is not selected cannot sign, and no approval asks.
	if r := d.Exec(t, sb.Name, sshagentGuest, "sign-key", ha.otherLine); r.Code == 0 || strings.Contains(r.Stdout, `"ok":true`) {
		t.Errorf("a signature with a key that is not selected: %s", r)
	}
	if list := d.sshApprovals(t, sb.Name); len(list) != 0 {
		t.Errorf("a key that is not selected asks for approval: %+v", list)
	}

	// Approve once.
	ch := d.signAsync(sb.Name, ha.selectedFP)
	ap := d.waitSignApproval(t, sb.Name)
	if s := ap.Ssh; s == nil || str(s.KeyFingerprint) != ha.selectedFP || str(s.KeyComment) != selectedComment ||
		str(s.KeyType) != ssh.KeyAlgoED25519 || str(s.Purpose) != "sshsig" || str(s.Namespace) != "git" {
		t.Errorf("the signature request: %+v", ap.Ssh)
	}
	if ap.Host != "" || ap.Port != 0 {
		t.Errorf("an ssh-sign approval has the host %q and the port %d", ap.Host, ap.Port)
	}
	if out := d.MustRun(t, "approvals").Stdout; !strings.Contains(out, "ssh-sign") || !strings.Contains(out, "SSH key "+selectedComment+" for signature in namespace git") {
		t.Errorf("the approvals table does not show the signature:\n%s", out)
	}
	d.MustRun(t, "approve", ap.Id)
	res := signWait(t, ch)
	if res.Code != 0 || !res.OK {
		t.Fatalf("the approved signature: %s", res.Result)
	}
	// The guest agent reads the process of the guest client with
	// SO_PEERCRED. gVisor gives the PID in the PID namespace of the
	// sandbox, so it is the PID that the client sees, and the UID of the
	// client.
	t.Logf("the process of the signature request (SO_PEERCRED in gVisor): %+v; the client PID is %d", procInfo(ap.Process), res.PID)
	if p := ap.Process; p == nil || p.Pid == nil || *p.Pid != res.PID || !strings.Contains(str(p.Command), "sshagent") || str(p.User) == "" {
		t.Errorf("the process of the signature request is %+v, want PID %d of %s", procInfo(ap.Process), res.PID, sshagentGuest)
	}

	// Deny.
	ch = d.signAsync(sb.Name, ha.selectedFP)
	ap = d.waitSignApproval(t, sb.Name)
	d.MustRun(t, "deny", ap.Id)
	if res := signWait(t, ch); res.Code == 0 || res.OK {
		t.Errorf("the denied signature: %s", res.Result)
	}

	// The scope "always" is not valid for a signature. The request still
	// waits. The scope "sandbox" allows the next signatures with no
	// question.
	ch = d.signAsync(sb.Name, ha.selectedFP)
	ap = d.waitSignApproval(t, sb.Name)
	if r := d.Run(t, "approve", ap.Id, "--scope", "always"); r.Code == 0 {
		t.Errorf("approve --scope always for a signature: %s", r)
	}
	d.MustRun(t, "approve", ap.Id, "--scope", "sandbox")
	if res := signWait(t, ch); res.Code != 0 || !res.OK {
		t.Fatalf("the signature with the scope sandbox: %s", res.Result)
	}
	for i := 0; i < 2; i++ {
		r := d.RunWith(t, RunOptions{Timeout: 60 * time.Second}, "exec", sb.Name, "--", sshagentGuest, "sign", ha.selectedFP)
		if res := parseSign(r); res.Code != 0 || !res.OK {
			t.Errorf("signature %d after the scope sandbox: %s", i+1, r)
		}
	}
	if list := d.sshApprovals(t, sb.Name); len(list) != 0 {
		t.Errorf("a signature asks after the scope sandbox: %+v", list)
	}

	// A stop removes the grant. With no answer before the timeout, the
	// signature is denied.
	d.MustRun(t, "stop", sb.Name)
	d.MustRun(t, "start", sb.Name)
	d.copySSHAgent(t, sb.Name, bin)
	d.WriteSettings(t, ha.sshSettings("3s"))
	d.Reload(t)
	start := time.Now()
	ch = d.signAsync(sb.Name, ha.selectedFP)
	d.waitSignApproval(t, sb.Name)
	if res := signWait(t, ch); res.Code == 0 || res.OK {
		t.Errorf("the signature with no answer: %s", res.Result)
	} else if took := time.Since(start); took < 2*time.Second {
		t.Errorf("the signature with no answer ended after %v, before the timeout of 3s", took)
	}
	if list := d.sshApprovals(t, sb.Name); len(list) != 0 {
		t.Errorf("an approval waits after the timeout: %+v", list)
	}

	// With --ssh-confirm=false, the guest signs with no question. A key
	// can also be selected by its comment.
	quiet := d.CreateShell(t, "", "--ssh-agent", "--ssh-key", selectedComment, "--ssh-confirm=false")
	if !slices.ContainsFunc(strs(quiet.Warnings), func(w string) bool { return strings.Contains(w, "asks for no approval") }) {
		t.Errorf("no warning for --ssh-confirm=false: %v", strs(quiet.Warnings))
	}
	d.copySSHAgent(t, quiet.Name, bin)
	if keys := d.guestKeys(t, quiet.Name); !slices.Equal(keys, [][2]string{{ha.selectedFP, selectedComment}}) {
		t.Errorf("the guest sees the keys %v, want only %s", keys, ha.selectedFP)
	}
	r = d.RunWith(t, RunOptions{Timeout: 60 * time.Second}, "exec", quiet.Name, "--", sshagentGuest, "sign", ha.selectedFP)
	if res := parseSign(r); res.Code != 0 || !res.OK {
		t.Errorf("a signature with no confirm: %s", r)
	}
	if list := d.sshApprovals(t, quiet.Name); len(list) != 0 {
		t.Errorf("a sandbox with no confirm asks: %+v", list)
	}

	// Each signature request gives an ssh.signature event with the key
	// and the decision, and with no other data.
	allowed := map[string]bool{"sandbox": true, "fingerprint": true, "comment": true, "purpose": true, "decision": true, "scope": true}
	var decisions []string
	Poll(t, 30*time.Second, "the ssh.signature events", func() error {
		evs, _ := events.events()
		decisions = decisions[:0]
		for _, ev := range evs {
			for k := range ev.Data {
				if !allowed[k] {
					return fmt.Errorf("an ssh.signature event has the key %q: %v", k, ev.Data)
				}
			}
			if ev.Data["sandbox"] == sb.Name && ev.Data["fingerprint"] == ha.selectedFP {
				decisions = append(decisions, fmt.Sprint(ev.Data["decision"]))
			}
		}
		// once, deny, sandbox, 2 grants, timeout.
		if len(decisions) < 6 {
			return fmt.Errorf("%d events of %s: %v", len(decisions), sb.Name, decisions)
		}
		return nil
	})
	if want := []string{"allowed", "denied", "allowed", "allowed", "allowed", "denied"}; !slices.Equal(decisions, want) {
		t.Errorf("the decisions of the events are %v, want %v", decisions, want)
	}
	_, raw := events.events()
	for _, e := range raw {
		if strings.Contains(e, "tree 0000") || strings.Contains(e, "SSHSIG") {
			t.Errorf("an event has the data to sign: %s", e)
		}
	}
}

// procInfo returns the process of an approval as text.
func procInfo(p *api.ProcessInfo) string {
	if p == nil {
		return "no process"
	}
	pid := "-"
	if p.Pid != nil {
		pid = fmt.Sprint(*p.Pid)
	}
	return fmt.Sprintf("pid %s, command %q, user %q", pid, str(p.Command), str(p.User))
}
