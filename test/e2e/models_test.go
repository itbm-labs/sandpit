//go:build e2e

package e2e

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/itbm-labs/sandpit/internal/agents"
	"github.com/itbm-labs/sandpit/internal/modelserver"
	"github.com/itbm-labs/sandpit/internal/modelserver/modeltest"
	"github.com/itbm-labs/sandpit/pkg/api"
	officialtemplates "github.com/itbm-labs/sandpit/templates"
)

// The tests of the model servers (sandpit run --provider) and of the
// permission prompts (--ask). The model server is modeltest.Server: it runs
// on a loopback address of the host, as a local model server does.

// newModelServer starts a fake model server with the models.
func newModelServer(t *testing.T, models ...string) *modeltest.Server {
	t.Helper()
	s := modeltest.New(models)
	t.Cleanup(s.Close)
	return s
}

// modelPost sends a POST request with a JSON body from the sandbox to the
// model server with no proxy, and returns the raw answer.
func (d *Daemon) modelPost(t *testing.T, sandbox string, port int, path, body string) string {
	t.Helper()
	const host = "host.sandpit.internal"
	p := strconv.Itoa(port)
	return d.Raw(t, sandbox, host, p, httpRequest("POST", path, host+":"+p, "Content-Type: application/json", "Content-Length: "+strconv.Itoa(len(body)))+body)
}

// TestModelServer checks the sandbox of an agent with a model server on the
// host: the errors of a create, the settings of the agent, and the network
// rules, which open the model calls of this server and nothing else.
func TestModelServer(t *testing.T) {
	d := NewDaemon(t)
	d.PullTemplate(t)
	real := fakeSecret("sk-ant-api03-")
	d.setSecret(t, "anthropic", real)
	srv := newModelServer(t, "coder:30b", "tiny:latest")

	fail := func(want []string, args ...string) {
		t.Helper()
		r := d.Run(t, append([]string{"create", "claude", NewWorkspace(t), "--name", "nomodel", "--template", Template()}, args...)...)
		if r.Code == 0 {
			t.Fatalf("create with %q: want an error: %s", args, r)
		}
		for _, w := range want {
			if !strings.Contains(r.Stderr, w) {
				t.Errorf("create with %q: no %q in the error: %s", args, w, r)
			}
		}
	}
	dead := modeltest.New(nil)
	dead.Close()
	fail([]string{"Ollama does not answer at " + strings.Replace(dead.URL, "127.0.0.1", "localhost", 1), "ollama serve"}, "--provider", "ollama", "--base-url", dead.URL, "--model", "coder:30b")
	fail([]string{"does not have the model coder:7b", "coder:30b, tiny:latest", "ollama pull coder:7b"}, "--provider", "ollama", "--base-url", srv.URL, "--model", "coder:7b")
	if r := d.MustRun(t, "ls", "-a"); strings.Contains(r.Stdout, "nomodel") {
		t.Errorf("a create with an error made a sandbox: %s", r)
	}

	name := UniqueName("model")
	sb := d.Create(t, "claude", NewWorkspace(t), "--name", name, "--template", Template(), "--provider", "ollama", "--base-url", srv.URL, "--model", "coder:30b")
	if m := sb.Model; m == nil || str(m.Name) != "coder:30b" || str(m.Provider) != "ollama" {
		t.Fatalf("model %+v", m)
	}
	port := srv.Port()
	base := "http://host.sandpit.internal:" + strconv.Itoa(port)
	env := strings.Split(d.Sh(t, name, "env"), "\n")
	for _, want := range []string{"ANTHROPIC_BASE_URL=" + base, "ANTHROPIC_MODEL=coder:30b"} {
		if !slices.Contains(env, want) {
			t.Errorf("the guest environment has no %s", want)
		}
	}
	if slices.ContainsFunc(env, func(l string) bool { return strings.HasPrefix(l, "ANTHROPIC_API_KEY=sk-") }) {
		t.Error("the guest has the credential of a model service that the agent does not use")
	}

	// The model calls work on both paths of the gateway.
	for _, direct := range []bool{false, true} {
		if g := d.wantStatus(t, name, fetch{URL: base + "/v1/models", Direct: direct}, http.StatusOK); !strings.Contains(g.Body, "tiny:latest") {
			t.Errorf("the model list (direct %v): %s", direct, g)
		}
	}
	for stream, want := range map[string]string{"false": modeltest.Reply, "true": "event: message_stop"} {
		body := `{"model":"coder:30b","max_tokens":9,"stream":` + stream + `,"messages":[{"role":"user","content":"hi"}]}`
		if out := d.modelPost(t, name, port, "/v1/messages", body); !strings.HasPrefix(out, "HTTP/1.1 200") || !strings.Contains(out, want) {
			t.Errorf("a message with stream %s: %q", stream, out)
		}
	}

	// No other call, no other port, and no other sandbox.
	for _, path := range []string{"/api/delete", "/api/pull", "/v1/../api/delete", "/v1/messages/../../api/delete"} {
		if out := d.modelPost(t, name, port, path, `{"model":"coder:30b"}`); !strings.HasPrefix(out, "HTTP/1.1 403") {
			t.Errorf("POST %s: want HTTP status 403: %q", path, out)
		}
	}
	d.wantStatus(t, name, fetch{URL: base + "/api/tags"}, http.StatusForbidden)
	other := newModelServer(t, "coder:30b")
	d.wantStatus(t, name, fetch{URL: "http://host.sandpit.internal:" + strconv.Itoa(other.Port()) + "/v1/models"}, http.StatusForbidden)
	sb2 := d.CreateShell(t, "")
	d.wantStatus(t, sb2.Name, fetch{URL: base + "/v1/models"}, http.StatusForbidden)
	if n := len(other.Requests()); n != 0 {
		t.Errorf("the server at another port got %d requests", n)
	}
	for _, q := range srv.Requests() {
		if q.Path != "/v1/models" && q.Path != "/v1/messages" || strings.Contains(q.Key, real) || strings.Contains(string(q.Body), real) {
			t.Errorf("the server got %s %s with the key %q", q.Method, q.Path, q.Key)
		}
	}

	// The sandbox keeps its server. A server that does not run gives a
	// warning at the next start, and no error.
	if r := d.Run(t, "run", "claude", "--name", name, "--provider", "vllm", "-d"); r.Code == 0 || !strings.Contains(r.Stderr, "another model") {
		t.Errorf("run with another provider: %s", r)
	}
	d.MustRun(t, "stop", name)
	srv.Close()
	if r := d.MustRun(t, "start", name); !strings.Contains(r.Stderr, "Ollama does not answer") {
		t.Errorf("no warning about the model server that does not run: %s", r)
	}
}

