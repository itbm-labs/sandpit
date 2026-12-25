package approvalui

import (
	"context"
	"errors"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/itbm-labs/sandpit/desktop/internal/notify"
	"github.com/itbm-labs/sandpit/desktop/internal/services"
	"github.com/itbm-labs/sandpit/internal/oauth"
	"github.com/itbm-labs/sandpit/pkg/api"
)

// clock is a fake clock.
type clock struct {
	mu  sync.Mutex
	now time.Time
}

func newClock() *clock { return &clock{now: time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)} }

func (c *clock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *clock) Add(d time.Duration) {
	c.mu.Lock()
	c.now = c.now.Add(d)
	c.mu.Unlock()
}

// fakeClient is a fake daemon client.
type fakeClient struct {
	mu      sync.Mutex
	list    []api.Approval
	listErr error
	// during runs inside ListApprovals, before it returns.
	during  func()
	answers []answer
	answerC chan answer
}

type answer struct {
	id string
	a  api.ApprovalAnswer
}

func (f *fakeClient) ListApprovals(context.Context) ([]api.Approval, error) {
	f.mu.Lock()
	during, list, err := f.during, slices.Clone(f.list), f.listErr
	f.mu.Unlock()
	if during != nil {
		during()
	}
	return list, err
}

func (f *fakeClient) AnswerApproval(_ context.Context, id string, a api.ApprovalAnswer) (*api.Approval, error) {
	f.mu.Lock()
	f.answers = append(f.answers, answer{id, a})
	ch := f.answerC
	f.mu.Unlock()
	if ch != nil {
		ch <- answer{id, a}
	}
	return &api.Approval{Id: id}, nil
}

// fakeWindow counts the calls.
type fakeWindow struct {
	mu          sync.Mutex
	shows, hide int
	grown       []int
}

func (w *fakeWindow) Show() { w.mu.Lock(); w.shows++; w.mu.Unlock() }
func (w *fakeWindow) Hide() { w.mu.Lock(); w.hide++; w.mu.Unlock() }

func (w *fakeWindow) Grow(by int) { w.mu.Lock(); w.grown = append(w.grown, by); w.mu.Unlock() }

func (w *fakeWindow) counts() (int, int) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.shows, w.hide
}

// fakeNotifier records the notifications.
type fakeNotifier struct {
	mu      sync.Mutex
	markup  bool
	sent    []notify.Notification
	removed []string
	action  func(id, action string)
	fail    bool
}

func (n *fakeNotifier) Send(x notify.Notification) error {
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.fail {
		return errors.New("no server")
	}
	n.sent = append(n.sent, x)
	return nil
}

func (n *fakeNotifier) Remove(id string) error {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.removed = append(n.removed, id)
	return nil
}

func (n *fakeNotifier) OnAction(fn func(id, action string)) { n.action = fn }
func (n *fakeNotifier) Markup() bool                        { return n.markup }
func (n *fakeNotifier) Close() error                        { return nil }

func (n *fakeNotifier) sentIDs() []string {
	n.mu.Lock()
	defer n.mu.Unlock()
	var out []string
	for _, x := range n.sent {
		out = append(out, x.ID)
	}
	return out
}

func (n *fakeNotifier) removedIDs() []string {
	n.mu.Lock()
	defer n.mu.Unlock()
	return slices.Clone(n.removed)
}

type rig struct {
	c      *Controller
	client *fakeClient
	win    *fakeWindow
	note   *fakeNotifier
	clock  *clock
	counts []int
	main   int
}

func newRig(t *testing.T) *rig {
	t.Helper()
	r := &rig{client: &fakeClient{}, win: &fakeWindow{}, note: &fakeNotifier{markup: true}, clock: newClock()}
	r.c = New(Options{
		Client:   r.client,
		Window:   r.win,
		Notifier: r.note,
		OnChange: func(n int) { r.counts = append(r.counts, n) },
		ShowMain: func() { r.main++ },
		Tray:     true,
		Now:      r.clock.Now,
	})
	return r
}

func (r *rig) sync() { r.c.sync(context.Background()) }

func ids(q services.ApprovalQueue) []string {
	var out []string
	for _, it := range q.Items {
		out = append(out, it.ID)
	}
	return out
}

func sbox(s string) *string { return &s }

