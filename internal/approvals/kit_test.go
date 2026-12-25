package approvals

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/itbm-labs/sandpit/internal/events"
	"github.com/itbm-labs/sandpit/internal/policy"
)

func kitReq(sandbox string) Request {
	return Request{
		Sandbox: sandbox,
		Kit: &KitRequest{
			Identity:    "example.com/kits/agent@sha256:" + strings.Repeat("a", 64),
			DisplayName: "Agent",
			Refs:        []string{"example.com/kits/agent:1"},
			Widenings: []KitWidening{
				{Kind: "network.runtime.allow", Type: "network-policy@2", Detail: "api.example.com"},
				{Kind: "privileged", Type: "privileged@1", Detail: "requests privileged execution", Warning: "The sandbox runs privileged."},
			},
			Optional: []KitCapability{
				{Type: "port@1", Name: "http", Kit: "example.com/kits/agent:1"},
				{Type: "com.docker.sandbox/volume@1", Group: "state"},
			},
		},
	}
}

type kitOutcome struct {
	answer KitAnswer
	err    error
}

func askKitAsync(m *Manager, ctx context.Context, req Request) <-chan kitOutcome {
	ch := make(chan kitOutcome, 1)
	go func() {
		a, err := m.AskKit(ctx, req)
		ch <- kitOutcome{a, err}
	}()
	return ch
}

func recvKit(t *testing.T, ch <-chan kitOutcome) kitOutcome {
	t.Helper()
	select {
	case r := <-ch:
		return r
	case <-time.After(30 * time.Second):
		t.Fatal("AskKit did not return")
		return kitOutcome{}
	}
}