// modelAgentFile is an agent of the user with the key model and with
// permission flags. The program prints its arguments and sends one request to
// the model server. The argument is the base image.
const modelAgentFile = `version: 1
name: localmodel
build:
  base: %s
  install:
    - |
      cat > /usr/local/bin/localmodel <<'EOF'
      #!/bin/sh
      echo "args: $*."
      body="{\"model\":\"$LM_MODEL\",\"messages\":[{\"role\":\"user\",\"content\":\"hi\"}]}"
      wget -q -Y off -T 30 -O - --header "Authorization: Bearer $LM_KEY" --post-data "$body" "$LM_URL/chat/completions"
      echo
      [ $# -gt 1 ] || exec sh -i
      EOF
      chmod 755 /usr/local/bin/localmodel
command: [localmodel]
permission_flags: [--no-questions]
prompt: [localmodel, "{permission_flags}", "{prompt}"]
model:
  api: openai-chat
  env: {LM_URL: "{base_url}", LM_MODEL: "{model}", LM_KEY: "{api_key}"}
`

// TestModelServerSettings checks the settings agent_models and agent_ask with
// an agent of the user, and the options that change them for one sandbox.
func TestModelServerSettings(t *testing.T) {
	srv := newModelServer(t, "tiny:latest")
	d := NewDaemon(t, WithSettings(map[string]any{
		"agent_models": map[string]any{"*": map[string]any{"provider": "openai-compatible", "base_url": srv.URL + "/v1"}},
		"agent_ask":    map[string]any{"localmodel": true},
	}))
	d.PullTemplate(t)
	d.addAgent(t, fmt.Sprintf(modelAgentFile, Template()))
	session := func(name, args string) {
		t.Helper()
		tm := d.StartTerm(t, "attach", name)
		defer func() {
			tm.Send("\x10\x11")
			tm.Wait(termTimeout)
		}()
		tm.Send("\r")
		tm.Expect("args: "+args+".", termTimeout)
		if args == "" {
			tm.Expect(modeltest.Reply, termTimeout)
		}
	}

	// The settings: the only model of the server, and the prompts.
	name := UniqueName("local")
	sb := d.createUserAgent(t, "localmodel", name, NewWorkspace(t))
	if sb.Model == nil || str(sb.Model.Name) != "tiny:latest" || sb.Ask == nil || !*sb.Ask {
		t.Fatalf("model %+v, ask %v", sb.Model, sb.Ask)
	}
	session(name, "")
	// A command for one task has nobody that can answer a question.
	cs, _ := d.serveStdio(t)
	var run struct {
		Stdout string `json:"stdout"`
	}
	callServe(t, cs, "agent_run", map[string]any{"name": name, "prompt": "say hi", "background": false}, &run)
	if !strings.Contains(run.Stdout, "args: --no-questions say hi.") || !strings.Contains(run.Stdout, modeltest.Reply) {
		t.Errorf("agent_run: %+v", run)
	}

	// The options.
	second := UniqueName("own")
	r := d.MustRun(t, "--format", "json", "create", "localmodel", NewWorkspace(t), "--name", second, "--provider", "none", "--ask=false")
	var own api.Sandbox
	if err := json.Unmarshal([]byte(r.Stdout), &own); err != nil {
		t.Fatalf("read the output of create: %v\n%s", err, r)
	}
	d.CleanupSandbox(t, own.Id)
	if own.Model != nil || own.Ask != nil && *own.Ask {
		t.Fatalf("model %+v, ask %v", own.Model, own.Ask)
	}
	session(second, "--no-questions")
}