func networkApproval(id string, created time.Time) api.Approval {
	kind := api.ApprovalKindNetwork
	cmd := "curl https://example.com"
	return api.Approval{
		Id:        id,
		Kind:      &kind,
		Sandbox:   "web",
		Host:      "example.com",
		Port:      443,
		State:     api.ApprovalStatePending,
		CreatedAt: created,
		ExpiresAt: created.Add(time.Minute),
		Process:   &api.ProcessInfo{Command: &cmd},
	}
}

// browserApproval returns a browser approval with a URL that is not a
// login URL.
func browserApproval(id string, created time.Time) api.Approval {
	a := networkApproval(id, created)
	kind := api.ApprovalKindBrowser
	a.Kind = &kind
	a.Port = 443
	a.Browser = &api.BrowserApproval{Url: "https://example.com/docs?q=1", Host: "example.com", Path: "/docs"}
	return a
}

func requested(a api.Approval) api.Event {
	data := map[string]any{
		"id": a.Id, "kind": string(*a.Kind), "sandbox": a.Sandbox, "host": a.Host, "port": a.Port,
		"state": string(a.State), "created_at": a.CreatedAt, "expires_at": a.ExpiresAt,
		"process": map[string]any{"command": *a.Process.Command},
	}
	if b := a.Browser; b != nil {
		data["browser"] = map[string]any{"url": b.Url, "host": b.Host, "path": b.Path, "login": b.Login}
	}
	return api.Event{Type: "approval.requested", Sandbox: sbox(a.Sandbox), Data: data}
}

func resolved(id string) api.Event {
	return api.Event{Type: "approval.resolved", Data: map[string]any{"id": id, "state": "allowed"}}
}

func TestQueueOutOfOrder(t *testing.T) {
	r := newRig(t)
	now := r.clock.Now()
	// A resolve for an unknown ID changes nothing, and the request that
	// comes late stays out.
	r.c.HandleEvent(resolved("ap-1"))
	r.c.HandleEvent(requested(networkApproval("ap-1", now)))
	if got := ids(r.c.Snapshot()); len(got) != 0 {
		t.Fatalf("items = %q, want none", got)
	}
	r.c.HandleEvent(requested(networkApproval("ap-2", now)))
	r.c.HandleEvent(requested(networkApproval("ap-3", now)))
	// The same request again does not make a second item.
	r.c.HandleEvent(requested(networkApproval("ap-2", now)))
	if got := ids(r.c.Snapshot()); !slices.Equal(got, []string{"ap-2", "ap-3"}) {
		t.Fatalf("items = %q", got)
	}
	r.c.HandleEvent(resolved("ap-2"))
	if got := ids(r.c.Snapshot()); !slices.Equal(got, []string{"ap-3"}) {
		t.Fatalf("items after resolve = %q", got)
	}
	// Bad data is dropped.
	r.c.HandleEvent(api.Event{Type: "approval.requested", Data: map[string]any{"id": "bad\x00id", "kind": "network"}})
	r.c.HandleEvent(api.Event{Type: "approval.requested", Data: map[string]any{"id": "ap-9", "kind": "unknown"}})
	r.c.HandleEvent(api.Event{Type: "approval.requested", Data: map[string]any{"id": "ap-8", "kind": "network", "state": "denied"}})
	r.c.HandleEvent(api.Event{Type: "approval.requested", Data: map[string]any{"id": strings.Repeat("x", 70<<10)}})
	r.c.HandleEvent(api.Event{Type: "sandbox.state", Data: map[string]any{"id": "ap-7"}})
	if got := ids(r.c.Snapshot()); !slices.Equal(got, []string{"ap-3"}) {
		t.Fatalf("items after bad events = %q", got)
	}
	// An approval past its expiry time goes away.
	r.clock.Add(time.Minute + expiryGrace + time.Second)
	if got := ids(r.c.Snapshot()); len(got) != 0 {
		t.Fatalf("items after expiry = %q", got)
	}
	// The tombstones go away after a time.
	r.clock.Add(tombstoneTTL)
	r.c.Snapshot()
	r.c.HandleEvent(requested(networkApproval("ap-1", r.clock.Now())))
	if got := ids(r.c.Snapshot()); !slices.Equal(got, []string{"ap-1"}) {
		t.Fatalf("items after the tombstone time = %q", got)
	}
}