// The answers of a kit approval: "once" and "always" allow, "sandbox" is
// not valid, a reject list goes with an allow only, and no answer adds a
// rule.
func TestKitAnswers(t *testing.T) {
	tests := []struct {
		name    string
		answer  KitAnswer
		wantErr string
		want    KitAnswer
		state   string
	}{
		{"allow once", KitAnswer{Decision: policy.Allow, Scope: ScopeOnce}, "", KitAnswer{Decision: policy.Allow, Scope: ScopeOnce}, StateAllowed},
		{"allow default scope", KitAnswer{Decision: policy.Allow}, "", KitAnswer{Decision: policy.Allow, Scope: ScopeOnce}, StateAllowed},
		{"allow always", KitAnswer{Decision: policy.Allow, Scope: ScopeAlways}, "", KitAnswer{Decision: policy.Allow, Scope: ScopeAlways}, StateAllowed},
		{"allow with reject", KitAnswer{Decision: policy.Allow, Scope: ScopeAlways, Reject: []string{"volume@1", "com.docker.sandbox/port@1", "port@1"}}, "",
			KitAnswer{Decision: policy.Allow, Scope: ScopeAlways, Reject: []string{"port@1", "volume@1"}}, StateAllowed},
		{"allow sandbox", KitAnswer{Decision: policy.Allow, Scope: ScopeSandbox}, "takes the scope once or always, not sandbox", KitAnswer{}, ""},
		{"unknown scope", KitAnswer{Decision: policy.Allow, Scope: "forever"}, "scope must be once or always", KitAnswer{}, ""},
		{"unknown decision", KitAnswer{Decision: "maybe"}, "decision must be allow or deny", KitAnswer{}, ""},
		{"deny", KitAnswer{Decision: policy.Deny}, "", KitAnswer{Decision: policy.Deny, Scope: ScopeOnce}, StateDenied},
		{"deny always", KitAnswer{Decision: policy.Deny, Scope: ScopeAlways}, "scope must be once", KitAnswer{}, ""},
		{"deny with reject", KitAnswer{Decision: policy.Deny, Reject: []string{"port@1"}}, "only an allow", KitAnswer{}, ""},
		{"reject of a required type", KitAnswer{Decision: policy.Allow, Reject: []string{"privileged@1"}}, "not the type of an optional capability", KitAnswer{}, ""},
		{"reject of an unknown type", KitAnswer{Decision: policy.Allow, Reject: []string{"x\x1b[31m"}}, "x?[31m", KitAnswer{}, ""},
		{"too many rejects", KitAnswer{Decision: policy.Allow, Reject: make([]string, MaxKitOptional+1)}, "limit", KitAnswer{}, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			rules := &fakeRules{}
			bus := events.NewBus(0)
			evs, cancel := bus.Subscribe(events.Filter{})
			defer cancel()
			m := newTestManager(rules, bus, time.Minute)
			ch := askKitAsync(m, context.Background(), kitReq("box"))
			p := waitPending(t, m, 1)[0]
			select {
			case ev := <-evs:
				pd, ok := ev.Data.(Pending)
				if ev.Type != events.TypeApprovalRequested || !ok || pd.ID != p.ID || pd.Kit == nil || len(pd.Kit.Widenings) != 2 {
					t.Errorf("event %+v", ev)
				}
			case <-time.After(5 * time.Second):
				t.Fatal("no approval event")
			}
			if p.Kind != KindKit || p.Sandbox != "box" || p.Host != "" || p.Port != 0 || p.State != StatePending || p.Kit == nil {
				t.Fatalf("pending %+v", p)
			}
			if !strings.Contains(p.Warning, "more permissions") || !strings.Contains(p.Warning, "always stores a grant") {
				t.Errorf("warning %q", p.Warning)
			}

			got, err := m.AnswerKit(p.ID, tt.answer)
			if tt.wantErr != "" {
				if !errors.Is(err, ErrInvalidAnswer) || !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("AnswerKit: %v; want %q", err, tt.wantErr)
				}
				// The approval still waits.
				if n := len(m.List()); n != 1 {
					t.Fatalf("%d approvals wait after a bad answer", n)
				}
				if _, err := m.AnswerKit(p.ID, KitAnswer{Decision: policy.Deny}); err != nil {
					t.Fatal(err)
				}
				if out := recvKit(t, ch); out.err != nil || out.answer.Decision != policy.Deny {
					t.Errorf("result %+v", out)
				}
				return
			}
			if err != nil {
				t.Fatalf("AnswerKit: %v", err)
			}
			if got.State != tt.state || got.Kit == nil {
				t.Errorf("answered %+v", got)
			}
			out := recvKit(t, ch)
			if out.err != nil {
				t.Fatal(out.err)
			}
			if out.answer.Decision != tt.want.Decision || out.answer.Scope != tt.want.Scope || !slices.Equal(out.answer.Reject, tt.want.Reject) {
				t.Errorf("result %+v, want %+v", out.answer, tt.want)
			}
			if r := rules.all(); len(r) != 0 {
				t.Errorf("a kit answer adds rules %+v", r)
			}
			if _, err := m.AnswerKit(p.ID, tt.answer); !errors.Is(err, ErrNotFound) {
				t.Errorf("second answer: %v", err)
			}
		})
	}
}

// Answer without a reject list works for a kit approval, with the same
// scope rules.
func TestKitAnswerWithoutReject(t *testing.T) {
	m := newTestManager(&fakeRules{}, nil, time.Minute)
	ch := askKitAsync(m, context.Background(), kitReq("box"))
	p := waitPending(t, m, 1)[0]
	if _, err := m.Answer(p.ID, Answer{Decision: policy.Allow, Scope: ScopeSandbox}); !errors.Is(err, ErrInvalidAnswer) {
		t.Fatalf("Answer with scope sandbox: %v", err)
	}
	if _, err := m.Answer(p.ID, Answer{Decision: policy.Allow, Scope: ScopeAlways}); err != nil {
		t.Fatal(err)
	}
	out := recvKit(t, ch)
	if out.err != nil || out.answer.Decision != policy.Allow || out.answer.Scope != ScopeAlways || out.answer.Reject != nil {
		t.Errorf("result %+v", out)
	}
}

