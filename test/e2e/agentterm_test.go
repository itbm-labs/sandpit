//go:build e2e

package e2e

import (
	"encoding/json"
	"fmt"
	"io"
	"math/rand/v2"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/creack/pty"
	"golang.org/x/term"

	"github.com/itbm-labs/sandpit/internal/agents"
	"github.com/itbm-labs/sandpit/internal/termmode"
	"github.com/itbm-labs/sandpit/pkg/api"
)

// terminalAgent is an agent of TestAgentSmokeTerminal, with the service that
// gets a made-up key and the API hosts that the modelAPI serves.
type terminalAgent struct {
	agent, service string
	hosts          []string
}

var terminalAgents = []terminalAgent{
	{"claude", "anthropic", []string{"api.anthropic.com"}},
	{"codex", "openai", []string{"api.openai.com"}},
	{"gemini", "google", []string{"generativelanguage.googleapis.com"}},
	{"opencode", "anthropic", []string{"api.anthropic.com", "api.openai.com", "generativelanguage.googleapis.com"}},
}

const (
	// agentReady is the time that an agent has to draw its first screen.
	// OpenCode installs a package at its start, and a slow computer needs
	// minutes for that.
	agentReady = 5 * time.Minute
	// agentQuiet is the time with no output that shows that an agent
	// completed its screen. After agentQuietMax, the test goes on: some
	// agents show an animation.
	agentQuiet    = 3 * time.Second
	agentQuietMax = 30 * time.Second
	// agentAnswer is the time from a task to its answer on the screen.
	agentAnswer = 3 * time.Minute
)

// TestAgentSmokeTerminal checks the first session of a user with the real
// agents, on the templates of SANDPIT_E2E_AGENT_TEMPLATES (see
// TestAgentSmoke). A fake of the model APIs answers the agents, so that they
// have a real conversation.
//
//   - sandpit run opens the agent at its input prompt: a task that the test
//     types goes to the model with no key press before it. A dialog of the
//     agent (a theme, a login, the trust of the folder) takes the keys, so
//     the task does not arrive.
//   - A detach leaves the modes of the terminal as they were.
//   - --agent-config gives the agent the instructions of the user.
//   - --continue goes on with the conversation after a stop of the sandbox.
//   - --prompt runs one task with a clean output and the exit code 0, and
//     --prompt with --continue goes on with that conversation.
//
// The name starts with TestAgentSmoke, so the workflows templates.yml and
// agents-latest.yml run the test with the smoke test, also on the newest
// version of each agent.
func TestAgentSmokeTerminal(t *testing.T) {
	m, err := parseTemplateRefs(os.Getenv("SANDPIT_E2E_AGENT_TEMPLATES"))
	if err != nil {
		t.Fatalf("SANDPIT_E2E_AGENT_TEMPLATES: %v", err)
	}
	if !slices.ContainsFunc(terminalAgents, func(a terminalAgent) bool { return m[a.agent] != "" }) {
		t.Skip("the test needs the real template of claude, codex, gemini or opencode: set SANDPIT_E2E_AGENT_TEMPLATES=AGENT=REF,...")
	}
	requireSuite(t)
	f := NewFakeNet(t)
	off := newOfflineProxy(t, f)
	d := NewDaemon(t, WithoutTemplate(), WithSettings(off.Settings()))
	allowPrivateAnswers(t, d)
	model := &modelAPI{reply: "fakereply" + f.Token}
	// With no catalogue, OpenCode uses the one in its binary.
	f.Handle(catalogueHost, http.NotFoundHandler())

	for _, a := range terminalAgents {
		t.Run(a.agent, func(t *testing.T) {
			ref := AgentTemplate(t, a.agent)
			for _, h := range a.hosts {
				f.Handle(h, model)
			}
			d.setSecret(t, a.service, fakeSecret(smokeSecretPrefix[a.service]))
			d.PullTemplateRef(t, ref)
			terminalSession(t, d, model, a.agent, ref)
		})
	}
}