func TestListMerge(t *testing.T) {
	r := newRig(t)
	now := r.clock.Now()
	r.c.HandleEvent(requested(networkApproval("old", now)))
	r.c.HandleEvent(requested(networkApproval("kept", now)))
	r.client.list = []api.Approval{networkApproval("kept", now), networkApproval("listed", now), networkApproval("gone", now)}
	// Events that come while the list runs win over the list.
	r.client.during = func() {
		r.c.HandleEvent(requested(networkApproval("during", now)))
		r.c.HandleEvent(resolved("gone"))
	}
	r.c.HandleState(true)
	r.sync()
	got := ids(r.c.Snapshot())
	want := []string{"kept", "during", "listed"}
	if !slices.Equal(got, want) {
		t.Fatalf("items = %q, want %q", got, want)
	}
	// A second state call with no change does not list again.
	r.client.during = nil
	r.client.list = nil
	r.c.HandleState(true)
	r.sync()
	if got := ids(r.c.Snapshot()); !slices.Equal(got, want) {
		t.Fatalf("items = %q, want %q", got, want)
	}
	// A new connection lists again: the daemon has no approvals now.
	r.c.HandleState(false)
	r.c.HandleState(true)
	r.sync()
	if got := ids(r.c.Snapshot()); len(got) != 0 {
		t.Fatalf("items after a new connection = %q", got)
	}
	// A list error tries again on the next turn.
	r.client.listErr = errors.New("no daemon")
	r.client.list = []api.Approval{networkApproval("later", now)}
	r.c.HandleState(false)
	r.c.HandleState(true)
	r.sync()
	r.client.listErr = nil
	r.sync()
	if got := ids(r.c.Snapshot()); !slices.Equal(got, []string{"later"}) {
		t.Fatalf("items after a list error = %q", got)
	}
}

func TestWindowShowAndHide(t *testing.T) {
	r := newRig(t)
	now := r.clock.Now()
	r.sync()
	if s, h := r.win.counts(); s != 0 || h != 0 {
		t.Fatalf("window calls with no items: show %d, hide %d", s, h)
	}
	if !r.c.AllowReady() {
		t.Fatal("AllowReady is false before the window shows")
	}
	r.c.HandleEvent(requested(networkApproval("ap-1", now)))
	r.sync()
	if s, _ := r.win.counts(); s != 1 {
		t.Fatalf("shows = %d, want 1", s)
	}
	if r.c.AllowReady() {
		t.Fatal("AllowReady is true just after the window shows")
	}
	if q := r.c.Snapshot(); q.Shown != 1 || !q.Tray || !q.Notifications {
		t.Fatalf("snapshot = %+v", q)
	}
	r.clock.Add(DefaultArmDelay)
	if !r.c.AllowReady() {
		t.Fatal("AllowReady is false after the delay")
	}
	// A second item does not show the window again while it shows.
	r.c.HandleEvent(requested(networkApproval("ap-2", now)))
	r.sync()
	if s, _ := r.win.counts(); s != 1 {
		t.Fatalf("shows = %d, want 1", s)
	}
	// After the user closes the window, a new item shows it again.
	r.c.WindowHidden()
	r.c.HandleEvent(requested(networkApproval("ap-3", now)))
	r.sync()
	if s, _ := r.win.counts(); s != 2 {
		t.Fatalf("shows = %d, want 2", s)
	}
	// A plain alert does not show the window.
	r.c.HandleEvent(api.Event{Type: "alert", Seq: 7, Data: map[string]any{"kind": "disk-limit", "message": "disk full"}})
	r.sync()
	if s, _ := r.win.counts(); s != 2 {
		t.Fatalf("shows after a plain alert = %d, want 2", s)
	}
	// When no item of the window waits, the window hides.
	for _, id := range []string{"ap-1", "ap-2", "ap-3"} {
		r.c.HandleEvent(resolved(id))
	}
	r.sync()
	if _, h := r.win.counts(); h != 1 {
		t.Fatalf("hides = %d, want 1", h)
	}
	r.sync()
	if _, h := r.win.counts(); h != 1 {
		t.Fatalf("hides = %d, want 1", h)
	}
	if ids := ids(r.c.Snapshot()); !slices.Equal(ids, []string{"alert-7"}) {
		t.Fatalf("items = %q", ids)
	}
	// ShowWindow shows nothing when only a plain alert waits.
	if r.c.ShowWindow() {
		t.Fatal("ShowWindow is true with no item of the window")
	}
	if want := []int{0, 1, 2, 3, 0}; !slices.Equal(r.counts, want) {
		t.Fatalf("OnChange counts = %v, want %v", r.counts, want)
	}
}