// AnswerKit refuses a reject list for another kind, and answers as Answer
// does without one.
func TestAnswerKitOtherKinds(t *testing.T) {
	m := newTestManager(&fakeRules{}, nil, time.Minute)
	ch := askBrowserAsync(m, context.Background(), browserReq("box", testBrowserURL, false))
	p := waitPending(t, m, 1)[0]
	if _, err := m.AnswerKit(p.ID, KitAnswer{Decision: policy.Allow, Reject: []string{"port@1"}}); !errors.Is(err, ErrInvalidAnswer) ||
		!strings.Contains(err.Error(), "only a kit approval") {
		t.Fatalf("reject list for a browser approval: %v", err)
	}
	if _, err := m.AnswerKit(p.ID, KitAnswer{Decision: policy.Allow, Scope: ScopeSandbox}); err != nil {
		t.Fatalf("AnswerKit without a reject list: %v", err)
	}
	if out := <-ch; !out.allow || out.scope != ScopeSandbox {
		t.Errorf("browser result %+v", out)
	}
	if _, err := m.AnswerKit("000000000000", KitAnswer{Decision: policy.Allow}); !errors.Is(err, ErrNotFound) {
		t.Errorf("unknown ID: %v", err)
	}
	if _, err := m.AnswerKit("000000000000", KitAnswer{Decision: policy.Allow, Reject: []string{"port@1"}}); !errors.Is(err, ErrNotFound) {
		t.Errorf("unknown ID with a reject list: %v", err)
	}
}

func TestKitTimeoutAndContext(t *testing.T) {
	t.Run("timeout", func(t *testing.T) {
		bus := events.NewBus(0)
		evs, cancel := bus.Subscribe(events.Filter{})
		defer cancel()
		m := newTestManager(nil, bus, 20*time.Millisecond)
		out := recvKit(t, askKitAsync(m, context.Background(), kitReq("box")))
		if out.err != nil || out.answer.Decision != policy.Deny || out.answer.Scope != ScopeOnce {
			t.Errorf("result %+v", out)
		}
		var states []string
		for len(states) < 2 {
			select {
			case ev := <-evs:
				states = append(states, ev.Data.(Pending).State)
			case <-time.After(5 * time.Second):
				t.Fatalf("events %q", states)
			}
		}
		if !slices.Equal(states, []string{StatePending, StateExpired}) {
			t.Errorf("states %q", states)
		}
	})
	t.Run("context", func(t *testing.T) {
		m := newTestManager(nil, nil, time.Minute)
		ctx, cancel := context.WithCancel(context.Background())
		ch := askKitAsync(m, ctx, kitReq("box"))
		p := waitPending(t, m, 1)[0]
		cancel()
		out := recvKit(t, ch)
		if !errors.Is(out.err, context.Canceled) || out.answer.Decision != policy.Deny {
			t.Errorf("result %+v", out)
		}
		if n := len(m.List()); n != 0 {
			t.Errorf("%d approvals wait after the context ends", n)
		}
		if _, err := m.AnswerKit(p.ID, KitAnswer{Decision: policy.Allow}); !errors.Is(err, ErrNotFound) {
			t.Errorf("answer after the context ends: %v", err)
		}
	})
	t.Run("ended context", func(t *testing.T) {
		m := newTestManager(nil, nil, time.Minute)
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		if a, err := m.AskKit(ctx, kitReq("box")); !errors.Is(err, context.Canceled) || a.Decision != policy.Deny {
			t.Errorf("AskKit = %+v, %v", a, err)
		}
	})
}

// Kit approvals never join, and they count in the limit of each sandbox
// with the other kinds.
func TestKitLimit(t *testing.T) {
	m := NewManager(Options{Timeout: func() time.Duration { return time.Minute }, MaxPendingPerSandbox: 2})
	ch1 := askKitAsync(m, context.Background(), kitReq("box"))
	ch2 := askBrowserAsync(m, context.Background(), browserReq("box", testBrowserURL, false))
	list := waitPending(t, m, 2)
	if a, err := m.AskKit(context.Background(), kitReq("box")); !errors.Is(err, ErrTooManyPending) || a.Decision != policy.Deny {
		t.Errorf("third approval = %+v, %v", a, err)
	}
	// Another sandbox has its own limit.
	ch3 := askKitAsync(m, context.Background(), kitReq("other"))
	waitPending(t, m, 3)
	for _, p := range m.List() {
		if _, err := m.AnswerKit(p.ID, KitAnswer{Decision: policy.Deny}); err != nil {
			t.Fatal(err)
		}
	}
	recvKit(t, ch1)
	<-ch2
	recvKit(t, ch3)
	if list[0].ID == list[1].ID {
		t.Error("two approvals have the same ID")
	}
}