// terminalSession runs the sessions of one agent.
func terminalSession(t *testing.T, d *Daemon, model *modelAPI, agent, ref string) {
	ag, ok := agents.Lookup(agent)
	if !ok || ag.UserConfig == nil {
		t.Fatalf("the agent %s has no user configuration", agent)
	}
	// A word with only letters, but not the letters n, q and y: an agent
	// shows and sends it as it is, and it answers no dialog.
	word := func(s string) string {
		const letters = "abcdefghijklmoprstuvwxz"
		for range 16 {
			s += string(letters[rand.IntN(len(letters))])
		}
		return s
	}
	rule := word("houserule")
	writeFile(t, filepath.Join(d.Home, filepath.FromSlash(ag.UserConfig.Instructions[0])), "House rule: "+rule+"\n")

	ws, name := NewWorkspace(t), UniqueName(agent)
	d.CleanupSandbox(t, name)
	tm := d.StartTerm(t, "run", agent, ws, "--template", ref, "--name", name, "--agent-config")
	tm.Expect("Press Ctrl-P Ctrl-Q to detach.", smokeTimeout)
	// The model gets the instructions of the user with the task.
	first := word("taska")
	tm.giveTask(t, model, first, rule)
	tm.detach(t)
	if s := d.Inspect(t, name).AgentSession; s == nil || !s.Running {
		t.Errorf("the agent does not run after the detach: %+v", s)
	}

	// The conversation goes on after a stop of the sandbox.
	d.MustRun(t, "stop", name)
	second := word("taskb")
	tm = d.StartTerm(t, "run", agent, ws, "--name", name, "--continue")
	tm.Expect("Press Ctrl-P Ctrl-Q to detach.", smokeTimeout)
	tm.giveTask(t, model, second, first)
	tm.detach(t)
	d.MustRun(t, "stop", name)

	// A task with no terminal.
	third, fourth := word("taskc"), word("taskd")
	prompt := func(want []string, args ...string) {
		t.Helper()
		r := d.RunWith(t, RunOptions{Timeout: smokeTimeout}, append([]string{"run", agent, ws, "--name", name, "--prompt"}, args...)...)
		if r.Code != 0 {
			t.Fatalf("--prompt: want the exit code 0: %s", r)
		}
		if err := model.answered(r.Stdout, want...); err != nil {
			t.Fatalf("--prompt: %v\n%s", err, r)
		}
		if strings.Contains(r.Stdout, "\x1b") {
			t.Errorf("the output of --prompt has control sequences: %q", r.Stdout)
		}
	}
	prompt([]string{third}, third)
	prompt([]string{third, fourth}, fourth, "--continue")
	if model.got(first, third) {
		t.Errorf("--prompt with no --continue went on with the earlier conversation")
	}
	if s := d.Inspect(t, name); s.State != api.SandboxStateRunning || s.AgentSession != nil && s.AgentSession.Running {
		t.Errorf("the sandbox is %s with the agent session %+v after --prompt, want no agent session", s.State, s.AgentSession)
	}
	d.MustRun(t, "stop", name)
}

// giveTask types a task at the input prompt of an agent, and waits until the
// screen shows the answer to a request with the task and the texts of with. It
// presses Enter only after the agent shows the task.
func (tm *Term) giveTask(t *testing.T, model *modelAPI, task string, with ...string) {
	t.Helper()
	// An agent turns on bracketed paste when it starts to read the keys, and
	// then it draws its screen.
	if err := PollErr(agentReady, func() error {
		if _, scr, ok := strings.Cut(tm.Output(), "\x1b[?2004h"); !ok || strings.TrimSpace(screenText(scr)) == "" {
			return fmt.Errorf("the agent did not draw its first screen")
		}
		return nil
	}); err != nil {
		t.Fatalf("%v\nscreen:\n%s", err, tail(screenText(tm.Output()), 4000))
	}
	mark := 0
	for try := 1; ; try++ {
		tm.waitQuiet()
		mark = len(tm.Output())
		tm.Send(task)
		err := tm.awaitScreen(mark, 20*time.Second, func(text string) error {
			if !strings.Contains(text, task) {
				return fmt.Errorf("the agent does not show the task that the test types: it is not at its input prompt")
			}
			return nil
		})
		if err == nil {
			break
		}
		// An agent on a slow computer can lose the keys that come before it
		// draws its screen. A dialog takes the keys each time.
		if try == 3 {
			t.Fatalf("%v\nscreen:\n%s", err, tail(screenText(tm.Output()), 4000))
		}
	}
	// An agent takes keys that come at once with the task for a paste.
	time.Sleep(time.Second)
	tm.Send("\r")
	want := append([]string{task}, with...)
	if err := tm.awaitScreen(mark, agentAnswer, func(text string) error {
		return model.answered(text, want...)
	}); err != nil {
		t.Fatalf("%v\nrequests at the model: %v\nscreen:\n%s", err, model.paths(), tail(screenText(tm.Output()), 4000))
	}
	tm.waitQuiet()
}

// awaitScreen waits until check returns nil for the text that the terminal got
// after mark, and returns the last error of check at the timeout. Some agents
// write only the characters that change, so a word can be there in parts. A
// new size of the terminal makes the agent draw its complete screen.
func (tm *Term) awaitScreen(mark int, timeout time.Duration, check func(text string) error) error {
	size, next := pty.Winsize{Rows: 40, Cols: 120}, time.Now().Add(4*time.Second)
	return PollErr(timeout, func() error {
		err := check(screenText(tm.Output()[mark:]))
		if err != nil && time.Now().After(next) {
			size.Cols, next = 239-size.Cols, time.Now().Add(8*time.Second)
			_ = pty.Setsize(tm.pty, &size)
		}
		return err
	})
}