func TestNotifications(t *testing.T) {
	r := newRig(t)
	now := r.clock.Now()
	a := networkApproval("ap-1", now)
	a.Sandbox = "<b>web</b>"
	a.Host = "evil.example\u202e<img src=x>"
	r.c.HandleEvent(requested(a))
	r.sync()
	if len(r.note.sent) != 1 {
		t.Fatalf("sent = %+v", r.note.sent)
	}
	n := r.note.sent[0]
	if n.ID != "approval-ap-1" || !n.Urgent || len(n.Actions) != 2 ||
		n.Actions[0].ID != notify.ActionAllowOnce || n.Actions[1].ID != notify.ActionDeny {
		t.Fatalf("notification = %+v", n)
	}
	if strings.ContainsAny(n.Body, "<>\u202e") || !strings.Contains(n.Body, "&lt;b&gt;web&lt;/b&gt;") ||
		!strings.Contains(n.Body, ":443") || !strings.Contains(n.Body, "Process: curl") {
		t.Fatalf("body = %q", n.Body)
	}
	// The resolve removes the notification.
	r.c.HandleEvent(resolved("ap-1"))
	r.sync()
	if got := r.note.removedIDs(); !slices.Equal(got, []string{"approval-ap-1"}) {
		t.Fatalf("removed = %q", got)
	}

	// More than three approvals give one summary.
	r.note.sent = nil
	for _, id := range []string{"b1", "b2", "b3", "b4", "b5"} {
		r.c.HandleEvent(requested(networkApproval(id, now)))
	}
	r.sync()
	if got := r.note.sentIDs(); !slices.Equal(got, []string{SummaryID}) {
		t.Fatalf("sent = %q, want only the summary", got)
	}
	if r.note.sent[0].Title != "Sandpit: 5 approvals wait" || len(r.note.sent[0].Actions) != 0 {
		t.Fatalf("summary = %+v", r.note.sent[0])
	}
	// No new summary when nothing changes.
	r.sync()
	r.sync()
	if got := r.note.sentIDs(); len(got) != 1 {
		t.Fatalf("sent = %q, want one summary", got)
	}
	// The summary follows the count, and goes away at zero.
	r.c.HandleEvent(resolved("b1"))
	r.sync()
	if got := r.note.sentIDs(); len(got) != 2 || r.note.sent[1].Title != "Sandpit: 4 approvals wait" {
		t.Fatalf("sent = %+v", r.note.sent)
	}
	for _, id := range []string{"b2", "b3", "b4"} {
		r.c.HandleEvent(resolved(id))
	}
	r.sync()
	if r.note.sent[len(r.note.sent)-1].Title != "Sandpit: 1 approval waits" {
		t.Fatalf("sent = %+v", r.note.sent)
	}
	r.c.HandleEvent(resolved("b5"))
	r.sync()
	if got := r.note.removedIDs(); !slices.Contains(got, SummaryID) {
		t.Fatalf("removed = %q, want the summary", got)
	}

	// A credential-misuse alert gives a notification with no answer.
	r.note.sent = nil
	r.c.HandleEvent(api.Event{Type: "alert", Seq: 3, Sandbox: sbox("web"), Data: map[string]any{
		"kind": "credential-misuse", "message": "blocked",
		"details": map[string]any{"host": "evil.example", "service": "github", "where": "header"},
	}})
	r.sync()
	if len(r.note.sent) != 1 || len(r.note.sent[0].Actions) != 0 ||
		!strings.Contains(r.note.sent[0].Body, "github credential to evil.example") {
		t.Fatalf("sent = %+v", r.note.sent)
	}
	if !r.c.Dismiss("alert-3") || r.c.Dismiss("alert-3") {
		t.Fatal("Dismiss of the alert")
	}
	r.sync()
	if got := r.note.removedIDs(); !slices.Contains(got, "approval-alert-3") {
		t.Fatalf("removed = %q, want the alert", got)
	}
}

