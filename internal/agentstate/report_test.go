package agentstate

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestCleanMessage(t *testing.T) {
	for in, want := range map[string]string{
		"":                                   "",
		"  \n\t\n  All done.  \nMore":        "All done.",
		"a\x1b[31mb\x07c":                    "a [31mb c",
		"user\u202egnp.exe\u2066 x":          "user gnp.exe x",
		"bad\xff\xfeutf":                     "bad utf",
		"zero\u200bwidth\u00a0space":         "zero width space",
		strings.Repeat("é", 200):             strings.Repeat("é", 200),
		strings.Repeat("é", 201):             strings.Repeat("é", 197) + "...",
		strings.Repeat("a", 196) + " bcdef":  strings.Repeat("a", 196) + "...",
		strings.Repeat("\x00", 100000) + "a": "",
	} {
		if got := CleanMessage(in); got != want {
			t.Errorf("CleanMessage(%.40q) = %q, want %q", in, got, want)
		}
	}
}

func FuzzCleanMessage(f *testing.F) {
	f.Add("a\x1b[31m\nb")
	f.Add(strings.Repeat("a", 196) + " bcdef")
	f.Fuzz(func(t *testing.T, s string) {
		checkClean(t, CleanMessage(s))
		checkClean(t, CleanMessage(answerMessage(s)))
	})
}

func TestParseHook(t *testing.T) {
	tests := []struct {
		name, event, payload string
		want                 Event // "" is no report
		message              string
		late                 bool
	}{
		{"start", "SessionStart", `{"source":"startup"}`, EventStart, "", false},
		{"compact", "SessionStart", `{"source":"compact"}`, "", "", false},
		{"prompt", "UserPromptSubmit", `{"prompt":"secret"}`, EventPrompt, "", false},
		{"prompt of Gemini", "BeforeAgent", `{"prompt":"secret"}`, EventPrompt, "", false},
		{"permission", "PermissionRequest", `{"tool_name":"Bash","tool_input":{"command":"curl -H secret"}}`, EventPermission, "Permission to use Bash", false},
		{"question tool", "PermissionRequest", `{"tool_name":"AskUserQuestion","tool_input":{"questions":[{"question":"Which one?"}]}}`, EventQuestion, "Which one?", false},
		{"question", "PreToolUse", `{"tool_name":"AskUserQuestion","tool_input":{"questions":[{"question":"Which one?"}]}}`, EventQuestion, "Which one?", false},
		{"plan", "PreToolUse", `{"tool_name":"ExitPlanMode","tool_input":{"plan":"# Plan"}}`, EventQuestion, "The plan is ready for your review", false},
		{"other tool", "PreToolUse", `{"tool_name":"Bash"}`, "", "", false},
		{"late permission", "Notification", `{"notification_type":"permission_prompt","message":"Claude needs your permission"}`, EventPermission, "Claude needs your permission", true},
		{"permission of Gemini", "Notification", `{"notification_type":"ToolPermission","message":"Tool wants to run"}`, EventPermission, "Tool wants to run", true},
		{"dialog", "Notification", `{"notification_type":"agent_needs_input","message":"Auto mode can't check actions and needs your choice"}`, EventQuestion, "Auto mode can't check actions and needs your choice", true},
		{"dialog for a permission", "Notification", `{"notification_type":"agent_needs_input","message":"A message needs your approval"}`, EventPermission, "A message needs your approval", true},
		{"idle", "Notification", `{"notification_type":"idle_prompt","message":"Claude is waiting for your input"}`, EventIdle, "", false},
		{"other notification", "Notification", `{"notification_type":"auth_success"}`, "", "", false},
		{"notification with no type", "Notification", `{"message":"Hi"}`, "", "", false},
		{"stop", "Stop", `{"last_assistant_message":"\n## **Fixed** the ` + "`parser`" + `.\n\nDetails"}`, EventStop, "Fixed the parser.", false},
		{"stop with a server", "Stop", `{"last_assistant_message":"Up.","background_tasks":[{"type":"shell"}]}`, EventStop, "Up.", false},
		{"stop with a subagent", "Stop", `{"last_assistant_message":"Up.","background_tasks":[{"type":"shell"},{"type":"subagent"}]}`, EventBackground, "", false},
		{"stop of Gemini", "AfterAgent", `{"prompt_response":"Done."}`, EventStop, "Done.", false},
		{"stop of Docker Agent", "stop", `{"stop_response":"Done."}`, EventStop, "Done.", false},
		{"stop with null", "Stop", `{"last_assistant_message":null}`, EventStop, "", false},
		{"stop with a wrong type", "Stop", `{"background_tasks":7,"last_assistant_message":"Done."}`, EventStop, "Done.", false},
		{"stop with no JSON", "Stop", `<html>`, EventStop, "", false},
		{"error", "StopFailure", `{"error":"rate_limit","last_assistant_message":"API Error: Rate limit reached"}`, EventFail, "API Error: Rate limit reached", false},
		{"error with only a type", "StopFailure", `{"error":"server_error"}`, EventFail, "server error", false},
		{"error of Copilot", "ErrorOccurred", `{"error":{"message":"No network"},"recoverable":false}`, EventFail, "No network", false},
		{"error that goes away", "ErrorOccurred", `{"error":{"message":"No network"},"recoverable":true}`, "", "", false},
		{"interrupt", "Interrupt", `{"source":"user"}`, EventInterrupt, "", false},
		{"end", "SessionEnd", `{"reason":"other"}`, EventEnd, "", false},
		{"unknown", "PreCompact", `{}`, "", "", false},
	}
	for _, tt := range tests {
		r, ok := ParseHook(tt.event, []byte(tt.payload))
		if ok != (tt.want != "") || r.Event != tt.want || r.Message != tt.message || r.Late != tt.late {
			t.Errorf("%s: the report is %+v, %v; want the event %q with the message %q", tt.name, r, ok, tt.want, tt.message)
		}
		if ok && r.Check() != nil {
			t.Errorf("%s: the report is not valid: %v", tt.name, r.Check())
		}
	}
}