// detach detaches from the agent, and checks that the modes of the terminal
// are as they were before the session.
func (tm *Term) detach(t *testing.T) {
	t.Helper()
	tm.Send(detachKeys)
	if code := tm.Wait(time.Minute); code != 0 {
		t.Fatalf("exit code %d after a detach; output:\n%q", code, tail(tm.Output(), 4000))
	}
	var modes termmode.Tracker
	_, _ = io.WriteString(&modes, tm.Output())
	if left := modes.Undo(); len(left) > 0 {
		t.Errorf("the detach left modes of the terminal on; to set them back, it needs %q", left)
	}
	// A new pseudo terminal has the state that this one had at its start.
	p, tty, err := pty.Open()
	if err != nil {
		t.Fatal(err)
	}
	defer p.Close()
	defer tty.Close()
	want, err := term.GetState(int(p.Fd()))
	if err != nil {
		t.Fatal(err)
	}
	got, err := term.GetState(int(tm.pty.Fd()))
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("the detach left the line settings of the terminal as %+v, want %+v", got, want)
	}
}

// waitQuiet waits until the terminal got no output for agentQuiet, or at most
// for agentQuietMax.
func (tm *Term) waitQuiet() {
	deadline := time.Now().Add(agentQuietMax)
	n, since := -1, time.Now()
	for time.Now().Before(deadline) {
		if got := len(tm.Output()); got != n {
			n, since = got, time.Now()
		} else if n > 0 && time.Since(since) >= agentQuiet {
			return
		}
		time.Sleep(100 * time.Millisecond)
	}
}

// escapeRE matches the control sequences of a terminal: OSC, DCS and APC
// strings, CSI sequences and the short sequences.
var escapeRE = regexp.MustCompile("\x1b[\\]P_^][^\x07\x1b]*(\x07|\x1b\\\\)|\x1b\\[[0-?]*[ -/]*[@-~]|\x1b[ -/]*[0-~]")

// spacesRE matches the spaces that an agent fills a line with.
var spacesRE = regexp.MustCompile(` {3,}`)

// screenText returns the text of terminal output with no control sequences.
// It is not a terminal: it has the text in the sequence of the output.
func screenText(s string) string {
	return spacesRE.ReplaceAllString(escapeRE.ReplaceAllString(s, ""), "  ")
}

// modelAPI is a fake of the APIs that the agents use for a model: the
// Messages API of Anthropic, the Responses API of OpenAI and the Gemini API.
// The answer to each request is another text (see answer). It keeps the bodies
// of the requests: an agent sends all the conversation each time.
type modelAPI struct {
	reply string

	mu     sync.Mutex
	bodies []string
	calls  []string
}

// answered returns nil when out has the answer to a request that had all the
// texts.
func (m *modelAPI) answered(out string, texts ...string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	err := fmt.Errorf("the model got no request with %q", texts)
	for i, b := range m.bodies {
		if slices.ContainsFunc(texts, func(s string) bool { return !strings.Contains(b, s) }) {
			continue
		}
		if strings.Contains(out, m.answer(i)) {
			return nil
		}
		err = fmt.Errorf("the model got %q, but the output does not have its answer", texts)
	}
	return err
}

// answer returns the answer to the request with the index i.
func (m *modelAPI) answer(i int) string { return fmt.Sprintf("%sr%dz", m.reply, i) }

// got tells that one request had all the texts.
func (m *modelAPI) got(texts ...string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return slices.ContainsFunc(m.bodies, func(b string) bool {
		return !slices.ContainsFunc(texts, func(s string) bool { return !strings.Contains(b, s) })
	})
}

// paths returns the method, the host and the path of the last requests.
func (m *modelAPI) paths() []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return slices.Clone(m.calls[max(0, len(m.calls)-30):])
}

type object = map[string]any