func TestNotificationsOffAndErrors(t *testing.T) {
	r := newRig(t)
	on := false
	r.c.o.Notifications = func() bool { return on }
	r.c.HandleEvent(requested(networkApproval("ap-1", r.clock.Now())))
	r.sync()
	if len(r.note.sent) != 0 {
		t.Fatalf("sent with notifications off = %+v", r.note.sent)
	}
	on = true
	r.note.fail = true
	r.c.HandleEvent(requested(networkApproval("ap-2", r.clock.Now())))
	r.sync()
	r.c.HandleEvent(resolved("ap-2"))
	r.sync()
	if got := r.note.removedIDs(); len(got) != 0 {
		t.Fatalf("removed = %q for a notification that the server did not take", got)
	}
}

func TestRateLimit(t *testing.T) {
	r := newRig(t)
	for i := range notifyRate + 2 {
		r.c.HandleEvent(api.Event{Type: "alert", Seq: int64(i + 1), Data: map[string]any{"kind": "x", "message": "m"}})
	}
	r.sync()
	if got := len(r.note.sent); got != notifyRate {
		t.Fatalf("sent %d notifications, want %d", got, notifyRate)
	}
}

func TestNotificationActions(t *testing.T) {
	r := newRig(t)
	r.client.answerC = make(chan answer, 4)
	now := r.clock.Now()
	r.c.HandleEvent(requested(networkApproval("ap-1", now)))
	r.c.HandleEvent(requested(networkApproval("ap-2", now)))
	r.sync()
	// An allow just after the window shows does not answer: it shows the
	// window again.
	shows, _ := r.win.counts()
	r.c.handleAction("approval-ap-1", notify.ActionAllowOnce)
	if s, _ := r.win.counts(); s != shows+1 || len(r.client.answers) != 0 {
		t.Fatalf("allow in the delay: shows %d (was %d), answers %+v", s, shows, r.client.answers)
	}
	r.clock.Add(DefaultArmDelay)
	r.note.action("approval-ap-1", notify.ActionAllowOnce)
	got := <-r.client.answerC
	if got.id != "ap-1" || got.a.Decision != api.ApprovalAnswerDecisionAllow || *got.a.Scope != api.ApprovalAnswerScopeOnce {
		t.Fatalf("answer = %+v", got)
	}
	r.note.action("approval-ap-2", notify.ActionDeny)
	got = <-r.client.answerC
	if got.id != "ap-2" || got.a.Decision != api.ApprovalAnswerDecisionDeny || *got.a.Scope != api.ApprovalAnswerScopeOnce {
		t.Fatalf("answer = %+v", got)
	}
	waitFor(t, func() bool { return len(r.c.Snapshot().Items) == 0 })

	// Other actions and IDs do nothing.
	r.c.HandleEvent(requested(networkApproval("ap-3", now)))
	r.sync()
	r.c.handleAction("approval-ap-3", "allow-always")
	r.c.handleAction("approval-unknown", notify.ActionAllowOnce)
	r.c.handleAction(SummaryID, notify.ActionAllowOnce)
	r.c.handleAction("other", notify.ActionDeny)
	if len(r.client.answers) != 2 {
		t.Fatalf("answers = %+v", r.client.answers)
	}

	// An allow for a browser request does not answer: the user must see
	// the full URL in the window first. A deny answers.
	b := browserApproval("ap-b", now)
	r.c.HandleEvent(requested(b))
	r.sync()
	r.clock.Add(DefaultArmDelay)
	shows, _ = r.win.counts()
	r.c.handleAction("approval-ap-b", notify.ActionAllowOnce)
	if s, _ := r.win.counts(); s != shows+1 || len(r.client.answers) != 2 {
		t.Fatalf("browser allow: shows %d (was %d), answers %+v", s, shows, r.client.answers)
	}
	r.c.handleAction("approval-ap-b", notify.ActionDeny)
	if got := <-r.client.answerC; got.id != "ap-b" || got.a.Decision != api.ApprovalAnswerDecisionDeny {
		t.Fatalf("browser deny = %+v", got)
	}

	// A click on the body shows the window for an item of the window, and
	// the main window for another item.
	shows, _ = r.win.counts()
	r.c.handleAction("approval-ap-3", notify.ActionDefault)
	if s, _ := r.win.counts(); s != shows+1 {
		t.Fatalf("shows = %d, want %d", s, shows+1)
	}
	r.c.HandleEvent(api.Event{Type: "alert", Seq: 4, Data: map[string]any{"kind": "x", "message": "m"}})
	r.c.handleAction("approval-alert-4", notify.ActionDefault)
	r.c.handleAction(SummaryID, notify.ActionDefault)
	if r.main != 2 {
		t.Fatalf("main window shows = %d, want 2", r.main)
	}
}