// TestParseHookFlags: what the hooks of Sandpit do not know for sure.
func TestParseHookFlags(t *testing.T) {
	for _, tt := range []struct {
		event, payload  string
		pending, single bool
		message         string
	}{
		{"PermissionRequest", `{"tool_name":"Bash"}`, true, false, "Permission to use Bash"},
		{"permission_request", `{"tool_name":"shell"}`, false, false, "Permission to use shell"},
		{"permission.asked", `{"tool_name":"bash"}`, false, false, "Permission to use bash"},
		{"Notification", `{"notification_type":"permission_prompt","message":"Claude needs you"}`, false, false, "Claude needs you"},
		{"PreToolUse", `{"tool_name":"ExitPlanMode"}`, false, true, "The plan is ready for your review"},
		{"PermissionRequest", `{"tool_name":"ExitPlanMode"}`, false, true, "The plan is ready for your review"},
		{"PreToolUse", `{"tool_name":"AskUserQuestion","tool_input":{"questions":[{"question":"A?"},{"question":"B?"}]}}`, false, false, "A?"},
		{"Stop", `{"last_assistant_message":"Up."}`, true, false, "Up."},
		{"Stop", `{"last_assistant_message":"Up.","background_tasks":[{"type":"shell","status":"completed"}]}`, true, false, "Up."},
		{"Stop", `{"last_assistant_message":"Up.","background_tasks":[{"type":"shell","status":"running"}]}`, true, false, "A command still runs in the background. Up."},
		{"Stop", `{"background_tasks":[{"type":"shell","status":"running"}]}`, true, false, "A command still runs in the background."},
		{"StopFailure", `{"error":"server_error"}`, false, false, "server error"},
	} {
		r, ok := ParseHook(tt.event, []byte(tt.payload))
		if !ok || r.Pending != tt.pending || r.Single != tt.single || r.Message != tt.message {
			t.Errorf("%s %s: the report is %+v, %v; want pending %v, single %v and the message %q", tt.event, tt.payload, r, ok, tt.pending, tt.single, tt.message)
		}
	}
}

