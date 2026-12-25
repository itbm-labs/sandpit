package cli

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/itbm-labs/sandpit/pkg/api"
)

func netApproval(id, host string) api.Approval {
	return api.Approval{Id: id, Sandbox: "box", Host: host, Port: 443, CreatedAt: time.Now(), ExpiresAt: time.Now().Add(time.Minute),
		State: api.ApprovalStatePending, Process: &api.ProcessInfo{Command: ptr("curl"), Pid: ptr(12)}}
}

func (h *harness) setApprovals(list ...api.Approval) {
	h.srv.Lock()
	h.srv.Approvals = list
	h.srv.Unlock()
}

func (h *harness) answers() map[string]string {
	h.srv.Lock()
	defer h.srv.Unlock()
	out := map[string]string{}
	for id, a := range h.srv.Answers {
		out[id] = string(a.Decision) + " " + string(*a.Scope)
	}
	return out
}

func TestKeyDecoder(t *testing.T) {
	for _, tc := range []struct {
		in   []string
		want string
	}{
		{[]string{"o", "s", "A", "d"}, "osAd"},
		{[]string{"\x1b[A"}, ""},           // Arrow up.
		{[]string{"\x1b", "[", "A"}, ""},   // The same, one byte at a time.
		{[]string{"\x1bOA", "o"}, "o"},     // Arrow up in application mode.
		{[]string{"\x1b[[A", "o"}, "o"},    // F1 on the Linux console.
		{[]string{"\x1b[1;5A", "d"}, "d"},  // Ctrl and arrow up.
		{[]string{"\x1b[15~", "d"}, "d"},   // F5.
		{[]string{"\x1b", "d", "d"}, "d"},  // Alt+d, or Esc and d.
		{[]string{"\x1b\x1b[A", "o"}, "o"}, // Alt and arrow up.
		{[]string{"\x1b", "\x03"}, "\x03"},
		{[]string{"\x1b[", "\x03", "o"}, "\x03o"},
	} {
		var d keyDecoder
		var got []byte
		for _, s := range tc.in {
			got = append(got, d.add([]byte(s))...)
		}
		if string(got) != tc.want {
			t.Errorf("%q gives %q, want %q", tc.in, got, tc.want)
		}
	}
}

// followKeys starts approvals --follow in a terminal. It returns the
// keyboard and the exit code. guard is the value of keyGuard.
func followKeys(t *testing.T, h *harness, guard time.Duration) (io.Writer, chan int) {
	t.Helper()
	old := keyGuard
	keyGuard = guard
	t.Cleanup(func() { keyGuard = old })
	r, w := io.Pipe()
	t.Cleanup(func() { w.Close() })
	h.stdin = r
	h.term.isTerm = true
	done := make(chan int, 1)
	go func() { done <- h.run("approvals", "--follow") }()
	return w, done
}

func press(t *testing.T, w io.Writer, keys string) {
	t.Helper()
	if _, err := io.WriteString(w, keys); err != nil {
		t.Fatal(err)
	}
}