func waitFor(t *testing.T, ok func() bool) {
	t.Helper()
	deadline := time.Now().Add(30 * time.Second)
	for !ok() {
		if time.Now().After(deadline) {
			t.Fatal("timeout")
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// claudeLogin returns a login URL of the Anthropic provider.
func claudeLogin(t *testing.T) string {
	t.Helper()
	p, ok := oauth.LookupProvider(oauth.ProviderAnthropic)
	if !ok {
		t.Fatal("no anthropic provider")
	}
	u, err := p.AuthorizeURL("http://localhost:45678/callback", "state-value-0123456789",
		oauth.PKCEChallenge("verifier-verifier-verifier-verifier-verifier-0123"))
	if err != nil {
		t.Fatal(err)
	}
	return u
}

func browserEvent(seq int64, raw string) api.Event {
	return api.Event{Type: "oauth.browser", Seq: seq, Sandbox: sbox("dev"), Data: map[string]any{
		"decision": "not-opened", "host": "claude.com", "path": "/cai/oauth/authorize", "login": true, "url": raw,
	}}
}

func TestLoginPrompts(t *testing.T) {
	r := newRig(t)
	good := claudeLogin(t)
	r.c.HandleEvent(browserEvent(1, good))
	for i, bad := range []string{
		"http://claude.com/cai/oauth/authorize",
		"https://user@claude.com/cai/oauth/authorize",
		"https://example.com/oauth/authorize",
		strings.Replace(good, "client_id=", "client_id=x", 1),
		good + "#x",
	} {
		r.c.HandleEvent(browserEvent(int64(10+i), bad))
	}
	// Other decisions and URLs that are not login URLs give no prompt.
	r.c.HandleEvent(api.Event{Type: "oauth.browser", Seq: 20, Sandbox: sbox("dev"), Data: map[string]any{
		"decision": "opened", "login": true, "url": good,
	}})
	r.c.HandleEvent(api.Event{Type: "oauth.browser", Seq: 21, Sandbox: sbox("dev"), Data: map[string]any{
		"decision": "not-opened", "login": false, "url": good,
	}})
	q := r.c.Snapshot()
	if got := ids(q); !slices.Equal(got, []string{"login-1"}) {
		t.Fatalf("items = %q", got)
	}
	it := q.Items[0]
	if it.Kind != services.ItemLogin || !it.Window || it.Login == nil || it.Login.Host != "claude.com" ||
		it.Sandbox != "dev" || it.Approval != nil {
		t.Fatalf("item = %+v", it)
	}
	u, ok := r.c.LoginURL("login-1")
	if !ok || u != good {
		t.Fatalf("LoginURL = %q, %v", u, ok)
	}
	if _, ok := r.c.LoginURL("alert-1"); ok {
		t.Fatal("LoginURL of an unknown item")
	}
	// The end of the login removes the prompt.
	r.c.HandleEvent(api.Event{Type: "oauth.login", Sandbox: sbox("other"), Data: map[string]any{"origin": "sandbox", "state": "succeeded"}})
	r.c.HandleEvent(api.Event{Type: "oauth.login", Sandbox: sbox("dev"), Data: map[string]any{"origin": "sandbox", "state": "waiting"}})
	if len(r.c.Snapshot().Items) != 1 {
		t.Fatal("the prompt went away too early")
	}
	r.c.HandleEvent(api.Event{Type: "oauth.login", Sandbox: sbox("dev"), Data: map[string]any{"origin": "sandbox", "state": "succeeded"}})
	if len(r.c.Snapshot().Items) != 0 {
		t.Fatal("the prompt stays after the login")
	}
	// A prompt goes away after LoginTTL.
	r.c.HandleEvent(browserEvent(2, good))
	r.clock.Add(LoginTTL + time.Second)
	if _, ok := r.c.LoginURL("login-2"); ok {
		t.Fatal("the prompt stays after LoginTTL")
	}
	// The queue keeps at most MaxLogins prompts.
	for i := range MaxLogins + 3 {
		r.c.HandleEvent(browserEvent(int64(100+i), good))
	}
	q = r.c.Snapshot()
	if len(q.Items) != MaxLogins || q.Items[0].ID != "login-103" {
		t.Fatalf("%d items, first %q", len(q.Items), q.Items[0].ID)
	}
}

func TestAlerts(t *testing.T) {
	r := newRig(t)
	r.c.HandleEvent(api.Event{Type: "alert", Seq: 1, Data: map[string]any{
		"kind": "credential-misuse", "message": "blocked\x1b[31m",
		"details": map[string]any{"sandbox": "web\u202e", "host": "evil.example", "service": "github", "where": "query"},
	}})
	r.c.HandleEvent(api.Event{Type: "alert", Seq: 1, Data: map[string]any{"kind": "credential-misuse"}})
	r.c.HandleEvent(api.Event{Type: "alert", Seq: 2, Data: map[string]any{"message": "no kind"}})
	q := r.c.Snapshot()
	if len(q.Items) != 1 {
		t.Fatalf("items = %+v", q.Items)
	}
	it := q.Items[0]
	if it.Kind != services.ItemCredentialMisuse || !it.Window || it.Alert.Service != "github" ||
		strings.ContainsAny(it.Sandbox+it.Alert.Message, "\u202e\x1b") {
		t.Fatalf("item = %+v %+v", it, it.Alert)
	}
	if _, ok := r.c.ApprovalKind("alert-1"); ok {
		t.Fatal("ApprovalKind of an alert")
	}
	// The ID of an event with a time holds the time. The same event again
	// (a replay after a reconnect) gives no new item, but an event of a
	// daemon that restarted and counts from 1 again does.
	at := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	for _, ev := range []api.Event{
		{Type: "alert", Seq: 1, Time: at, Data: map[string]any{"kind": "credential-misuse", "message": "a"}},
		{Type: "alert", Seq: 1, Time: at, Data: map[string]any{"kind": "credential-misuse", "message": "a"}},
		{Type: "alert", Seq: 1, Time: at.Add(time.Hour), Data: map[string]any{"kind": "credential-misuse", "message": "b"}},
	} {
		r.c.HandleEvent(ev)
	}
	want := []string{"alert-1", "alert-1-" + strconv.FormatInt(at.UnixMilli(), 10), "alert-1-" + strconv.FormatInt(at.Add(time.Hour).UnixMilli(), 10)}
	if got := ids(r.c.Snapshot()); !slices.Equal(got, want) {
		t.Fatalf("items = %q, want %q", got, want)
	}
	r.c.Dismiss(want[1])
	r.c.Dismiss(want[2])
	// The queue keeps at most MaxAlerts alerts; a new one removes the
	// oldest.
	for i := range MaxAlerts + 5 {
		r.c.HandleEvent(api.Event{Type: "alert", Seq: int64(100 + i), Data: map[string]any{"kind": "x", "message": "m"}})
	}
	q = r.c.Snapshot()
	if len(q.Items) != MaxAlerts || q.Items[0].ID != "alert-105" {
		t.Fatalf("%d items, first %q", len(q.Items), q.Items[0].ID)
	}
	// Dismiss does not take an approval.
	r.c.HandleEvent(requested(networkApproval("ap-1", r.clock.Now())))
	if r.c.Dismiss("ap-1") {
		t.Fatal("Dismiss took an approval")
	}
	if k, ok := r.c.ApprovalKind("ap-1"); !ok || k != services.ItemNetwork {
		t.Fatalf("ApprovalKind = %q, %v", k, ok)
	}
}

func TestMaxApprovals(t *testing.T) {
	r := newRig(t)
	now := r.clock.Now()
	for i := range MaxApprovals + 2 {
		r.c.HandleEvent(requested(networkApproval("ap-"+string(rune('a'+i%26))+strings.Repeat("x", i/26), now)))
	}
	if got := len(r.c.Snapshot().Items); got != MaxApprovals {
		t.Fatalf("%d items, want %d", got, MaxApprovals)
	}
}

func TestNotificationTexts(t *testing.T) {
	now := time.Now()
	ssh := api.ApprovalKindSSHSign
	browser := api.ApprovalKindBrowser
	comment := "me@laptop"
	cases := []struct {
		item  services.ApprovalItem
		title string
		body  string
	}{
		{
			services.ItemForApproval(api.Approval{Id: "s", Kind: &ssh, Sandbox: "dev", CreatedAt: now,
				Ssh: &api.SSHSignRequest{KeyComment: &comment}}),
			"Sandpit: a sandbox asks for an SSH signature", "Sandbox dev wants to sign with the SSH key me@laptop.",
		},
		{
			services.ItemForApproval(api.Approval{Id: "b", Kind: &browser, Sandbox: "dev", CreatedAt: now,
				Browser: &api.BrowserApproval{Host: "example.com", Path: "/a"}}),
			"Sandpit: a sandbox asks to open a web page", "Sandbox dev wants to open example.com/a in your browser. Open Sandpit to see the full URL.",
		},
		{
			services.ApprovalItem{ID: "l", Kind: services.ItemLogin, Sandbox: "dev", Login: &services.LoginPrompt{Host: "claude.com"}},
			"Sandpit: a sandbox asks you to log in", "Sandbox dev wants to open the login page of claude.com. Open Sandpit to continue.",
		},
		{
			services.ApprovalItem{ID: "a", Kind: services.ItemAlert, Sandbox: "dev", Alert: &services.ApprovalAlert{Message: "<disk> full"}},
			"Sandpit alert", "Sandbox dev: &lt;disk&gt; full",
		},
	}
	for _, c := range cases {
		n := Notification(c.item, true)
		if n.Title != c.title || n.Body != c.body || n.ID != "approval-"+c.item.ID {
			t.Errorf("Notification(%s) = %q / %q", c.item.Kind, n.Title, n.Body)
		}
	}
	// A browser request can only be denied from a notification: the user
	// must see the full URL in the window before an allow.
	if a := Notification(cases[1].item, true).Actions; len(a) != 1 || a[0].ID != notify.ActionDeny {
		t.Errorf("browser actions = %+v", a)
	}
	if a := Notification(cases[0].item, true).Actions; len(a) != 2 || a[0].ID != notify.ActionAllowOnce {
		t.Errorf("SSH signature actions = %+v", a)
	}
	// With no markup, the text stays as it is.
	n := Notification(cases[3].item, false)
	if n.Body != "Sandbox dev: <disk> full" {
		t.Errorf("body with no markup = %q", n.Body)
	}
}

func TestRun(t *testing.T) {
	r := newRig(t)
	r.client.list = []api.Approval{networkApproval("ap-1", r.clock.Now())}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		r.c.Run(ctx)
		close(done)
	}()
	r.c.HandleState(true)
	waitFor(t, func() bool { s, _ := r.win.counts(); return s == 1 })
	cancel()
	<-done
	if got := r.note.sentIDs(); !slices.Equal(got, []string{"approval-ap-1"}) {
		t.Fatalf("sent = %q", got)
	}
}

func TestOnQueue(t *testing.T) {
	r := newRig(t)
	var got []services.ApprovalQueue
	r.c.o.OnQueue = func(q services.ApprovalQueue) { got = append(got, q) }
	r.sync()
	if len(got) != 0 {
		t.Fatalf("OnQueue with no change: %+v", got)
	}
	r.c.HandleEvent(requested(networkApproval("ap-1", r.clock.Now())))
	r.sync()
	if len(got) != 1 || len(got[0].Items) != 1 || got[0].Shown != 1 {
		t.Fatalf("OnQueue = %+v", got)
	}
	r.sync()
	if len(got) != 1 {
		t.Fatalf("OnQueue with no change: %d calls", len(got))
	}
	r.c.Answered("ap-1")
	r.sync()
	if len(got) != 2 || len(got[1].Items) != 0 {
		t.Fatalf("OnQueue after the answer = %+v", got)
	}
}

// TestFitWindow checks that the window gets the height of its page, within
// the limits, and that the queue tells the limit of the daemon.
func TestFitWindow(t *testing.T) {
	r := newRig(t)
	if got := r.c.Snapshot().Limit; got != 5 {
		t.Errorf("the limit of a sandbox is %d, want 5 as in the daemon", got)
	}
	for _, f := range [][2]int{{461, 340}, {250, 340}, {340, 340}, {9000, 400}, {10, 340}, {300, 0}} {
		r.c.FitWindow(f[0], f[1])
	}
	want := []int{121, -90, MaxPageHeight - 400, MinPageHeight - 340}
	if !slices.Equal(r.win.grown, want) {
		t.Errorf("the window grows by %v, want %v", r.win.grown, want)
	}
	New(Options{}).FitWindow(400, 340) // No window: no panic.
}