func TestKitBadRequests(t *testing.T) {
	m := newTestManager(nil, nil, time.Minute)
	noWiden := kitReq("box")
	noWiden.Kit.Widenings = nil
	noID := kitReq("box")
	noID.Kit.Identity = ""
	for name, req := range map[string]Request{
		"no sandbox":  {Kit: kitReq("").Kit},
		"no kit":      {Sandbox: "box"},
		"no widening": noWiden,
		"no identity": noID,
	} {
		if a, err := m.AskKit(context.Background(), req); !errors.Is(err, ErrInvalidKitRequest) || a.Decision != policy.Deny {
			t.Errorf("%s: AskKit = %+v, %v", name, a, err)
		}
	}
	// Ask refuses the kind kit, and the other Ask methods ignore Kit.
	if a, _ := m.Ask(context.Background(), Request{Kind: KindKit, Sandbox: "box", Host: "x", Port: 1}); a != policy.Deny {
		t.Error("Ask allows the kind kit")
	}
	if n := len(m.List()); n != 0 {
		t.Errorf("%d approvals wait", n)
	}
}

// The text of a kit approval is clean and cut, and the lists are limited.
func TestKitTextIsCleaned(t *testing.T) {
	req := kitReq("box")
	bad := "evil\x1b[2J\u202e \xffname"
	req.Kit.Identity = bad + strings.Repeat("i", 2*maxKitIdentity)
	req.Kit.DisplayName = bad + strings.Repeat("ü", 400)
	req.Kit.Refs = nil
	for i := range MaxKitRefs + 3 {
		req.Kit.Refs = append(req.Kit.Refs, fmt.Sprintf("example.com/k%d:1\n", i))
	}
	req.Kit.Widenings = nil
	for i := range MaxKitWidenings + 10 {
		req.Kit.Widenings = append(req.Kit.Widenings, KitWidening{Kind: "ports", Type: "port@1", Detail: fmt.Sprintf("%d/tcp%s", i, bad), Warning: bad})
	}
	req.Kit.Optional = nil
	for i := range MaxKitOptional + 5 {
		desc := bad
		if i < 4 {
			desc = strings.Repeat(bad, 500)
		}
		req.Kit.Optional = append(req.Kit.Optional, KitCapability{Type: fmt.Sprintf("t%d@1", i), Name: bad, Description: desc})
	}
	req.Kit.More = -4

	m := newTestManager(nil, nil, time.Minute)
	ch := askKitAsync(m, context.Background(), req)
	p := waitPending(t, m, 1)[0]
	k := p.Kit
	if len(k.Refs) != MaxKitRefs || len(k.Widenings) != MaxKitWidenings || len(k.Optional) != MaxKitOptional {
		t.Errorf("lists %d refs, %d widenings, %d optional", len(k.Refs), len(k.Widenings), len(k.Optional))
	}
	if k.More != 10 {
		t.Errorf("More = %d, want 10", k.More)
	}
	if !strings.Contains(p.Warning, "10 more widenings") {
		t.Errorf("warning %q", p.Warning)
	}
	if len(k.Identity) > maxKitIdentity+3 || !strings.HasSuffix(k.Identity, "...") {
		t.Errorf("identity of %d bytes", len(k.Identity))
	}
	if len(k.DisplayName) > maxKitName+3 || !utf8.ValidString(k.DisplayName) {
		t.Errorf("display name %q", k.DisplayName)
	}
	data, err := json.Marshal(p)
	if err != nil {
		t.Fatal(err)
	}
	var texts []string
	texts = append(texts, k.Identity, k.DisplayName, p.Warning)
	texts = append(texts, k.Refs...)
	for _, w := range k.Widenings {
		texts = append(texts, w.Kind, w.Type, w.Detail, w.Warning)
		if len(w.Detail) > maxKitDetail+3 {
			t.Errorf("detail of %d bytes", len(w.Detail))
		}
	}
	for _, c := range k.Optional {
		texts = append(texts, c.Type, c.Name, c.Kit, c.Group, c.Description)
		if len(c.Description) > maxKitDetail+3 {
			t.Errorf("description of %d bytes", len(c.Description))
		}
	}
	for _, s := range texts {
		if !utf8.ValidString(s) || strings.ContainsAny(s, "\x1b\n\u202e ") {
			t.Fatalf("text %q is not clean", s)
		}
	}
	if strings.Contains(string(data), `\u001b`) {
		t.Error("the JSON of the approval has an escape character")
	}
	// A reject type must be one of the kept optional types.
	if _, err := m.AnswerKit(p.ID, KitAnswer{Decision: policy.Allow, Reject: []string{fmt.Sprintf("t%d@1", MaxKitOptional+1)}}); !errors.Is(err, ErrInvalidAnswer) {
		t.Errorf("reject of a removed optional type: %v", err)
	}
	if _, err := m.AnswerKit(p.ID, KitAnswer{Decision: policy.Allow, Reject: []string{"t0@1"}}); err != nil {
		t.Fatal(err)
	}
	if out := recvKit(t, ch); !slices.Equal(out.answer.Reject, []string{"t0@1"}) {
		t.Errorf("result %+v", out)
	}
}

