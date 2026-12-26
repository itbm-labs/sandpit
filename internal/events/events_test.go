package events

import (
	"encoding/json"
	"sync"
	"testing"
	"time"

	"github.com/itbm-labs/sandpit/internal/waittest"
)

func TestBusFilterAndReplay(t *testing.T) {
	b := NewBus(10)
	first := b.Publish(Event{Type: TypeAlert, Sandbox: "a"})
	ch, cancel := b.Subscribe(Filter{Types: []string{TypeAlert}, Sandbox: "a", AfterSeq: 0})
	defer cancel()
	b.Publish(Event{Type: TypeOperation, Sandbox: "a"})
	b.Publish(Event{Type: TypeAlert, Sandbox: "b"})
	b.Publish(Event{Type: TypeAlert, Sandbox: "a"})
	e := <-ch
	if e.Seq != first.Seq+3 {
		t.Fatalf("got seq %d, want %d", e.Seq, first.Seq+3)
	}
	ch2, cancel2 := b.Subscribe(Filter{AfterSeq: first.Seq + 1})
	defer cancel2()
	if e := <-ch2; e.Seq != first.Seq+2 {
		t.Fatalf("replay got seq %d, want %d", e.Seq, first.Seq+2)
	}
}

// drain returns the events that wait in ch.
func drain(ch <-chan Event) []Event {
	var out []Event
	for {
		select {
		case e := <-ch:
			out = append(out, e)
		default:
			return out
		}
	}
}

// After a daemon restart, a client continues with the last ID of the old
// daemon. The new daemon replays its whole history, and its IDs are larger
// than the IDs of the old daemon.
func TestBusReplayAfterRestart(t *testing.T) {
	old := NewBus(10)
	var last Event
	for i := 0; i < 5; i++ {
		last = old.Publish(Event{Type: TypeAlert})
	}
	// A restart takes much longer than this.
	time.Sleep(2 * time.Millisecond)
	waittest.Later(t)
	b := NewBus(10)
	var want []int64
	for i := 0; i < 3; i++ {
		e := b.Publish(Event{Type: TypeSandboxState})
		if e.Seq <= last.Seq {
			t.Fatalf("new seq %d is not after the old seq %d", e.Seq, last.Seq)
		}
		want = append(want, e.Seq)
	}
	ch, cancel := b.Subscribe(Filter{AfterSeq: last.Seq})
	defer cancel()
	got := drain(ch)
	if len(got) != len(want) {
		t.Fatalf("replay of %d events after the old ID %d, want %d", len(got), last.Seq, len(want))
	}
	for i, e := range got {
		if e.Seq != want[i] {
			t.Errorf("replay %d: seq %d, want %d", i, e.Seq, want[i])
		}
	}
	// An ID from the future (a host clock that went back) also replays all.
	ch2, cancel2 := b.Subscribe(Filter{AfterSeq: want[2] + 1000})
	defer cancel2()
	if got := drain(ch2); len(got) != 3 {
		t.Errorf("replay after an unknown ID: %d events", len(got))
	}
	// An ID of this bus replays only the events after it.
	ch3, cancel3 := b.Subscribe(Filter{AfterSeq: want[1]})
	defer cancel3()
	if got := drain(ch3); len(got) != 1 || got[0].Seq != want[2] {
		t.Errorf("replay after %d: %+v", want[1], got)
	}
}

func TestBusSeqFitsJavaScript(t *testing.T) {
	e := NewBus(1).Publish(Event{Type: TypeAlert})
	if e.Seq <= 0 || e.Seq >= 1<<53 {
		t.Fatalf("seq %d", e.Seq)
	}
}

// eventJSON writes v as JSON, checks the text, and reads it back into a
// new value of the same type.
func eventJSON[T comparable](t *testing.T, v T, want string) {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	if string(b) != want {
		t.Errorf("%T as JSON:\n got %s\nwant %s", v, b, want)
	}
	var back T
	if err := json.Unmarshal(b, &back); err != nil {
		t.Fatal(err)
	}
	if back != v {
		t.Errorf("%T after a round trip: got %+v, want %+v", v, back, v)
	}
}

