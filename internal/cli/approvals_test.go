package cli

import (
	"encoding/json"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/itbm/sandpit/internal/sshagent"
	"github.com/itbm/sandpit/pkg/api"
)

// TestApprovalsFollowJSON checks that approvals --follow --format json
// writes one approval object on each line, for the list and the stream.
func TestApprovalsFollowJSON(t *testing.T) {
	h := newHarness(t)
	exp := time.Now().Add(time.Minute)
	old := api.Approval{Id: "ap-old", Sandbox: "sb1", Host: "old.example.com", Port: 443, ExpiresAt: exp, CreatedAt: time.Now(), State: api.ApprovalStatePending}
	h.srv.Lock()
	h.srv.Approvals = []api.Approval{old}
	h.srv.Unlock()
	done := make(chan int, 1)
	go func() { done <- h.run("--format", "json", "approvals", "--follow") }()
	waitUntil(t, "the pending list", func() bool { return strings.Contains(h.out(), "ap-old") })
	nw := old
	nw.Id, nw.Host = "ap-new", "new.example.com"
	resolved := old
	resolved.State = api.ApprovalStateAllowed
	h.srv.Publish("approval.requested", "sb1", eventData(t, nw))
	h.srv.Publish("approval.resolved", "sb1", eventData(t, resolved))
	waitUntil(t, "two events", func() bool { return strings.Count(h.out(), "\n") >= 3 })
	if !h.signal(os.Interrupt) {
		t.Fatal("approvals -f does not handle SIGINT")
	}
	if code := <-done; code != 0 {
		t.Fatalf("exit %d, stderr %q", code, h.errs())
	}
	var ids, states []string
	for _, l := range strings.Split(strings.TrimSpace(h.out()), "\n") {
		var ap api.Approval
		if err := json.Unmarshal([]byte(l), &ap); err != nil || ap.Id == "" {
			t.Fatalf("line %q is not an approval: %v", l, err)
		}
		ids, states = append(ids, ap.Id), append(states, string(ap.State))
	}
	if strings.Join(ids, " ") != "ap-old ap-new ap-old" || strings.Join(states, " ") != "pending pending allowed" {
		t.Errorf("ids %q, states %q", ids, states)
	}
}

func sshApproval(id string) api.Approval {
	kind := api.ApprovalKindSSHSign
	return api.Approval{
		Id: id, Kind: &kind, Sandbox: "box", Host: "", Port: 0, CreatedAt: time.Now(),
		ExpiresAt: time.Now().Add(31 * time.Second), State: api.ApprovalStatePending,
		Process: &api.ProcessInfo{Command: ptr("git"), Pid: ptr(9)},
		Ssh: &api.SSHSignRequest{
			KeyFingerprint: ptr("SHA256:keyfp"), KeyType: ptr("ssh-ed25519"), KeyComment: ptr("me@laptop"),
			Purpose: ptr("ssh-auth"), User: ptr("git"), ServerHostKey: ptr("SHA256:hostfp"),
		},
		Warning: ptr("The scope sandbox allows each signature with this key until the sandbox stops."),
	}
}

// The purposes that the CLI knows are the values of package sshagent.
func TestSSHPurposesMatchAgent(t *testing.T) {
	if purposeSSHAuth != sshagent.PurposeAuth || purposeSSHSig != sshagent.PurposeSSHSig {
		t.Errorf("purposes %q %q, sshagent %q %q", purposeSSHAuth, purposeSSHSig, sshagent.PurposeAuth, sshagent.PurposeSSHSig)
	}
}