func TestApprovalsFollowKeys(t *testing.T) {
	h := newHarness(t)
	evil := netApproval("ap-4", "x\x1b[2J.example.com")
	h.setApprovals(netApproval("ap-1", "one.example.com"), netApproval("ap-2", "two.example.com"))
	w, done := followKeys(t, h, 0)
	waitUntil(t, "the first request", func() bool { return strings.Contains(h.out(), "one.example.com") })
	has(t, h.out(), "box wants one.example.com:443 [curl, PID 12]. It waits until", "(1 more after it)",
		"o: allow once   s: allow for the sandbox   A: allow always   d: deny   q: stop\r\n")
	if strings.Contains(h.out(), "two.example.com") {
		t.Errorf("two requests at a time:\n%s", h.out())
	}

	// Keys with no meaning, and the arrow up, do not answer.
	press(t, w, "x")
	press(t, w, "\x1b[A")
	press(t, w, "a")
	waitUntil(t, "the hint about A", func() bool { return strings.Contains(h.errs(), "press A") })
	if n := len(h.answers()); n != 0 {
		t.Fatalf("%d answers", n)
	}
	press(t, w, "s")
	waitUntil(t, "the second request", func() bool { return strings.Contains(h.out(), "two.example.com") })
	has(t, h.out(), "Allowed one.example.com:443 for box (sandbox).")

	// The event of the own answer is not news. A new request waits in the
	// queue.
	resolved := netApproval("ap-1", "one.example.com")
	resolved.State = api.ApprovalStateAllowed
	h.srv.Publish("approval.resolved", "box", eventData(t, resolved))
	h.srv.Lock()
	h.srv.Approvals = append(h.srv.Approvals, netApproval("ap-3", "three.example.com"), evil)
	h.srv.Unlock()
	h.srv.Publish("approval.requested", "box", eventData(t, netApproval("ap-3", "three.example.com")))
	h.srv.Publish("approval.requested", "box", eventData(t, evil))
	// The second request ends with no answer of this command.
	expired := netApproval("ap-2", "two.example.com")
	expired.State = api.ApprovalStateExpired
	h.srv.Publish("approval.resolved", "box", eventData(t, expired))
	waitUntil(t, "the third request", func() bool { return strings.Contains(h.out(), "wants three.example.com") })
	has(t, h.out(), "two.example.com:443 for box got no answer in time, so the daemon denied it.")
	press(t, w, "A")
	waitUntil(t, "the fourth request", func() bool { return strings.Contains(h.out(), `x\x1b[2J.example.com`) })
	press(t, w, "d")
	waitUntil(t, "the deny", func() bool { return strings.Contains(h.out(), "Denied x") })
	press(t, w, "q")
	if code := <-done; code != 0 {
		t.Fatalf("exit %d: %s", code, h.errs())
	}
	if got, want := fmt.Sprint(h.answers()), "map[ap-1:allow sandbox ap-3:allow always ap-4:deny once]"; got != want {
		t.Errorf("answers %s, want %s", got, want)
	}
	if strings.Contains(h.out(), "one.example.com:443 for box is allowed") {
		t.Errorf("the own answer is news:\n%s", h.out())
	}
	if h.term.raw != 1 || h.term.restored != 1 {
		t.Errorf("raw %d, restored %d", h.term.raw, h.term.restored)
	}
	if strings.Contains(strings.ReplaceAll(h.out(), "\r\n", ""), "\n") {
		t.Errorf("a new line with no carriage return: %q", h.out())
	}
}

// Each kind has its own scopes, and Ctrl+C stops.
func TestApprovalsFollowKeysKinds(t *testing.T) {
	h := newHarness(t)
	h.setApprovals(sshApproval("ap-ssh"))
	w, done := followKeys(t, h, 0)
	waitUntil(t, "the request", func() bool { return strings.Contains(h.out(), "o: allow once") })
	has(t, h.out(), "box wants a signature with SSH key me@laptop", "s: allow for the sandbox   d: deny")
	has(t, h.errs(), "Warning: The scope sandbox allows")
	press(t, w, "A")
	waitUntil(t, "the refusal", func() bool { return strings.Contains(h.errs(), "does not apply to a request of the kind ssh-sign") })
	// The request ended a moment ago: the daemon does not know it.
	h.setApprovals()
	press(t, w, "o")
	waitUntil(t, "the end", func() bool { return strings.Contains(h.out(), "The request does not wait now.") })
	press(t, w, "\x03")
	if code := <-done; code != 0 {
		t.Fatalf("exit %d: %s", code, h.errs())
	}
	if n := len(h.answers()); n != 0 {
		t.Errorf("%d answers", n)
	}
}

// A key that comes together with a new request does not answer it.
func TestApprovalsFollowKeysGuard(t *testing.T) {
	h := newHarness(t)
	h.srv.Lock()
	h.srv.Policy.Approvals.Enabled = false
	h.srv.Unlock()
	w, done := followKeys(t, h, time.Hour)
	waitUntil(t, "the start", func() bool { return strings.Contains(h.out(), "Waiting for requests.") })
	has(t, h.out(), "Approvals of connections are off.")
	h.setApprovals(netApproval("ap-1", "one.example.com"))
	h.srv.Publish("approval.requested", "box", eventData(t, netApproval("ap-1", "one.example.com")))
	waitUntil(t, "the request", func() bool { return strings.Contains(h.out(), "one.example.com") })
	press(t, w, "Ad")
	press(t, w, "q")
	if code := <-done; code != 0 {
		t.Fatalf("exit %d: %s", code, h.errs())
	}
	if n := len(h.answers()); n != 0 {
		t.Errorf("%d answers", n)
	}
	has(t, h.errs(), "1 request without an answer")
}

// SIGTERM restores the terminal.
func TestApprovalsFollowKeysSignal(t *testing.T) {
	h := newHarness(t)
	_, done := followKeys(t, h, 0)
	waitUntil(t, "the start", func() bool { return strings.Contains(h.out(), "Waiting for requests.") })
	waitUntil(t, "the signal handler", func() bool { return h.signal(os.Interrupt) })
	if code := <-done; code != 0 || h.term.restored != 1 {
		t.Errorf("exit %d, restored %d", code, h.term.restored)
	}
}