// TestModelServerAgents runs the real program of each agent of
// SANDPIT_E2E_AGENT_TEMPLATES that can use a model server, with a prompt and
// a fake model server. It checks that the agent uses the server and the
// model, prints the answer of the model, and sends no request to another
// model service.
func TestModelServerAgents(t *testing.T) {
	m, err := parseTemplateRefs(os.Getenv("SANDPIT_E2E_AGENT_TEMPLATES"))
	if err != nil {
		t.Fatalf("SANDPIT_E2E_AGENT_TEMPLATES: %v", err)
	}
	if len(m) == 0 {
		t.Skip("the test needs the real templates of the agents: set SANDPIT_E2E_AGENT_TEMPLATES=AGENT=REF,...")
	}
	requireSuite(t)
	f := NewFakeNet(t)
	off := newOfflineProxy(t, f)
	d := NewDaemon(t, WithoutTemplate(), WithSettings(off.Settings()))
	// The hosts of the model services. The agents can use GitHub.
	modelHosts := []string{copilotAPIHost}
	for _, r := range providerRules {
		modelHosts = append(modelHosts, strings.TrimSuffix(r, ":443"))
	}
	ollama, _ := modelserver.Lookup(modelserver.Ollama)
	for _, tmpl := range officialtemplates.All() {
		ag, ok := agents.Lookup(tmpl.Agent)
		if !ok || !ag.CanUse(ollama) {
			continue
		}
		t.Run(tmpl.Agent, func(t *testing.T) {
			ref := AgentTemplate(t, tmpl.Agent)
			d.PullTemplateRef(t, ref)
			srv := newModelServer(t, "coder:30b", "tiny:latest")
			name := UniqueName(tmpl.Agent)
			d.Create(t, tmpl.Agent, NewWorkspace(t), "--name", name, "--template", ref,
				"--provider", "ollama", "--base-url", srv.URL, "--model", "coder:30b", "--", "--version")
			before := len(f.Requests())
			call := smokeCalls[tmpl.Agent]
			if tmpl.Agent == "goose" {
				// The smoke test gives another model.
				call = call[2:]
			}
			r := d.RunWith(t, RunOptions{Timeout: smokeTimeout}, slices.Concat([]string{"exec", name, "--", "timeout", callTimeout}, call)...)
			if r.Code != 0 || !strings.Contains(r.Stdout, modeltest.Reply) {
				t.Errorf("%v: want the answer of the model server: %s", call, r)
			}
			posts := 0
			for _, q := range srv.Requests() {
				if q.Method != http.MethodPost {
					continue
				}
				posts++
				if q.Model != "coder:30b" || q.Key != "no-key" {
					t.Errorf("the agent sent %s for the model %q with the key %q", q.Path, q.Model, q.Key)
				}
			}
			if posts == 0 {
				t.Error("the model server got no request")
			}
			for _, q := range f.Requests()[before:] {
				if slices.Contains(modelHosts, q.Host) {
					t.Errorf("the agent sent a request to another model service: %s %s %s", q.Host, q.Method, q.Path)
				}
			}
			d.MustRun(t, "stop", name)
		})
	}
}