func TestApprovalTarget(t *testing.T) {
	sign := func(s api.SSHSignRequest) api.Approval {
		ap := sshApproval("x")
		ap.Ssh = &s
		return ap
	}
	network := api.ApprovalKindNetwork
	tests := []struct {
		name  string
		ap    api.Approval
		short string
		full  string
	}{
		{"host", api.Approval{Host: "api.example.com", Port: 443}, "api.example.com:443", ""},
		{"explicit network kind", api.Approval{Kind: &network, Host: "api.example.com", Port: 80}, "api.example.com:80", ""},
		{"IPv4 only", api.Approval{Ip: ptr("10.0.0.7"), Port: 22}, "10.0.0.7:22", ""},
		{"IPv6 only", api.Approval{Ip: ptr("2001:db8::1"), Port: 22}, "[2001:db8::1]:22", ""},
		{"IPv6 host", api.Approval{Host: "[2001:db8::2]", Port: 443}, "[2001:db8::2]:443", ""},
		{"no port", api.Approval{Host: "a.example"}, "a.example", ""},
		{"login", sshApproval("x"),
			"SSH key me@laptop for login as git",
			"SSH key me@laptop (SHA256:keyfp) for login as git to the server with host key SHA256:hostfp"},
		{"login with no user", sign(api.SSHSignRequest{KeyFingerprint: ptr("SHA256:k"), Purpose: ptr("ssh-auth")}),
			"SSH key SHA256:k for login", "SSH key SHA256:k for login"},
		{"git signature", sign(api.SSHSignRequest{KeyFingerprint: ptr("SHA256:k"), KeyComment: ptr("work"), Purpose: ptr("sshsig"), Namespace: ptr("git")}),
			"SSH key work for signature in namespace git", "SSH key work (SHA256:k) for signature in namespace git"},
		{"signature with no namespace", sign(api.SSHSignRequest{KeyComment: ptr("work"), Purpose: ptr("sshsig")}),
			"SSH key work for signature", "SSH key work for signature"},
		{"unknown purpose", sign(api.SSHSignRequest{KeyFingerprint: ptr("SHA256:k"), Purpose: ptr("unknown")}),
			"SSH key SHA256:k for an unknown purpose", "SSH key SHA256:k for an unknown purpose"},
		{"no key data", sign(api.SSHSignRequest{}), "an unknown SSH key for an unknown purpose", "an unknown SSH key for an unknown purpose"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := approvalTarget(tt.ap); got != tt.short {
				t.Errorf("approvalTarget = %q, want %q", got, tt.short)
			}
			if tt.full != "" {
				if got := sshSignTarget(tt.ap.Ssh, true); got != tt.full {
					t.Errorf("sshSignTarget = %q, want %q", got, tt.full)
				}
			}
		})
	}
	ap := sshApproval("x")
	ap.Ssh = nil
	if got := approvalTarget(ap); got != "an unknown SSH key for an unknown purpose" {
		t.Errorf("no ssh data: %q", got)
	}
}

