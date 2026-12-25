package agentstate

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"slices"
	"strings"
)

// Event is what a hook of an agent program tells.
type Event string

// The events of a Report.
const (
	// EventStart: a session of the agent program started or was cleared.
	EventStart Event = "start"
	// EventPrompt: the user gave a task.
	EventPrompt Event = "prompt"
	// EventTool: a tool of the agent ran. It ends a wait for this tool.
	EventTool Event = "tool"
	// EventAnswer: the user answered a question or a permission request.
	EventAnswer Event = "answer"
	// EventPermission: the agent waits for a permission.
	EventPermission Event = "permission"
	// EventQuestion: the agent waits for an answer.
	EventQuestion Event = "question"
	// EventStop: the agent completed its task.
	EventStop Event = "stop"
	// EventBackground: the turn ended, but a part of the task still runs
	// in the background and starts the agent again.
	EventBackground Event = "background"
	// EventFail: an error stopped the task.
	EventFail Event = "fail"
	// EventInterrupt: the user stopped the task.
	EventInterrupt Event = "interrupt"
	// EventIdle: the agent waits for the next task.
	EventIdle Event = "idle"
	// EventEnd: the session of the agent program ended.
	EventEnd Event = "end"
)

// Valid tells if e is an event of this package.
func (e Event) Valid() bool {
	switch e {
	case EventStart, EventPrompt, EventTool, EventAnswer, EventPermission, EventQuestion, EventStop,
		EventBackground, EventFail, EventInterrupt, EventIdle, EventEnd:
		return true
	}
	return false
}

// Report is one message of a hook to the guest agent.
type Report struct {
	Event Event `json:"event"`
	// Message is a short text for the user.
	Message string `json:"message,omitempty"`
	// Key names the tool call of EventPermission, EventQuestion and
	// EventTool. The end of another tool call does not end a wait.
	Key string `json:"key,omitempty"`
	// Late tells that the agent program sent the event some seconds after
	// the wait started. A late event does not change the type of a wait
	// that is sure.
	Late bool `json:"late,omitempty"`
	// Unsure tells that the agent program waits, but did not tell the type
	// of the wait. A late EventPermission can correct it.
	Unsure bool `json:"unsure,omitempty"`
	// Pending tells that other hooks can still change the event. A hook of
	// the user can allow the tool call of EventPermission, so that the
	// agent does not wait. It can also send the agent back to work after
	// EventStop. No hook tells this.
	Pending bool `json:"pending,omitempty"`
	// Single tells that the first answer ends the wait of EventQuestion.
	// Other dialogs can have more than one question.
	Single bool `json:"single,omitempty"`
	// At is the monotonic time of the guest when the hook started, in
	// nanoseconds. The guest agent ignores a report that is older than
	// the last one. 0 means that the time is not known.
	At int64 `json:"at,omitempty"`
}

const (
	// MaxReport is the largest size of a Report as JSON.
	MaxReport = 4 << 10
	// MaxHookPayload is the largest JSON of a hook that ParseHook reads.
	// The payload can hold the full answer of the agent and the input of
	// a tool.
	MaxHookPayload = 8 << 20
	// maxKey is the length of Report.Key.
	maxKey = 32
)

// Check checks a report that comes from a guest program. It cleans the
// message.
func (r *Report) Check() error {
	if !r.Event.Valid() {
		return errors.New("the event is not known")
	}
	if len(r.Key) > maxKey {
		return errors.New("the key of the tool call is too long")
	}
	for i := range len(r.Key) {
		if c := r.Key[i]; !('0' <= c && c <= '9' || 'a' <= c && c <= 'f') {
			return errors.New("the key of the tool call is not hexadecimal")
		}
	}
	if r.At < 0 {
		return errors.New("the time is negative")
	}
	r.Message = CleanMessage(r.Message)
	return nil
}