// With --no-input, follow reads no keys, as in a script.
func TestApprovalsFollowNoInput(t *testing.T) {
	h := newHarness(t)
	h.term.isTerm = true
	h.setApprovals(netApproval("ap-1", "one.example.com"))
	done := make(chan int, 1)
	go func() { done <- h.run("approvals", "--follow", "--no-input") }()
	waitUntil(t, "the list", func() bool { return strings.Contains(h.out(), "ap-1") })
	waitUntil(t, "the signal handler", func() bool { return h.signal(os.Interrupt) })
	if code := <-done; code != 0 || h.term.raw != 0 {
		t.Errorf("exit %d, raw %d", code, h.term.raw)
	}
}

func TestApprovalsEmpty(t *testing.T) {
	h := newHarness(t)
	h.srv.Lock()
	h.srv.Policy.Approvals = api.ApprovalSettings{Enabled: false, TimeoutSeconds: 30}
	h.srv.Unlock()
	h.mustRun(0, "approvals")
	has(t, h.out(), "No request waits for an answer.\nApprovals of connections are off.")
	has(t, h.errs(), "sandpit policy approvals on")
	h.mustRun(0, "approvals", "-q")
	if h.out() != "" {
		t.Errorf("-q: %q", h.out())
	}
	h.mustRun(0, "--format", "json", "approvals")
	if strings.TrimSpace(h.out()) != "[]" {
		t.Errorf("json: %q", h.out())
	}
	h.srv.Lock()
	h.srv.Policy.Approvals.Enabled = true
	h.srv.Unlock()
	h.mustRun(0, "approvals")
	if h.out() != "No request waits for an answer.\n" {
		t.Errorf("approvals are on: %q", h.out())
	}
}

func TestAnswerManyApprovals(t *testing.T) {
	h := newHarness(t)
	fill := func() {
		h.srv.Lock()
		h.srv.Answers = map[string]api.ApprovalAnswer{}
		h.srv.Unlock()
		h.setApprovals(netApproval("ap-1", "one.example.com"), netApproval("ap-2", "two.example.com"), sshApproval("ap-3"))
	}
	fill()
	h.mustRun(0, "deny", "ap-1", "ap-3")
	has(t, h.out(), "Denied one.example.com:443 for box.", "Denied the signature with SSH key me@laptop")
	if h.errs() != "" {
		t.Errorf("deny shows a warning: %s", h.errs())
	}

	// One bad ID does not stop the others.
	fill()
	if code := h.run("approve", "ap-1", "nope", "ap-2"); code == 0 {
		t.Error("an unknown ID gives the exit code 0")
	}
	has(t, h.errs(), "Error: nope: ")
	if got, want := fmt.Sprint(h.answers()), "map[ap-1:allow once ap-2:allow once]"; got != want {
		t.Errorf("answers %s, want %s", got, want)
	}

	fill()
	h.mustRun(0, "deny", "--all")
	if len(h.answers()) != 3 {
		t.Errorf("deny --all: %v", h.answers())
	}
	h.mustRun(0, "deny", "--all")
	has(t, h.errs(), "No request waits for an answer.")

	// approve --all asks first.
	fill()
	h.mustRun(125, "approve", "--all")
	has(t, h.errs(), "box wants one.example.com:443", "sandpit approve --all --yes")
	h.term.isTerm = true
	h.stdin = strings.NewReader("n\n")
	h.mustRun(1, "approve", "--all")
	has(t, h.errs(), "Allow 3 requests? [y/N]")
	if len(h.answers()) != 0 {
		t.Errorf("an answer with no yes: %v", h.answers())
	}
	h.stdin = strings.NewReader("y\n")
	h.mustRun(0, "approve", "--all", "--scope", "sandbox")
	if got, want := fmt.Sprint(h.answers()), "map[ap-1:allow sandbox ap-2:allow sandbox ap-3:allow sandbox]"; got != want {
		t.Errorf("answers %s, want %s", got, want)
	}
	fill()
	h.mustRun(0, "--format", "json", "approve", "--all", "--yes")
	var list []api.Approval
	if err := json.Unmarshal([]byte(h.out()), &list); err != nil || len(list) != 3 {
		t.Errorf("json: %v\n%s", err, h.out())
	}
	h.mustRun(0, "--format", "json", "deny", "--all")
	if strings.TrimSpace(h.out()) != "[]" {
		t.Errorf("json of no request: %q", h.out())
	}
	for _, args := range [][]string{{"approve"}, {"deny"}, {"approve", "--all", "ap-1"}, {"approve", "ap-1", "ap-2", "--reject", "volume@1"}, {"approve", "--all", "--reject", "x"}} {
		h.mustRun(125, args...)
	}
}