// The text of a kit approval has a size limit in all, so that the approval
// event fits in one line of an event stream (1 MiB), also when JSON writes
// each byte as six.
func TestKitTextBudget(t *testing.T) {
	req := kitReq("box")
	long := strings.Repeat("<", 4*maxKitDetail)
	req.Kit.Identity = strings.Repeat("&", 2*maxKitIdentity)
	req.Kit.Refs = nil
	for range MaxKitRefs {
		req.Kit.Refs = append(req.Kit.Refs, long)
	}
	req.Kit.Widenings = nil
	for range MaxKitWidenings {
		req.Kit.Widenings = append(req.Kit.Widenings, KitWidening{Kind: long, Type: long, Detail: long, Warning: long})
	}
	req.Kit.Optional = nil
	for i := range MaxKitOptional {
		req.Kit.Optional = append(req.Kit.Optional, KitCapability{Type: fmt.Sprintf("t%d@1", i), Name: long, Kit: long, Group: long, Description: long})
	}

	m := newTestManager(nil, nil, time.Minute)
	ch := askKitAsync(m, context.Background(), req)
	p := waitPending(t, m, 1)[0]
	k := p.Kit
	if len(k.Widenings) == 0 || len(k.Widenings) == MaxKitWidenings {
		t.Errorf("%d widenings kept", len(k.Widenings))
	}
	if k.More != MaxKitWidenings-len(k.Widenings) {
		t.Errorf("More = %d with %d widenings kept", k.More, len(k.Widenings))
	}
	if len(k.Optional) != 0 {
		t.Errorf("%d optional capabilities kept after the size limit", len(k.Optional))
	}
	size := len(k.Identity) + len(k.DisplayName)
	for _, r := range k.Refs {
		size += len(r)
	}
	for _, w := range k.Widenings {
		size += len(w.Kind) + len(w.Type) + len(w.Detail) + len(w.Warning)
	}
	if size > maxKitText {
		t.Errorf("%d bytes of text, limit %d", size, maxKitText)
	}
	data, err := json.Marshal(events.Event{Type: events.TypeApprovalRequested, Data: p})
	if err != nil {
		t.Fatal(err)
	}
	if len(data) >= 1<<20 {
		t.Errorf("the approval event has %d bytes of JSON", len(data))
	}
	if !strings.Contains(p.Warning, fmt.Sprintf("%d more widenings", k.More)) {
		t.Errorf("warning %q", p.Warning)
	}
	if _, err := m.AnswerKit(p.ID, KitAnswer{Decision: policy.Deny}); err != nil {
		t.Fatal(err)
	}
	recvKit(t, ch)
}