// hookPayload has the fields that Sandpit reads from the JSON of a hook.
// The agent programs use the same names for most fields.
type hookPayload struct {
	Source               string           `json:"source"`
	ToolName             string           `json:"tool_name"`
	ToolInput            json.RawMessage  `json:"tool_input"`
	NotificationType     string           `json:"notification_type"`
	Message              string           `json:"message"`
	LastAssistantMessage string           `json:"last_assistant_message"`
	PromptResponse       string           `json:"prompt_response"`
	StopResponse         string           `json:"stop_response"`
	AssistantResponse    string           `json:"assistant_response"`
	NotificationMessage  string           `json:"notification_message"`
	Error                json.RawMessage  `json:"error"`
	Recoverable          *bool            `json:"recoverable"`
	BackgroundTasks      []backgroundTask `json:"background_tasks"`
}

// backgroundTask is a part of the work of Claude Code that still runs when
// its turn ends.
type backgroundTask struct {
	Type   string `json:"type"`
	Status string `json:"status"`
}

// questionTools are the tools that ask the user a question. A permission
// request for such a tool is a question.
var questionTools = []string{"AskUserQuestion", "ExitPlanMode", "ask_user", "exit_plan_mode", "request_user_input"}

// backgroundTasks are the types of the background tasks of Claude Code
// that are a part of the work of the agent. A shell or a monitor is not:
// a development server can run for the full session.
var backgroundTasks = []string{"subagent", "workflow", "teammate", "cloud session", "MCP task"}

// backgroundMessage starts the message of an agent that finished while one
// of its commands runs.
const backgroundMessage = "A command still runs in the background."

// ParseHook makes a Report from a hook call of an agent program. event is
// the name of the hook, for example "Stop", and payload is the JSON that
// the hook got. The names of the hooks of the agent programs do not
// overlap with different meanings, so ParseHook does not need the name of
// the program. ok is false when the call tells nothing about the state. A
// payload that is not JSON gives a report with no message.
func ParseHook(event string, payload []byte) (r Report, ok bool) {
	var p hookPayload
	if len(payload) <= MaxHookPayload {
		// A field of another type stays empty, and the others are good.
		var te *json.UnmarshalTypeError
		if err := json.Unmarshal(payload, &p); err != nil && !errors.As(err, &te) {
			p = hookPayload{}
		}
	}
	switch event {
	case "SessionStart", "session_start":
		if p.Source == "compact" || p.Source == "fork" {
			return Report{}, false
		}
		r.Event = EventStart
	case "UserPromptSubmit", "BeforeAgent", "user_prompt_submit", "user_steering_messages_submit", "user_followup_submit":
		r.Event = EventPrompt
	case "PostToolUse", "PostToolUseFailure", "AfterTool", "post_tool_use":
		r.Event, r.Key = EventTool, toolKey(p)
	case "PreToolUse":
		// Sandpit has this hook only for the tools that ask the user.
		if !slices.Contains(questionTools, p.ToolName) {
			return Report{}, false
		}
		r.Event, r.Key, r.Message, r.Single = EventQuestion, toolKey(p), questionMessage(p), isPlan(p.ToolName)
	case "PermissionRequest", "permission_request":
		if slices.Contains(questionTools, p.ToolName) {
			r.Event, r.Message, r.Single = EventQuestion, questionMessage(p), isPlan(p.ToolName)
		} else {
			// Docker Agent has another name for the event. It does not
			// tell later that it still waits, so the report is sure.
			r.Event, r.Message, r.Pending = EventPermission, permissionMessage(p.ToolName), event == "PermissionRequest"
		}
		r.Key = toolKey(p)
	case "permission.asked":
		// The plug-in for OpenCode, which asks only when it must.
		r.Event, r.Message = EventPermission, permissionMessage(p.ToolName)
	case "Elicitation":
		r.Event, r.Message = EventQuestion, p.Message
	case "ElicitationResult":
		r.Event = EventAnswer
	case "Notification", "notification":
		return parseNotification(p)
	case "on_user_input":
		r.Event = EventQuestion
	case "Stop", "AfterAgent", "stop":
		for _, t := range p.BackgroundTasks {
			if slices.Contains(backgroundTasks, t.Type) {
				return Report{Event: EventBackground}, true
			}
		}
		r.Event, r.Pending = EventStop, true
		for _, s := range []string{p.LastAssistantMessage, p.PromptResponse, p.StopResponse, p.AssistantResponse} {
			if r.Message = answerMessage(s); r.Message != "" {
				break
			}
		}
		if slices.ContainsFunc(p.BackgroundTasks, func(t backgroundTask) bool { return t.Status == "running" }) {
			r.Message = strings.TrimSpace(backgroundMessage + " " + r.Message)
		}
	case "StopFailure", "ErrorOccurred", "on_error":
		if p.Recoverable != nil && *p.Recoverable {
			return Report{}, false
		}
		r.Event, r.Message = EventFail, errorMessage(p)
	case "Interrupt":
		r.Event = EventInterrupt
	case "SessionEnd", "session_end":
		r.Event = EventEnd
	default:
		return Report{}, false
	}
	r.Message = CleanMessage(r.Message)
	return r, true
}

