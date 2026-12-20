package guestproto

import (
	"encoding/json"
	"reflect"
	"slices"
	"strings"
	"testing"
)

// validKitSessions returns session verbs that Validate takes.
func validKitSessions() *KitSessions {
	return &KitSessions{
		Launch:   []string{"agent", "--yes"},
		Prompt:   []string{"-p", KitPromptPlaceholder},
		Resume:   []string{"--resume", KitSessionIDPlaceholder, KitPromptPlaceholder},
		Continue: []string{"--continue", KitPromptPlaceholder},
		List:     []string{"sh", "-c", "agent list"},
		Interactive: &KitInteractiveSessions{
			Launch:   []string{"agent"},
			Prompt:   []string{KitPromptPlaceholder},
			Continue: []string{},
			New:      []string{},
		},
		ACP: []KitACP{{Agent: KitDefaultNamespace + "agent", Command: []string{"agent-acp"}, Env: map[string]string{"ACP_SECRET_NAME": "value"}, ProtocolVersion: 1}},
	}
}

// TestKitSessionsJSON checks that an empty interactive tail stays an
// empty tail, and that a missing one stays nil.
func TestKitSessionsJSON(t *testing.T) {
	kc := &KitConfig{Sessions: validKitSessions()}
	b, err := json.Marshal(kc)
	if err != nil {
		t.Fatal(err)
	}
	var back KitConfig
	if err := json.Unmarshal(b, &back); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(back.Sessions, kc.Sessions) {
		t.Errorf("round trip %+v, want %+v", back.Sessions, kc.Sessions)
	}
	in := back.Sessions.Interactive
	if in.Continue == nil || in.New == nil || in.Resume != nil || in.Picker != nil {
		t.Errorf("interactive tails %+v", in)
	}
	if !strings.Contains(string(b), `"continue":[]`) {
		t.Errorf("JSON %s has no empty continue tail", b)
	}
	// A config with no sessions has no sessions field.
	b, _ = json.Marshal(&KitConfig{})
	if strings.Contains(string(b), "sessions") {
		t.Errorf("JSON %s", b)
	}
}

func TestKitSessionsValidate(t *testing.T) {
	if err := (&KitConfig{Sessions: validKitSessions()}).Validate(); err != nil {
		t.Fatalf("valid sessions: %v", err)
	}
	long := strings.Repeat("a", maxKitArg+1)
	tests := []struct {
		name string
		edit func(s *KitSessions)
		want string
	}{
		{"tail with no launch", func(s *KitSessions) { s.Launch = nil }, "sessions.launch is empty"},
		{"empty launch program", func(s *KitSessions) { s.Launch = []string{""} }, "sessions.launch is empty"},
		{"NUL in tail", func(s *KitSessions) { s.Prompt = []string{"a\x00b"} }, "sessions.prompt: argument 0"},
		{"long argument", func(s *KitSessions) { s.Resume = []string{long} }, "sessions.resume: argument 0"},
		{"empty list program", func(s *KitSessions) { s.List = []string{"", "x"} }, "sessions.list is empty"},
		{"NUL in interactive tail", func(s *KitSessions) { s.Interactive.New = []string{"\x00"} }, "sessions.interactive.new"},
		{"interactive empty program", func(s *KitSessions) { s.Interactive.Launch = []string{""} }, "sessions.interactive.launch has an empty first argument"},
		{"interactive tail with no program", func(s *KitSessions) {
			s.Interactive.Launch = nil
			s.Interactive.Picker = []string{""}
		}, "sessions.interactive.picker has no command"},
		{"ACP with no name", func(s *KitSessions) { s.ACP[0].Agent = "" }, "ACP agent 0: the agent name"},
		{"ACP name with control", func(s *KitSessions) { s.ACP[0].Agent = "a\x1bb" }, "ACP agent 0: the agent name"},
		{"ACP name with space", func(s *KitSessions) { s.ACP[0].Agent = "a b" }, "ACP agent 0: the agent name"},
		{"ACP with no command", func(s *KitSessions) { s.ACP[0].Command = nil }, "ACP agent 0: the command is empty"},
		{"ACP version", func(s *KitSessions) { s.ACP[0].ProtocolVersion = 0 }, "protocol version"},
		{"ACP env name", func(s *KitSessions) { s.ACP[0].Env = map[string]string{"A-B": "x"} }, "variable name that is not valid"},
		{"ACP env NUL", func(s *KitSessions) { s.ACP[0].Env = map[string]string{"A": "secret\x00"} }, "NUL byte"},
		{"ACP twice", func(s *KitSessions) { s.ACP = append(s.ACP, s.ACP[0]) }, "ACP agent 1 has the name of ACP agent 0"},
		{"too many ACP agents", func(s *KitSessions) {
			for i := range MaxKitACP {
				s.ACP = append(s.ACP, KitACP{Agent: "a" + strings.Repeat("x", i), Command: []string{"x"}, ProtocolVersion: 1})
			}
		}, "ACP agents; the limit is"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := validKitSessions()
			tt.edit(s)
			err := (&KitConfig{Sessions: s}).Validate()
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("error %v, want %q", err, tt.want)
			}
			if strings.Contains(err.Error(), "secret") || strings.Contains(err.Error(), "agent list") {
				t.Errorf("the error quotes a value: %v", err)
			}
		})
	}
	// Sessions with only a list or only ACP agents need no launch
	// command.
	for _, s := range []*KitSessions{
		{List: []string{"ls"}},
		{ACP: []KitACP{{Agent: "x", Command: []string{"x"}, ProtocolVersion: 3}}},
		{Interactive: &KitInteractiveSessions{New: []string{}}},
	} {
		if err := (&KitConfig{Sessions: s}).Validate(); err != nil {
			t.Errorf("%+v: %v", s, err)
		}
	}
}

func TestKitSessionsVerbs(t *testing.T) {
	var nilSessions *KitSessions
	if v := nilSessions.Verbs(); v != nil {
		t.Errorf("nil verbs %q", v)
	}
	want := []string{"prompt", "resume", "continue", "list", "acp", "--interactive prompt", "--interactive continue", "new"}
	if v := validKitSessions().Verbs(); !slices.Equal(v, want) {
		t.Errorf("verbs %q, want %q", v, want)
	}
	s := &KitSessions{Interactive: &KitInteractiveSessions{Picker: []string{"--pick"}}}
	if v := s.Verbs(); !slices.Equal(v, []string{"new", "picker"}) {
		t.Errorf("verbs %q", v)
	}
}

func TestKitACPNames(t *testing.T) {
	a := KitACP{Agent: KitDefaultNamespace + "my-agent"}
	if a.ShortName() != "my-agent" || !a.Matches("my-agent") || !a.Matches(KitDefaultNamespace+"my-agent") || a.Matches("") || a.Matches("other") {
		t.Errorf("default namespace: %q", a.ShortName())
	}
	b := KitACP{Agent: "example.com/agent"}
	if b.ShortName() != "example.com/agent" || !b.Matches("example.com/agent") || b.Matches("agent") {
		t.Errorf("other namespace: %q", b.ShortName())
	}
}