// TestParseHookKey: the permission request and the end of the tool call
// have the same key.
func TestParseHookKey(t *testing.T) {
	key := func(event, payload string) string {
		r, _ := ParseHook(event, []byte(payload))
		return r.Key
	}
	ask := key("PermissionRequest", `{"tool_name":"Bash","tool_input":{"command":"ls","timeout":10000000000000001,"description":"List"}}`)
	end := key("PostToolUse", `{"tool_name":"Bash","tool_input":{ "timeout":10000000000000001, "command":"ls"},"tool_response":{}}`)
	if ask == "" || ask != end {
		t.Errorf("the keys of one tool call are %q and %q", ask, end)
	}
	for _, other := range []string{
		`{"tool_name":"Bash","tool_input":{"command":"ls","timeout":10000000000000002}}`,
		`{"tool_name":"Shell","tool_input":{"command":"ls","timeout":10000000000000001}}`,
	} {
		if key("PostToolUse", other) == ask {
			t.Errorf("the key of %s is the key of another tool call", other)
		}
	}
	if k := key("PostToolUse", `{"tool_name":"Bash"}`); k != "" {
		t.Errorf("a tool call with no input has the key %q", k)
	}
}

func TestReportCheck(t *testing.T) {
	for _, r := range []Report{
		{},
		{Event: "explode"},
		{Event: EventTool, Key: strings.Repeat("a", maxKey+1)},
		{Event: EventTool, Key: "../x"},
		{Event: EventStop, At: -1},
	} {
		if r.Check() == nil {
			t.Errorf("the report %+v is valid", r)
		}
	}
	r := Report{Event: EventStop, Message: "a\x1b]9;b\x07"}
	if err := r.Check(); err != nil || r.Message != "a ]9;b" {
		t.Errorf("the message is %q, %v", r.Message, err)
	}
}

func FuzzParseHook(f *testing.F) {
	f.Add("Stop", []byte(`{"last_assistant_message":"a","background_tasks":[{"type":"subagent"}]}`))
	f.Add("PermissionRequest", []byte(`{"tool_name":"Bash","tool_input":{"command":"ls"}}`))
	f.Add("Stop", []byte(`{"last_assistant_message":"a","background_tasks":[{"type":"shell","status":"running"}]}`))
	f.Add("PreToolUse", []byte(`{"tool_name":"AskUserQuestion","tool_input":{"questions":[{"question":"a"}]}}`))
	f.Add("StopFailure", []byte(`{"error":{"message":"x"}}`))
	f.Fuzz(func(t *testing.T, event string, payload []byte) {
		r, ok := ParseHook(event, payload)
		if !ok {
			return
		}
		msg := r.Message
		if err := r.Check(); err != nil || r.Message != msg {
			t.Fatalf("the report %+v is not valid: %v", r, err)
		}
		checkClean(t, r.Message)
		if b, err := json.Marshal(r); err != nil || len(b) > MaxReport {
			t.Fatalf("the report has %d bytes: %v", len(b), err)
		}
	})
}

func TestStates(t *testing.T) {
	ranks := map[int]State{}
	for _, s := range States() {
		if !s.Valid() || s.Label() == "" {
			t.Errorf("the state %q has no label", s)
		}
		if other, ok := ranks[s.Rank()]; ok {
			t.Errorf("the states %s and %s have the same place", s, other)
		}
		ranks[s.Rank()] = s
	}
	if State("x").Valid() || State("x").Label() != "" || Source("x").Valid() {
		t.Error("an unknown state is valid")
	}
}