func parseNotification(p hookPayload) (Report, bool) {
	r := Report{Message: CleanMessage(p.Message), Late: true}
	switch p.NotificationType {
	case "permission_prompt", "ToolPermission":
		r.Event = EventPermission
	case "elicitation_dialog", "elicitation_url_dialog", "quota_auto_resume_stale":
		r.Event = EventQuestion
	case "agent_needs_input":
		// Claude Code sends it for its other dialogs. Some of them ask for
		// a permission, and it has no PermissionRequest hook for them.
		r.Event, r.Unsure = EventQuestion, true
		if s, sure := classify(r.Message); sure && s == WaitingPermission {
			r.Event, r.Unsure = EventPermission, false
		}
	case "elicitation_complete", "elicitation_response":
		return Report{Event: EventAnswer}, true
	case "idle_prompt":
		return Report{Event: EventIdle}, true
	case "quota_auto_resume_fired":
		return Report{Event: EventPrompt}, true
	case "quota_auto_resume_disabled":
		r.Event = EventFail
	default:
		return Report{}, false
	}
	return r, true
}

// permissionMessage does not hold the input of the tool: a command can
// hold a secret, and the message goes to notifications and logs.
func permissionMessage(tool string) string {
	if tool = CleanMessage(tool); tool == "" {
		return ""
	}
	return "Permission to use " + tool
}

// isPlan tells if tool shows a plan and asks the user to accept it.
func isPlan(tool string) bool { return tool == "ExitPlanMode" || tool == "exit_plan_mode" }

func questionMessage(p hookPayload) string {
	if isPlan(p.ToolName) {
		return "The plan is ready for your review"
	}
	var in struct {
		Question  string `json:"question"`
		Questions []struct {
			Question string `json:"question"`
		} `json:"questions"`
	}
	_ = json.Unmarshal(p.ToolInput, &in)
	if len(in.Questions) > 0 {
		return in.Questions[0].Question
	}
	return in.Question
}

func errorMessage(p hookPayload) string {
	if s := answerMessage(p.LastAssistantMessage); s != "" {
		return s
	}
	if p.NotificationMessage != "" {
		return p.NotificationMessage
	}
	var s string
	if json.Unmarshal(p.Error, &s) == nil {
		return strings.ReplaceAll(s, "_", " ")
	}
	var e struct {
		Message string `json:"message"`
	}
	_ = json.Unmarshal(p.Error, &e)
	return e.Message
}

// toolKey is a hash of the name and the input of a tool call. The hooks
// for the permission request and for the end of the call have no common
// ID, but they have the same input.
func toolKey(p hookPayload) string {
	if p.ToolName == "" || len(p.ToolInput) == 0 {
		return ""
	}
	// The agent program can write the same object in another way. A round
	// trip through a map sorts the keys.
	dec := json.NewDecoder(bytes.NewReader(p.ToolInput))
	dec.UseNumber()
	var v any
	if dec.Decode(&v) != nil {
		return ""
	}
	if m, ok := v.(map[string]any); ok {
		// Codex adds the reason of the request to the input.
		delete(m, "description")
	}
	b, err := json.Marshal(v)
	if err != nil {
		return ""
	}
	h := sha256.New()
	h.Write([]byte(p.ToolName))
	h.Write([]byte{0})
	h.Write(b)
	return hex.EncodeToString(h.Sum(nil)[:maxKey/2])
}