// The data of the review and OAuth events keeps its JSON keys, which the
// API documents for GET /v1/events.
func TestNewEventData(t *testing.T) {
	eventJSON(t, Review{Sandbox: "s1", Action: ReviewActionApply, Applied: 3, Refused: 1, Conflicts: 2},
		`{"sandbox":"s1","action":"apply","applied":3,"discarded":0,"refused":1,"conflicts":2}`)
	eventJSON(t, Review{Sandbox: "s1", Action: ReviewActionDiscard, Discarded: 4},
		`{"sandbox":"s1","action":"discard","applied":0,"discarded":4,"refused":0,"conflicts":0}`)
	eventJSON(t, OAuthBrowser{Sandbox: "s1", Decision: OAuthBrowserNotOpened, Host: "claude.com", Path: "/oauth/authorize",
		Login: true, RedirectPort: 54545, URL: "https://claude.com/oauth/authorize?x=1"},
		`{"sandbox":"s1","decision":"not-opened","host":"claude.com","path":"/oauth/authorize","login":true,`+
			`"redirect_port":54545,"url":"https://claude.com/oauth/authorize?x=1"}`)
	eventJSON(t, OAuthBrowser{Sandbox: "s1", Decision: OAuthBrowserDenied, Reason: "policy", Host: "example.com", Path: "/"},
		`{"sandbox":"s1","decision":"denied","reason":"policy","host":"example.com","path":"/","login":false}`)
	eventJSON(t, OAuthLogin{ID: "op1", Origin: OAuthOriginHost, Scope: "global", Service: "anthropic", State: OAuthLoginSucceeded, AccountEmail: "me@example.com"},
		`{"id":"op1","origin":"host","scope":"global","service":"anthropic","state":"succeeded","account_email":"me@example.com"}`)
	eventJSON(t, OAuthLogin{Origin: OAuthOriginSandbox, Scope: "s1", Service: "openai", State: OAuthLoginFailed, Error: "denied"},
		`{"origin":"sandbox","scope":"s1","service":"openai","state":"failed","error":"denied"}`)
	eventJSON(t, OAuthRefresh{Scope: "global", Service: "anthropic", OK: true},
		`{"scope":"global","service":"anthropic","ok":true}`)

	for _, c := range []struct{ got, want string }{
		{TypeToken, "token"},
		{TypeKitPhase, "kit.phase"},
		{TypeSSHSession, "ssh.session"},
		{TypeMCPServer, "mcp.server"},
		{TypeOrgPolicy, "org.policy"},
		{TypeDisplayConnected, "display.connected"},
		{TypeDisplayDisconnected, "display.disconnected"},
		{TypeAgentState, "agent.state"},
		{TypeNotification, "notification"},
		{AlertOrgPolicy, "org-policy"},
		{AlertEventSink, "event-sink"},
		{AlertCredentialHelper, "credential-helper"},
		{AlertDriverPlugin, "driver-plugin"},
		{AlertAuthBlocked, "auth-blocked"},
		{AlertCredentialRate, "credential-rate"},
		{AlertUsageBudget, "usage-budget"},
		{TokenCreated, "created"},
		{TokenRevoked, "revoked"},
		{TokenRefused, "refused"},
		{TokenTransportLocal, "local"},
		{TokenTransportSSH, "ssh"},
		{TokenTransportTLS, "tls"},
		{KitPhaseInstall, "install"},
		{KitPhaseRuntime, "runtime"},
		{KitStepStarted, "started"},
		{KitStepDone, "done"},
		{KitStepFailed, "failed"},
		{SSHSessionOpened, "opened"},
		{SSHSessionClosed, "closed"},
		{OrgPolicyNone, "none"},
		{OrgPolicyActive, "active"},
		{OrgPolicyInvalid, "invalid"},
		{OrgPolicyExpired, "expired"},
		{TypeReview, "review"},
		{TypeOAuthBrowser, "oauth.browser"},
		{TypeOAuthLogin, "oauth.login"},
		{TypeOAuthRefresh, "oauth.refresh"},
		{AlertOAuthNeedsLogin, "oauth-needs-login"},
		{OAuthBrowserOpened, "opened"},
		{OAuthBrowserAsked, "asked"},
		{OAuthLoginStarted, "started"},
		{OAuthLoginCancelled, "cancelled"},
	} {
		if c.got != c.want {
			t.Errorf("got %q, want %q", c.got, c.want)
		}
	}
}

// The data of the token, kit, SSH session, MCP server and organisation
// policy events keeps the JSON keys of the API.
func TestKitTokenSessionEventData(t *testing.T) {
	eventJSON(t, TokenEvent{Action: TokenCreated, ID: "tok_1", Name: "ci", Scope: "run", Transport: TokenTransportLocal},
		`{"action":"created","id":"tok_1","name":"ci","scope":"run","transport":"local"}`)
	eventJSON(t, TokenEvent{Action: TokenRefused, Transport: TokenTransportTLS},
		`{"action":"refused","transport":"tls"}`)
	eventJSON(t, KitPhaseEvent{Sandbox: "s1", Phase: KitPhaseInstall, Step: "install node", State: KitStepFailed, Error: "exit 1"},
		`{"sandbox":"s1","phase":"install","step":"install node","state":"failed","error":"exit 1"}`)
	eventJSON(t, KitPhaseEvent{Sandbox: "s1", Phase: KitPhaseRuntime, Step: "files", State: KitStepStarted},
		`{"sandbox":"s1","phase":"runtime","step":"files","state":"started"}`)
	eventJSON(t, SSHSessionEvent{Sandbox: "s1", Session: "x1", State: SSHSessionOpened},
		`{"sandbox":"s1","session":"x1","state":"opened"}`)
	eventJSON(t, SSHSessionEvent{Sandbox: "s1", Session: "x1", State: SSHSessionClosed, BytesIn: 10, BytesOut: 20, DurationMS: 30, Error: "reset"},
		`{"sandbox":"s1","session":"x1","state":"closed","bytes_in":10,"bytes_out":20,"duration_ms":30,"error":"reset"}`)
	eventJSON(t, DisplayEvent{Sandbox: "s1", Viewer: "v1", Client: "token ci", Viewers: 1},
		`{"sandbox":"s1","viewer":"v1","client":"token ci","viewers":1}`)
	eventJSON(t, DisplayEvent{Sandbox: "s1", Viewer: "v1", Viewers: 0, BytesIn: 10, BytesOut: 20, DurationMS: 30, Error: "reset"},
		`{"sandbox":"s1","viewer":"v1","viewers":0,"bytes_in":10,"bytes_out":20,"duration_ms":30,"error":"reset"}`)
	eventJSON(t, MCPServerEvent{Sandbox: "s1", Server: "github", State: "ready"},
		`{"sandbox":"s1","server":"github","state":"ready"}`)
	eventJSON(t, OrgPolicyEvent{State: OrgPolicyActive, Name: "acme-eng", Serial: 7},
		`{"state":"active","name":"acme-eng","serial":7}`)
	eventJSON(t, OrgPolicyEvent{State: OrgPolicyInvalid, Error: "bad signature"},
		`{"state":"invalid","error":"bad signature"}`)
}