// The kept volumes of a kit approval: clean text, a limit, an unknown size
// as -1, a warning, and a copy that does not share the list.
func TestKitRetainedVolumes(t *testing.T) {
	req := kitReq("box")
	bad := "evil\x1b[2J\u202e\n\xff"
	for i := range MaxKitVolumes + 4 {
		req.Kit.Retained = append(req.Kit.Retained, KitVolume{
			Name:      fmt.Sprintf("v%d%s", i, bad),
			Path:      fmt.Sprintf("/data/%d%s%s", i, bad, strings.Repeat("p", 2*maxKitDetail)),
			UsedBytes: int64(i) - 2,
		})
	}
	m := newTestManager(nil, nil, time.Minute)
	ch := askKitAsync(m, context.Background(), req)
	p := waitPending(t, m, 1)[0]
	kept := p.Kit.Retained
	if len(kept) != MaxKitVolumes {
		t.Fatalf("%d kept volumes, want %d", len(kept), MaxKitVolumes)
	}
	if kept[0].UsedBytes != -1 || kept[1].UsedBytes != -1 || kept[2].UsedBytes != 0 || kept[5].UsedBytes != 3 {
		t.Errorf("sizes %d %d %d %d", kept[0].UsedBytes, kept[1].UsedBytes, kept[2].UsedBytes, kept[5].UsedBytes)
	}
	for _, v := range kept {
		for _, s := range []string{v.Name, v.Path} {
			if !utf8.ValidString(s) || strings.ContainsAny(s, "\x1b\n\u202e") {
				t.Fatalf("text %q is not clean", s)
			}
		}
		if len(v.Path) > maxKitDetail+3 || len(v.Name) > maxKitName+3 {
			t.Fatalf("volume %q of %d bytes", v.Name, len(v.Path))
		}
	}
	if !strings.Contains(p.Warning, "kept volumes") {
		t.Errorf("warning %q", p.Warning)
	}
	p.Kit.Retained[0].Path = "changed"
	if m.List()[0].Kit.Retained[0].Path == "changed" {
		t.Error("the approval shares its kept volumes")
	}
	data, err := json.Marshal(p)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), `"retained_volumes":[{"name":"v0`) || !strings.Contains(string(data), `"used_bytes":-1`) {
		t.Errorf("JSON of the approval %.300s", data)
	}
	if _, err := m.AnswerKit(p.ID, KitAnswer{Decision: policy.Deny}); err != nil {
		t.Fatal(err)
	}
	recvKit(t, ch)

	// Without kept volumes, no warning about them and no JSON field.
	ch = askKitAsync(m, context.Background(), kitReq("box"))
	p = waitPending(t, m, 1)[0]
	if strings.Contains(p.Warning, "kept volumes") {
		t.Errorf("warning %q", p.Warning)
	}
	if data, _ := json.Marshal(p); strings.Contains(string(data), "retained_volumes") {
		t.Errorf("JSON of the approval has kept volumes: %.300s", data)
	}
	if _, err := m.AnswerKit(p.ID, KitAnswer{Decision: policy.Deny}); err != nil {
		t.Fatal(err)
	}
	recvKit(t, ch)
}

// The kept volumes count in the size limit of the text.
func TestKitRetainedBudget(t *testing.T) {
	k := cleanKit(&KitRequest{
		Identity: strings.Repeat("i", maxKitIdentity),
		Refs:     slices.Repeat([]string{strings.Repeat("r", maxKitDetail)}, MaxKitRefs),
		Retained: slices.Repeat([]KitVolume{{Name: strings.Repeat("n", maxKitName), Path: strings.Repeat("/", maxKitDetail)}}, MaxKitVolumes),
	})
	size := len(k.Identity)
	for _, r := range k.Refs {
		size += len(r)
	}
	for _, v := range k.Retained {
		size += len(v.Name) + len(v.Path)
	}
	if size > maxKitText {
		t.Errorf("%d bytes of text, limit %d", size, maxKitText)
	}
}

