package tui

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/itbm-labs/sandpit/pkg/api"
)

// addApprovals adds four approvals to the fake daemon: a network approval
// with a warning, an SSH signature, a browser request and kits.
func (h *harness) addApprovals() {
	now := h.clock.now()
	kind := func(k api.ApprovalKind) *api.ApprovalKind { return &k }
	path := api.PathTypeTransparent
	net := api.Approval{
		Id: "ap-net", Sandbox: "claude-app", Host: "api.example.com", Port: 443, Kind: kind(api.ApprovalKindNetwork),
		PathType: &path, State: api.ApprovalStatePending, CreatedAt: now.Add(-10 * time.Second), ExpiresAt: now.Add(50 * time.Second),
		Process: &api.ProcessInfo{Command: ptr("node\x1b[31m server.js"), Pid: ptr(4242)},
		Warning: ptr("this host is new\u202e for the sandbox"),
	}
	ssh := api.Approval{
		Id: "ap-ssh", Sandbox: "claude-app", Kind: kind(api.ApprovalKindSSHSign), State: api.ApprovalStatePending,
		CreatedAt: now.Add(-8 * time.Second), ExpiresAt: now.Add(2 * time.Minute),
		Ssh: &api.SSHSignRequest{KeyComment: ptr("me@laptop"), KeyFingerprint: ptr("SHA256:abc"), Purpose: ptr("ssh-auth"), User: ptr("git")},
	}
	browser := api.Approval{
		Id: "ap-web", Sandbox: "gemini-docs", Host: "docs.example.org", Kind: kind(api.ApprovalKindBrowser), State: api.ApprovalStatePending,
		CreatedAt: now.Add(-6 * time.Second), ExpiresAt: now.Add(-time.Second),
		Browser: &api.BrowserApproval{Host: "docs.example.org", Path: "/start", Url: "https://docs.example.org/start?x=\x07"},
	}
	optional := []api.KitCapability{{Type: "com.docker.sandbox/network@1", Name: ptr("telemetry")}}
	kit := api.Approval{
		Id: "ap-kit", Sandbox: "codex-tools", Kind: kind(api.ApprovalKindKit), State: api.ApprovalStatePending,
		CreatedAt: now.Add(-4 * time.Second), ExpiresAt: now.Add(5 * time.Minute),
		Kit: &api.KitApproval{
			DisplayName: ptr("Python tools"), Identity: "sha256:1234", Refs: &[]string{"ghcr.io/acme/python-kit:1"},
			Widenings: []api.KitWidening{
				{Kind: "new capability", Type: "com.docker.sandbox/network@1", Detail: ptr("*.pypi.org:443"), Warning: ptr("a wildcard host")},
				{Kind: "new capability", Type: "com.docker.sandbox/privileged@1"},
			},
			Optional: &optional,
		},
	}
	h.srv.Lock()
	h.srv.Approvals = []api.Approval{kit, browser, ssh, net}
	h.srv.Unlock()
}

// answer returns the answer of an approval in the fake daemon.
func (h *harness) answer(id string) (api.ApprovalAnswer, bool) {
	h.srv.Lock()
	defer h.srv.Unlock()
	a, ok := h.srv.Answers[id]
	return a, ok
}