func TestSubscribeBufferedDrops(t *testing.T) {
	b := NewBus(100)
	s := b.SubscribeBuffered(Filter{Types: []string{TypeAlert}}, 3)
	defer s.Close()
	if cap(s.C) != 3 {
		t.Fatalf("buffer %d, want 3", cap(s.C))
	}
	var want []int64
	for i := 0; i < 5; i++ {
		e := b.Publish(Event{Type: TypeAlert})
		if i < 3 {
			want = append(want, e.Seq)
		}
		// Another type does not count as a drop.
		b.Publish(Event{Type: TypeOperation})
	}
	if got := s.Dropped(); got != 2 {
		t.Errorf("Dropped() = %d, want 2", got)
	}
	got := drain(s.C)
	if len(got) != len(want) {
		t.Fatalf("got %d events, want %d", len(got), len(want))
	}
	for i, e := range got {
		if e.Seq != want[i] {
			t.Errorf("event %d: seq %d, want %d (the oldest events stay)", i, e.Seq, want[i])
		}
	}
	// After the receive there is space again.
	b.Publish(Event{Type: TypeAlert})
	if got := drain(s.C); len(got) != 1 {
		t.Errorf("after the drain: %d events, want 1", len(got))
	}
	if got := s.Dropped(); got != 2 {
		t.Errorf("Dropped() = %d after the drain, want 2", got)
	}
}

func TestSubscribeBufferedSizes(t *testing.T) {
	b := NewBus(10)
	for _, tc := range []struct{ size, want int }{
		{-1, defaultBuffer},
		{0, defaultBuffer},
		{1, 1},
		{65536, 65536},
		{MaxSubscriptionBuffer + 1, MaxSubscriptionBuffer},
	} {
		s := b.SubscribeBuffered(Filter{}, tc.size)
		if got := cap(s.C); got != tc.want {
			t.Errorf("size %d: buffer %d, want %d", tc.size, got, tc.want)
		}
		s.Close()
	}
}

func TestSubscribeBufferedReplayAndClose(t *testing.T) {
	b := NewBus(10)
	first := b.Publish(Event{Type: TypeAlert})
	for i := 0; i < 4; i++ {
		b.Publish(Event{Type: TypeAlert})
	}
	// The replay has 4 events after the first, and 2 do not fit.
	s := b.SubscribeBuffered(Filter{AfterSeq: first.Seq}, 2)
	if got := s.Dropped(); got != 2 {
		t.Errorf("Dropped() after the replay = %d, want 2", got)
	}
	b.Publish(Event{Type: TypeAlert})
	if got := s.Dropped(); got != 3 {
		t.Errorf("Dropped() = %d, want 3", got)
	}
	s.Close()
	s.Close() // A second Close does nothing.
	// The events in the buffer stay, and then the channel is closed.
	n := 0
	for range s.C {
		n++
	}
	if n != 2 {
		t.Errorf("got %d events after Close, want 2", n)
	}
	// Publish after Close does not panic and does not count.
	b.Publish(Event{Type: TypeAlert})
	if got := s.Dropped(); got != 3 {
		t.Errorf("Dropped() after Close = %d, want 3", got)
	}
}

// Publish never waits for a full subscriber, also with many publishers.
func TestSubscribeBufferedNeverBlocks(t *testing.T) {
	b := NewBus(10)
	s := b.SubscribeBuffered(Filter{}, 1)
	defer s.Close()
	done := make(chan struct{})
	go func() {
		defer close(done)
		var wg sync.WaitGroup
		for g := 0; g < 4; g++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				for i := 0; i < 1000; i++ {
					b.Publish(Event{Type: TypeAlert})
				}
			}()
		}
		wg.Wait()
	}()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("Publish blocked on a full subscription")
	}
	if got := s.Dropped(); got != 3999 {
		t.Errorf("Dropped() = %d, want 3999", got)
	}
}