func (m *modelAPI) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(r.Body)
	if err != nil {
		http.Error(w, "cannot read the body", http.StatusBadRequest)
		return
	}
	m.mu.Lock()
	m.bodies = append(m.bodies, string(body))
	m.calls = append(m.calls, r.Method+" "+requestHost(r)+r.URL.Path)
	n := len(m.calls) - 1
	m.mu.Unlock()
	reply := m.answer(n)
	var req struct {
		Model  string `json:"model"`
		Stream bool   `json:"stream"`
	}
	_ = json.Unmarshal(body, &req)
	id := fmt.Sprintf("e2e_%d", n)
	switch p := r.URL.Path; {
	case r.Method != http.MethodPost:
		http.NotFound(w, r)
	case strings.HasSuffix(p, "/count_tokens"), strings.HasSuffix(p, "/input_tokens"):
		sendJSON(w, object{"input_tokens": 5})
	case strings.HasSuffix(p, ":countTokens"):
		sendJSON(w, object{"totalTokens": 5})
	case strings.HasSuffix(p, "/v1/messages"):
		sendMessage(w, id, req.Model, reply, req.Stream)
	case strings.HasSuffix(p, "/responses"):
		sendResponse(w, id, req.Model, reply)
	case strings.Contains(p, ":generateContent"), strings.Contains(p, ":streamGenerateContent"):
		answer := object{
			"candidates":    []object{{"content": object{"role": "model", "parts": []object{{"text": reply}}}, "finishReason": "STOP", "index": 0}},
			"usageMetadata": object{"promptTokenCount": 5, "candidatesTokenCount": 2, "totalTokenCount": 7},
			"modelVersion":  "gemini-e2e",
		}
		if strings.Contains(p, ":stream") {
			sendEvents(w, []modelEvent{{"", answer}})
			return
		}
		sendJSON(w, answer)
	default:
		http.NotFound(w, r)
	}
}

// sendMessage answers a request to the Messages API.
func sendMessage(w http.ResponseWriter, id, model, reply string, stream bool) {
	text := object{"type": "text", "text": reply}
	msg := object{
		"id": "msg_" + id, "type": "message", "role": "assistant", "model": model, "content": []object{},
		"stop_reason": nil, "stop_sequence": nil, "usage": object{"input_tokens": 5, "output_tokens": 1},
	}
	if !stream {
		msg["content"], msg["stop_reason"] = []object{text}, "end_turn"
		sendJSON(w, msg)
		return
	}
	sendEvents(w, []modelEvent{
		{"message_start", object{"message": msg}},
		{"content_block_start", object{"index": 0, "content_block": object{"type": "text", "text": ""}}},
		{"content_block_delta", object{"index": 0, "delta": object{"type": "text_delta", "text": reply}}},
		{"content_block_stop", object{"index": 0}},
		{"message_delta", object{"delta": object{"stop_reason": "end_turn", "stop_sequence": nil}, "usage": object{"output_tokens": 5}}},
		{"message_stop", object{}},
	})
}

// sendResponse answers a request to the Responses API.
func sendResponse(w http.ResponseWriter, id, model, reply string) {
	part := func(text string) object {
		return object{"type": "output_text", "text": text, "annotations": []object{}}
	}
	item := func(status string, content ...object) object {
		return object{"id": "msg_" + id, "type": "message", "role": "assistant", "status": status, "content": append([]object{}, content...)}
	}
	resp := func(status string, output ...object) object {
		return object{
			"id": "resp_" + id, "object": "response", "created_at": time.Now().Unix(), "status": status, "model": model,
			"output": append([]object{}, output...),
			"usage": object{
				"input_tokens": 5, "input_tokens_details": object{"cached_tokens": 0},
				"output_tokens": 2, "output_tokens_details": object{"reasoning_tokens": 0}, "total_tokens": 7,
			},
		}
	}
	at := func(o object) object {
		o["item_id"], o["output_index"], o["content_index"] = "msg_"+id, 0, 0
		return o
	}
	sendEvents(w, []modelEvent{
		{"response.created", object{"response": resp("in_progress")}},
		{"response.output_item.added", object{"output_index": 0, "item": item("in_progress")}},
		{"response.content_part.added", at(object{"part": part("")})},
		{"response.output_text.delta", at(object{"delta": reply})},
		{"response.output_text.done", at(object{"text": reply})},
		{"response.content_part.done", at(object{"part": part(reply)})},
		{"response.output_item.done", object{"output_index": 0, "item": item("completed", part(reply))}},
		{"response.completed", object{"response": resp("completed", item("completed", part(reply)))}},
	})
}

// modelEvent is one server-sent event. The data of an event with a name also
// has the name as its type.
type modelEvent struct {
	name string
	data object
}

func sendEvents(w http.ResponseWriter, evs []modelEvent) {
	w.Header().Set("Content-Type", "text/event-stream")
	for i, ev := range evs {
		if ev.name != "" {
			ev.data["type"], ev.data["sequence_number"] = ev.name, i
			fmt.Fprintf(w, "event: %s\n", ev.name)
		}
		b, _ := json.Marshal(ev.data)
		fmt.Fprintf(w, "data: %s\n\n", b)
	}
}

func sendJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(v)
}