// waitAnswer waits for the answer of an approval, and checks it.
func (h *harness) waitAnswer(id string, decision api.ApprovalAnswerDecision, scope api.ApprovalAnswerScope) {
	h.t.Helper()
	deadline := time.Now().Add(30 * time.Second)
	for {
		if a, ok := h.answer(id); ok {
			if a.Decision != decision || a.Scope == nil || *a.Scope != scope || a.Reject != nil {
				h.t.Fatalf("answer of %s = %+v, want %s %s", id, a, decision, scope)
			}
			return
		}
		if time.Now().After(deadline) {
			h.t.Fatalf("no answer for %s. The screen:\n%s", id, h.frame())
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// approvalsTabOf returns the Approvals tab.
func approvalsTabOf(m *model) *approvalsTab {
	for _, t := range m.tabs {
		if a, ok := t.(*approvalsTab); ok {
			return a
		}
	}
	return nil
}

// TestApprovals checks the Approvals tab: the list, the detail of each
// kind, and the answer of each key with the scope of the API.
func TestApprovals(t *testing.T) {
	h := newHarness(t)
	h.addThree()
	h.addApprovals()
	h.start()
	h.waitReady()
	h.waitText("2 Approvals (4)")
	h.press("2")
	h.waitText("api.example.com:443")
	h.goldenSub("network")
	if strings.ContainsAny(h.frame(), "\x1b\x07\u202e") {
		t.Fatalf("the screen has a control character: %q", h.frame())
	}

	// A on a network approval asks first, and shows the warning.
	h.press("A")
	h.waitText("Allow api.example.com:443 always?")
	h.goldenSub("always")
	h.press("n")
	h.waitFor("the question closes", func(m *model) bool { return m.e.prompt == nil })
	if _, ok := h.answer("ap-net"); ok {
		t.Fatal("n answered the approval")
	}
	h.press("A", "y")
	h.waitAnswer("ap-net", api.ApprovalAnswerDecisionAllow, api.ApprovalAnswerScopeAlways)
	h.waitText("Allowed api.example.com:443 always.")
	h.waitText("2 Approvals (3)")

	// The SSH signature: A is not valid; s allows for the sandbox.
	h.waitFor("the SSH approval is selected", func(m *model) bool {
		ap := approvalsTabOf(m).selected()
		return ap != nil && ap.Id == "ap-ssh"
	})
	h.goldenSub("ssh")
	h.press("A")
	h.waitText("An SSH signature cannot be allowed always.")
	h.press("s")
	h.waitAnswer("ap-ssh", api.ApprovalAnswerDecisionAllow, api.ApprovalAnswerScopeSandbox)
	h.waitText("Allowed SSH key me@laptop for login as git for the sandbox claude-app.")

	// The browser request: A is not valid; d denies once.
	h.waitFor("the browser approval is selected", func(m *model) bool {
		ap := approvalsTabOf(m).selected()
		return ap != nil && ap.Id == "ap-web"
	})
	h.goldenSub("browser")
	h.press("A")
	h.waitText("A browser request cannot be allowed always.")
	h.press("d")
	h.waitAnswer("ap-web", api.ApprovalAnswerDecisionDeny, api.ApprovalAnswerScopeOnce)
	h.waitText("Denied https://docs.example.org/start?x=")

	// The kits: s is not valid; A shows the widenings; enter allows once.
	h.waitFor("the kit approval is selected", func(m *model) bool {
		ap := approvalsTabOf(m).selected()
		return ap != nil && ap.Id == "ap-kit"
	})
	h.goldenSub("kit")
	h.press("s")
	h.waitText("A kit approval has no sandbox scope.")
	h.press("A")
	h.waitText("Allow the kits Python tools always?")
	h.goldenSub("kit-always")
	h.press("n", "enter")
	h.waitAnswer("ap-kit", api.ApprovalAnswerDecisionAllow, api.ApprovalAnswerScopeOnce)
	h.waitText("No approvals wait.")
	h.waitText("[2 Approvals]")
}

// TestApprovalEvents checks that an approval.requested event lists the
// approvals again, and that an answer error shows in the banner.
func TestApprovalEvents(t *testing.T) {
	h := newHarness(t)
	h.start()
	h.waitReady()
	h.press("2")
	h.waitText("No approvals wait.")
	h.addApprovals()
	h.srv.Publish("approval.requested", "claude-app", map[string]any{"id": "ap-net"})
	h.waitText("2 Approvals (4)")
	h.waitText("4 approvals wait.")

	// o allows once. The fake daemon does not know the approval any more:
	// the error shows, and the list is read again.
	h.srv.Lock()
	h.srv.Approvals = h.srv.Approvals[:1]
	h.srv.Unlock()
	h.press("o")
	h.waitText("Cannot answer the approval:")
	h.waitText("[2 Approvals (1)]")
}

// TestApprovalRequest checks the short text of each kind of approval.
func TestApprovalRequest(t *testing.T) {
	kind := func(k api.ApprovalKind) *api.ApprovalKind { return &k }
	tests := []struct {
		ap   api.Approval
		want string
	}{
		{api.Approval{Host: "a.example", Port: 443}, "a.example:443"},
		{api.Approval{Ip: ptr("2001:db8::1"), Port: 22}, "[2001:db8::1]:22"},
		{api.Approval{Host: "a.example"}, "a.example"},
		{api.Approval{Kind: kind(api.ApprovalKindSSHSign)}, "an unknown SSH key"},
		{api.Approval{Kind: kind(api.ApprovalKindSSHSign), Ssh: &api.SSHSignRequest{KeyFingerprint: ptr("SHA256:x"), Purpose: ptr("sshsig"), Namespace: ptr("git")}}, "SSH key SHA256:x for signature in namespace git"},
		{api.Approval{Kind: kind(api.ApprovalKindBrowser), Host: "b.example"}, "https://b.example"},
		{api.Approval{Kind: kind(api.ApprovalKindBrowser)}, "an unknown URL"},
		{api.Approval{Kind: kind(api.ApprovalKindKit), Kit: &api.KitApproval{Identity: "sha256:1"}}, "sha256:1"},
		{api.Approval{Kind: kind(api.ApprovalKindKit)}, "unknown kits"},
		{api.Approval{Host: "x\x1b[2Jy.example", Port: 1}, "x�[2Jy.example:1"},
	}
	for _, tt := range tests {
		got := approvalRequest(tt.ap)
		if tt.want == "x�[2Jy.example:1" {
			if strings.ContainsRune(got, 0x1b) || !strings.HasSuffix(got, "y.example:1") {
				t.Errorf("approvalRequest(%+v) = %q", tt.ap, got)
			}
			continue
		}
		if got != tt.want {
			t.Errorf("approvalRequest(%+v) = %q, want %q", tt.ap, got, tt.want)
		}
	}
}

// TestApprovalLongText checks that the details show the full URL of a
// browser request, that the question before an allow always of kits with
// many permissions fits, and that the details tell when they do not fit.
func TestApprovalLongText(t *testing.T) {
	e := plainEnv(26)
	at := newApprovalsTab(e).(*approvalsTab)
	kind := func(k api.ApprovalKind) *api.ApprovalKind { return &k }
	url := "https://login.example.com." + strings.Repeat("x", 120) + ".evil.example/authorize?" + strings.Repeat("q=1&", 100) + "end=1"
	browser := api.Approval{
		Id: "ap-web", Sandbox: "box", Kind: kind(api.ApprovalKindBrowser), ExpiresAt: time.Now().Add(time.Minute),
		Browser: &api.BrowserApproval{Host: "login.example.com", Url: url},
	}
	at.setList(approvalsMsg{t: at, list: []api.Approval{browser}})
	if got := flat(at.view(testWidth, 26)); !strings.Contains(got, flat(url)) {
		t.Errorf("the details do not show the full URL:\n%s", at.view(testWidth, 26))
	}

	var wd []api.KitWidening
	for i := range 40 {
		wd = append(wd, api.KitWidening{Kind: "new capability", Type: "com.docker.sandbox/network@1", Detail: ptr(fmt.Sprintf("h%d.example.com:443", i))})
	}
	kit := api.Approval{
		Id: "ap-kit", Sandbox: "box", Kind: kind(api.ApprovalKindKit), ExpiresAt: time.Now().Add(time.Minute),
		Kit: &api.KitApproval{Identity: "sha256:1", Widenings: wd},
	}
	p := at.alwaysPrompt(kit)
	if n := len(p.lines); n > maxPromptKitLines+1 {
		t.Errorf("the question has %d lines", n)
	}
	if last := p.lines[len(p.lines)-1]; !strings.HasPrefix(last, "… and 33 more lines.") {
		t.Errorf("the last line of the question is %q", last)
	}
	at.setList(approvalsMsg{t: at, list: []api.Approval{kit}})
	out := at.view(testWidth, 26)
	if !strings.Contains(out, "More details do not fit on the screen.") {
		t.Errorf("the details do not tell that they are cut:\n%s", out)
	}
	if n := len(strings.Split(out, "\n")); n > 26 {
		t.Errorf("the view has %d lines", n)
	}
}

// TestKitLinesRetained checks the kept volumes in the details of a kit
// approval: one clean line for each volume.
func TestKitLinesRetained(t *testing.T) {
	k := &api.KitApproval{Identity: "sha256:1", RetainedVolumes: &[]api.KitRetainedVolume{
		{Name: "vol-1", Path: "/data\x1b[2J\u202e\nx", UsedBytes: ptr(int64(5 << 30))},
		{Name: "vol-2", Path: "/cache"},
	}}
	var kept []string
	for _, l := range kitLines(k) {
		if strings.HasPrefix(l, "Kept volume: ") {
			kept = append(kept, l)
		}
	}
	if len(kept) != 2 || !strings.HasSuffix(kept[0], "(volume vol-1, 5.0 GiB)") || kept[1] != "Kept volume: /cache (volume vol-2)" {
		t.Fatalf("lines %q", kept)
	}
	if strings.ContainsAny(kept[0], "\x1b\u202e\n") {
		t.Errorf("the line has a control character: %q", kept[0])
	}
	if lines := kitLines(&api.KitApproval{Identity: "sha256:1"}); strings.Contains(strings.Join(lines, "\n"), "Kept volume") {
		t.Errorf("lines without kept volumes %q", lines)
	}
}

// TestApprovalsOff checks that the tab tells that the approvals of
// connections are off, and that the key t turns them on after a question.
func TestApprovalsOff(t *testing.T) {
	h := newHarness(t)
	h.start()
	h.waitReady()
	h.press("2")
	h.waitText("Approvals of connections are off.")
	h.waitText("To turn them on, press t.")
	h.goldenSub("off")
	h.press("t")
	h.waitText("Turn on the approvals of connections?")
	h.waitText("waits 30s for your answer")
	h.press("n")
	h.waitFor("the question closes", func(m *model) bool { return m.e.prompt == nil })
	if n := len(h.srv.RequestsTo("PUT", "/v1/policy")); n != 0 {
		t.Fatalf("n made %d changes", n)
	}
	h.press("t", "y")
	h.waitText("Approvals of connections are on.")
	h.waitFor("the new state", func(m *model) bool { return approvalsTabOf(m).state.enabled })
	if f := h.frame(); strings.Contains(f, "are off") || !strings.Contains(f, "t turn approvals off") {
		t.Errorf("the screen after the change:\n%s", f)
	}
	h.srv.Lock()
	got := h.srv.Policy.Approvals
	h.srv.Unlock()
	if !got.Enabled || got.TimeoutSeconds != 30 {
		t.Errorf("the approvals are %+v", got)
	}
	h.press("t")
	h.waitText("Turn off the approvals of connections?")
	h.press("y")
	h.waitText("To turn them on, press t.")
}

// The state of an organisation policy that turns the approvals off.
func TestApprovalStateText(t *testing.T) {
	for _, tc := range []struct {
		s    approvalState
		want string
	}{
		{approvalState{}, ""},
		{approvalState{known: true, enabled: true}, ""},
		{approvalState{known: true}, "Approvals of connections are off."},
		{approvalState{known: true, enabled: true, orgOff: true}, "The organisation policy turns the approvals of connections off."},
	} {
		if got := tc.s.offText(); got != tc.want {
			t.Errorf("%+v: %q, want %q", tc.s, got, tc.want)
		}
	}
	tab := &approvalsTab{e: &env{}}
	tab.setState(approvalState{known: true, orgOff: true})
	if tab.keyMap.toggle.Enabled() {
		t.Error("the key works with an organisation policy that turns the approvals off")
	}
	tab.setState(approvalState{})
	if !tab.state.known {
		t.Error("a read with an error removed the state")
	}
}