func TestApprovalsSSHSign(t *testing.T) {
	h := newHarness(t)
	evil := sshApproval("ap-evil")
	evil.Ssh.KeyComment = ptr("me\x1b]0;x\a")
	evil.Ssh.User = ptr("git\nroot")
	h.srv.Lock()
	h.srv.Approvals = []api.Approval{
		{Id: "ap-net", Sandbox: "box", Host: "api.example.com", Port: 443, ExpiresAt: time.Now().Add(time.Minute), CreatedAt: time.Now(), State: api.ApprovalStatePending},
		sshApproval("ap-ssh"),
		evil,
	}
	h.srv.Unlock()

	h.mustRun(0, "approvals")
	lines := strings.Split(strings.TrimSpace(h.out()), "\n")
	if len(lines) != 4 || !strings.HasPrefix(lines[0], "ID") {
		t.Fatalf("table %q", h.out())
	}
	for _, col := range []string{"KIND", "SANDBOX", "TARGET", "PROCESS", "EXPIRES", "WARNING"} {
		if !strings.Contains(lines[0], col) {
			t.Errorf("header %q has no %s", lines[0], col)
		}
	}
	if strings.Contains(lines[0], "HOST") {
		t.Errorf("header %q", lines[0])
	}
	if !strings.Contains(lines[1], "network") || !strings.Contains(lines[1], "api.example.com:443") {
		t.Errorf("network row %q", lines[1])
	}
	for _, want := range []string{"ssh-sign", "SSH key me@laptop for login as git", "git (9)", "until the sandbox stops"} {
		if !strings.Contains(lines[2], want) {
			t.Errorf("signature row %q has no %q", lines[2], want)
		}
	}
	// The table is short: no fingerprints.
	if strings.Contains(lines[2], "SHA256:") {
		t.Errorf("signature row %q", lines[2])
	}
	if strings.ContainsAny(h.out(), "\x1b\a") || !strings.Contains(lines[3], `git\nroot`) {
		t.Errorf("raw control characters: %q", h.out())
	}

	h.mustRun(0, "approvals", "-q")
	if h.out() != "ap-net\nap-ssh\nap-evil\n" {
		t.Errorf("-q = %q", h.out())
	}
	h.mustRun(0, "--format", "json", "approvals")
	var list []api.Approval
	if err := json.Unmarshal([]byte(h.out()), &list); err != nil {
		t.Fatal(err)
	}
	if len(list) != 3 || list[1].Kind == nil || *list[1].Kind != api.ApprovalKindSSHSign || list[1].Ssh == nil || str(list[1].Ssh.KeyFingerprint) != "SHA256:keyfp" {
		t.Errorf("JSON %s", h.out())
	}

	h.mustRun(0, "approve", "ap-ssh", "--scope", "sandbox")
	if h.out() != "Allowed the signature with SSH key me@laptop (SHA256:keyfp) for box (sandbox).\n" || !strings.Contains(h.errs(), "until the sandbox stops") {
		t.Errorf("approve: %q, %q", h.out(), h.errs())
	}
	h.mustRun(0, "deny", "ap-evil")
	if !strings.HasPrefix(h.out(), "Denied the signature with SSH key me") || strings.ContainsAny(h.out(), "\x1b\a") {
		t.Errorf("deny: %q", h.out())
	}
	h.srv.Lock()
	a1, a2 := h.srv.Answers["ap-ssh"], h.srv.Answers["ap-evil"]
	h.srv.Unlock()
	if a1.Decision != api.ApprovalAnswerDecisionAllow || *a1.Scope != api.ApprovalAnswerScopeSandbox ||
		a2.Decision != api.ApprovalAnswerDecisionDeny || *a2.Scope != api.ApprovalAnswerScopeOnce {
		t.Errorf("answers %+v %+v", a1, a2)
	}
}

func TestApprovalsFollowSSHSign(t *testing.T) {
	h := newHarness(t)
	done := make(chan int, 1)
	go func() { done <- h.run("approvals", "-f") }()
	waitUntil(t, "the event stream", func() bool { return len(h.srv.RequestsTo("GET", "/v1/approvals")) >= 1 })
	ap := sshApproval("ap-7")
	h.srv.Publish("approval.requested", "box", eventData(t, ap))
	ap.State = api.ApprovalStateDenied
	h.srv.Publish("approval.resolved", "box", eventData(t, ap))
	waitUntil(t, "the resolved line", func() bool { return strings.Contains(h.out(), "Resolved ap-7:") })
	want := "Request ap-7: box wants a signature with SSH key me@laptop (SHA256:keyfp) for login as git to the server with host key SHA256:hostfp (expires "
	if !strings.Contains(h.out(), want) || !strings.Contains(h.out(), "Answer: sandpit approve ap-7") {
		t.Errorf("follow output = %q", h.out())
	}
	if !strings.Contains(h.out(), "Resolved ap-7: SSH key me@laptop for login as git is denied.") {
		t.Errorf("follow output = %q", h.out())
	}
	if !strings.Contains(h.errs(), "until the sandbox stops") {
		t.Errorf("no warning: %q", h.errs())
	}
	waitUntil(t, "SIGINT", func() bool { return h.signal(os.Interrupt) })
	if code := <-done; code != 0 {
		t.Errorf("approvals -f: exit %d", code)
	}
}
