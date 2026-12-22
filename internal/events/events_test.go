package events

import (
	"encoding/json"
	"testing"
	"time"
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
