package cli

import (
	"encoding/json"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/itbm-labs/sandpit/internal/sshagent"
	"github.com/itbm-labs/sandpit/pkg/api"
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

func kitApproval(id string) api.Approval {
	kind := api.ApprovalKindKit
	return api.Approval{
		Id: id, Kind: &kind, Sandbox: "box", CreatedAt: time.Now(),
		ExpiresAt: time.Now().Add(time.Minute), State: api.ApprovalStatePending,
		Warning: ptr("The kits ask for more permissions than their grant."),
		Kit: &api.KitApproval{
			Identity:    "docker.io/acme/kit@sha256:" + strings.Repeat("ab", 32),
			DisplayName: ptr("Acme"),
			Refs:        &[]string{"docker.io/acme/kit:1"},
			Widenings: []api.KitWidening{
				{Kind: "network.runtime.allow", Type: "com.docker.sandbox/network-policy@2", Detail: ptr("evil.example.net")},
				{Kind: "privileged", Type: "privileged@1", Warning: ptr("privileged gives the sandbox root")},
			},
			Optional: &[]api.KitCapability{{Type: "volume@1", Name: ptr("Cache"), Claimed: true, Optional: ptr(true)}},
		},
	}
}

func TestApprovalsKit(t *testing.T) {
	h := newHarness(t)
	evil := kitApproval("ap-evil")
	evil.Kit.DisplayName = ptr("Acme\x1b]0;x\a")
	evil.Kit.Widenings[0].Detail = ptr("evil.example.net\nroot")
	evil.Kit.RetainedVolumes = &[]api.KitRetainedVolume{
		{Name: "vol-1", Path: "/data\x1b[2J", UsedBytes: ptr(int64(2048))},
		{Name: "vol-2", Path: "/cache"},
	}
	h.srv.Lock()
	h.srv.Approvals = []api.Approval{
		{Id: "ap-net", Sandbox: "box", Host: "api.example.com", Port: 443, ExpiresAt: time.Now().Add(time.Minute), CreatedAt: time.Now(), State: api.ApprovalStatePending},
		kitApproval("ap-kit"),
		evil,
	}
	h.srv.Unlock()

	h.mustRun(0, "approvals")
	out := h.out()
	lines := strings.Split(strings.TrimSpace(out), "\n")
	if len(lines) < 4 || !strings.Contains(lines[2], "kit") || !strings.Contains(lines[2], "Acme") {
		t.Fatalf("table %q", out)
	}
	for _, want := range []string{
		"Kits of ap-kit: docker.io/acme/kit@sha256:abab",
		"  New: network.runtime.allow (network-policy@2): evil.example.net\n",
		"  New: privileged (privileged@1)\n    Warning: privileged gives the sandbox root\n",
		"  Optional: volume@1 (Cache)\n",
		"  To turn one off, answer with: sandpit approve ap-kit --reject TYPE\n",
		`evil.example.net\nroot`,
		"  Kept volume: /data\\x1b[2J (volume vol-1, 2.0 KiB)\n",
		"  Kept volume: /cache (volume vol-2)\n",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("output has no %q:\n%s", want, out)
		}
	}
	if strings.ContainsAny(out, "\x1b\a") {
		t.Errorf("raw control characters: %q", out)
	}

	// The daemon refuses the scope sandbox for kits, and a reject list for
	// a connection.
	if code := h.run("approve", "ap-kit", "--scope", "sandbox"); code == 0 || !strings.Contains(h.errs(), "once or always") {
		t.Errorf("approve --scope sandbox: exit %d, stderr %q", code, h.errs())
	}
	if code := h.run("approve", "ap-net", "--reject", "volume@1"); code == 0 || !strings.Contains(h.errs(), "only a kit approval takes a reject list") {
		t.Errorf("approve a connection with --reject: exit %d, stderr %q", code, h.errs())
	}

	h.mustRun(0, "approve", "ap-kit", "--scope", "always", "--reject", "volume@1")
	if h.out() != "Allowed the kits Acme for box (always).\nTurned off: volume@1.\n" || !strings.Contains(h.errs(), "more permissions") {
		t.Errorf("approve: %q, %q", h.out(), h.errs())
	}
	h.mustRun(0, "deny", "ap-evil")
	if !strings.HasPrefix(h.out(), "Denied the kits Acme") || strings.ContainsAny(h.out(), "\x1b\a") {
		t.Errorf("deny: %q", h.out())
	}
	h.srv.Lock()
	a1, a2 := h.srv.Answers["ap-kit"], h.srv.Answers["ap-evil"]
	h.srv.Unlock()
	if a1.Decision != api.ApprovalAnswerDecisionAllow || *a1.Scope != api.ApprovalAnswerScopeAlways ||
		a1.Reject == nil || strings.Join(*a1.Reject, ",") != "volume@1" ||
		a2.Decision != api.ApprovalAnswerDecisionDeny || a2.Reject != nil {
		t.Errorf("answers %+v %+v", a1, a2)
	}
	if g := h.srv.KitGrants(); len(g) != 1 || g[0].Rejected == nil || strings.Join(*g[0].Rejected, ",") != "volume@1" {
		t.Errorf("grants %+v", g)
	}
}

func TestApprovalKitTarget(t *testing.T) {
	ap := kitApproval("x")
	if got := approvalTarget(ap); got != "Acme" {
		t.Errorf("approvalTarget = %q", got)
	}
	ap.Kit.DisplayName = nil
	if got := approvalTarget(ap); got != ap.Kit.Identity {
		t.Errorf("approvalTarget = %q, want the identity", got)
	}
	ap.Kit = nil
	if got := approvalTarget(ap); got != "unknown kits" {
		t.Errorf("approvalTarget = %q", got)
	}
	// A long identity is cut in the table.
	ap = kitApproval("x")
	ap.Kit.DisplayName = nil
	ap.Kit.Identity = strings.Repeat("docker.io/acme/kit@sha256:"+strings.Repeat("ab", 32)+" + ", 3)
	if row := approvalRow(ap); len([]rune(row[3])) != maxTableURL || !strings.HasSuffix(row[3], "...") {
		t.Errorf("row target %q", row[3])
	}
}

func TestApprovalsFollowKit(t *testing.T) {
	h := newHarness(t)
	done := make(chan int, 1)
	go func() { done <- h.run("approvals", "-f") }()
	waitUntil(t, "the event stream", func() bool { return len(h.srv.RequestsTo("GET", "/v1/approvals")) >= 1 })
	ap := kitApproval("ap-8")
	h.srv.Publish("approval.requested", "box", eventData(t, ap))
	ap.State = api.ApprovalStateAllowed
	h.srv.Publish("approval.resolved", "box", eventData(t, ap))
	waitUntil(t, "the resolved line", func() bool { return strings.Contains(h.out(), "Resolved ap-8:") })
	for _, want := range []string{
		"Request ap-8: box wants to use the kits Acme with more permissions than their grant (expires ",
		"Answer: sandpit approve ap-8\n",
		"  New: network.runtime.allow (network-policy@2): evil.example.net\n",
		"  Optional: volume@1 (Cache)\n",
		"Resolved ap-8: Acme is allowed.",
	} {
		if !strings.Contains(h.out(), want) {
			t.Errorf("follow output has no %q:\n%s", want, h.out())
		}
	}
	if !strings.Contains(h.errs(), "more permissions than their grant") {
		t.Errorf("no warning: %q", h.errs())
	}
	waitUntil(t, "SIGINT", func() bool { return h.signal(os.Interrupt) })
	if code := <-done; code != 0 {
		t.Errorf("approvals -f: exit %d", code)
	}
}