// A copy of a kit approval does not share its lists.
func TestKitPendingCopy(t *testing.T) {
	m := newTestManager(nil, nil, time.Minute)
	req := kitReq("box")
	ch := askKitAsync(m, context.Background(), req)
	p := waitPending(t, m, 1)[0]
	req.Kit.Widenings[0].Detail = "changed"
	p.Kit.Widenings[0].Detail = "changed"
	p.Kit.Refs[0] = "changed"
	again := m.List()[0]
	if again.Kit.Widenings[0].Detail != "api.example.com" || again.Kit.Refs[0] != "example.com/kits/agent:1" {
		t.Errorf("the approval shares its lists: %+v", again.Kit)
	}
	if _, err := m.AnswerKit(p.ID, KitAnswer{Decision: policy.Deny}); err != nil {
		t.Fatal(err)
	}
	recvKit(t, ch)
}

func TestCleanKitText(t *testing.T) {
	for _, c := range []struct {
		in   string
		max  int
		want string
	}{
		{"plain", 10, "plain"},
		{"a\tb\nc", 10, "a?b?c"},
		{"\u202eabc\u2066", 10, "?abc?"},
		{"\xff\xfe", 10, "??"},
		{"abcdef", 3, "abc..."},
		{"üüü", 5, "üü..."},
		{"", 5, ""},
	} {
		if got := cleanKitText(c.in, c.max); got != c.want {
			t.Errorf("cleanKitText(%q, %d) = %q, want %q", c.in, c.max, got, c.want)
		}
	}
}

func FuzzKitText(f *testing.F) {
	f.Add("example.com/kits/agent", "network.runtime.allow", "api.example.com", "port@1")
	f.Add("\u202e\x1b[31m", "\n", "\xff", "com.docker.sandbox/port@1")
	f.Add("kit", "kind", "detail", "0com.docker.sandbox/")
	f.Add("kit", "kind", "detail", "com.docker.sandbox/com.docker.sandbox/port@1")
	f.Fuzz(func(t *testing.T, identity, kind, detail, typ string) {
		k := cleanKit(&KitRequest{
			Identity:  identity,
			Widenings: []KitWidening{{Kind: kind, Type: typ, Detail: detail, Warning: detail}},
			Optional:  []KitCapability{{Type: typ, Name: detail, Description: detail}},
			Refs:      []string{identity},
			Retained:  []KitVolume{{Name: kind, Path: detail, UsedBytes: int64(len(detail)) - 2}},
		})
		if len(k.Retained) != 1 || k.Retained[0].UsedBytes < -1 {
			t.Fatalf("kept volumes %+v", k.Retained)
		}
		for _, s := range []string{k.Identity, k.Widenings[0].Kind, k.Widenings[0].Detail, k.Optional[0].Type, k.Optional[0].Description, k.Refs[0], k.Retained[0].Name, k.Retained[0].Path} {
			if !utf8.ValidString(s) {
				t.Fatalf("%q is not valid UTF-8", s)
			}
			for _, r := range s {
				if r < 0x20 || r == 0x7f || r >= 0x80 && r < 0xa0 || r == ' ' || r == ' ' || r >= '‪' && r <= '‮' || r >= '⁦' && r <= '⁩' {
					t.Fatalf("%q has the character %U", s, r)
				}
			}
		}
		if len(k.Identity) > maxKitIdentity+3 || len(k.Widenings[0].Detail) > maxKitDetail+3 {
			t.Fatal("a text is too long")
		}
		// A reject list takes only an optional type of the approval, and
		// gives it without the namespace in front. The same text at another
		// place in the type stays.
		types, err := kitRejectTypes(k, []string{typ})
		if want := strings.TrimPrefix(k.Optional[0].Type, kitNamespace); err == nil && !slices.Equal(types, []string{want}) {
			t.Fatalf("reject types %q, want %q", types, want)
		}
		if err != nil && !utf8.ValidString(err.Error()) {
			t.Fatalf("error %q", err)
		}
	})
}
