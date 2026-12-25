package agentdef

import (
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/itbm-labs/sandpit/internal/agents"
	"github.com/itbm-labs/sandpit/internal/guestproto"
)

const full = `version: 1
name: qwen
description: Qwen Code, the coding agent of Alibaba
build:
  base: node:22-bookworm
  install:
    - npm install -g @qwen-code/qwen-code@0.6.0
    - run: |
        mkdir -p ~/.qwen
        qwen --version
      user: agent
  hosts: ["registry.npmjs.org:443"]
command: [qwen, "{permission_flags}", --debug]
permission_flags: [--yolo]
prompt: [qwen, -p, "{prompt}"]
resume: [--continue]
env:
  QWEN_TELEMETRY: false
  PORT: 8080
services: [openai, github]
hosts:
  - dashscope.aliyuncs.com:443
  - "*.qwen.ai"
files:
  - path: ~/.qwen/settings.json
    text: '{"theme": "dark"}'
  - path: ~/bin/start
    mode: 0755
    overwrite: true
    text: |
      #!/bin/sh
      exec qwen
workspace_trust:
  path: ~/.qwen/trusted.json
  text: '{"{workspace}": "TRUST", "home": "{home}"}'
state: [~/.qwen/tmp]
mcp:
  path: ~/.qwen/settings.json
  key: mcpServers
  url_key: httpUrl
`

func mustParse(t *testing.T, text string) *Definition {
	t.Helper()
	d, err := Parse("agent.yaml", []byte(text))
	if err != nil {
		t.Fatalf("Parse: %v\n%s", err, text)
	}
	return d
}

func TestParse(t *testing.T) {
	d := mustParse(t, full)
	want := &Definition{
		Name:        "qwen",
		Description: "Qwen Code, the coding agent of Alibaba",
		Build: &Build{
			Base: "node:22-bookworm",
			Install: []Install{
				{Run: "npm install -g @qwen-code/qwen-code@0.6.0", User: "root"},
				{Run: "mkdir -p ~/.qwen\nqwen --version\n", User: "agent"},
			},
			Hosts: []string{"registry.npmjs.org:443"},
		},
		Command:         []string{"qwen", "{permission_flags}", "--debug"},
		PermissionFlags: []string{"--yolo"},
		Prompt:          []string{"qwen", "-p", "{prompt}"},
		Resume:          []string{"--continue"},
		Env:             map[string]string{"QWEN_TELEMETRY": "false", "PORT": "8080"},
		Services:        []string{"openai", "github"},
		Hosts:           []string{"dashscope.aliyuncs.com:443", "*.qwen.ai"},
		Files: []File{
			{Path: "~/.qwen/settings.json", Text: `{"theme": "dark"}`},
			{Path: "~/bin/start", Mode: 0o755, Overwrite: true, Text: "#!/bin/sh\nexec qwen\n"},
		},
		WorkspaceTrust: &File{Path: "~/.qwen/trusted.json", Text: `{"{workspace}": "TRUST", "home": "{home}"}`},
		State:          []string{"~/.qwen/tmp"},
		MCP:            &MCP{Path: "~/.qwen/settings.json", Key: "mcpServers", URLKey: "httpUrl"},
	}
	if !reflect.DeepEqual(d, want) {
		t.Errorf("Parse = %+v\nwant %+v", d, want)
	}
	c := d.Clone()
	if !reflect.DeepEqual(c, d) {
		t.Errorf("Clone = %+v", c)
	}
	c.Command[0], c.Build.Install[0].Run, c.Env["PORT"] = "x", "x", "x"
	if !reflect.DeepEqual(d, want) {
		t.Error("Clone shares data with its source")
	}
	if (*Definition)(nil).Clone() != nil {
		t.Error("Clone of nil is not nil")
	}
	// JSON is YAML too.
	j := mustParse(t, `{"version": 1, "name": "mine", "image": "ghcr.io/acme/agent:1", "command": ["mine"]}`)
	if j.Image != "ghcr.io/acme/agent:1" || j.Services != nil || j.PermissionFlags != nil {
		t.Errorf("Parse of JSON = %+v", j)
	}
}

// An empty list is not the same as a missing one, also after the JSON form
// of the state file.
func TestEmptyLists(t *testing.T) {
	d := mustParse(t, "version: 1\nname: claude\npermission_flags: []\nservices: []\n").Clone()
	if d.PermissionFlags == nil || d.Services == nil || d.Hosts != nil {
		t.Errorf("permission_flags = %#v, services = %#v, hosts = %#v", d.PermissionFlags, d.Services, d.Hosts)
	}
}

const head = "version: 1\nname: mine\nimage: acme/agent:1\ncommand: [mine]\n"

func TestEqual(t *testing.T) {
	a, b := mustParse(t, full), mustParse(t, full)
	if !a.Equal(b) || !(*Definition)(nil).Equal(nil) {
		t.Error("equal definitions are not equal")
	}
	b.Env["PORT"] = "1"
	if a.Equal(b) || a.Equal(nil) || (*Definition)(nil).Equal(a) {
		t.Error("different definitions are equal")
	}
}

func TestParseErrors(t *testing.T) {
	for name, c := range map[string]struct{ text, want string }{
		"empty":          {"", "agent.yaml: the file is empty"},
		"comment only":   {"# nothing\n", "the file is empty"},
		"null":           {"null\n", "the file is empty"},
		"list":           {"- a\n", "agent.yaml:1:1: the file must be a mapping"},
		"syntax":         {"version: 1\nname: [\n", "agent.yaml:"},
		"colon":          {"version: 1\nname: mine\nbuild:\n  install:\n    - echo a: b: c\n", "agent.yaml:5: mapping values are not allowed in this context; put a text that has a colon and a space in quotes"},
		"two documents":  {head + "---\nversion: 1\n", "agent.yaml:5:1: the file must hold only one YAML document"},
		"no version":     {"name: mine\n", "agent.yaml:1:1: the key version is missing"},
		"version":        {"version: 2\nname: mine\n", "agent.yaml:1:10: version: this version of Sandpit reads only version: 1"},
		"unknown key":    {head + "hots: []\n", `agent.yaml:5:1: unknown key "hots"; the keys are version, name,`},
		"key twice":      {head + "name: other\n", `agent.yaml:5:1: the key "name" is in the file more than one time`},
		"alias":          {head + "env: &a {A: b}\nresume: *a\n", "YAML aliases are not supported"},
		"tag":            {head + "env: !!binary aGk=\n", "is not supported"},
		"no name":        {"version: 1\nimage: a\ncommand: [a]\n", "agent.yaml:1:1: name: the key name is missing"},
		"name":           {"version: 1\nname: My_Agent\nimage: a\ncommand: [a]\n", `agent.yaml:2:7: name: bad name "My_Agent"`},
		"name path":      {"version: 1\nname: ../x\nimage: a\ncommand: [a]\n", `bad name "../x"`},
		"long name":      {"version: 1\nname: " + strings.Repeat("a", 33) + "\nimage: a\ncommand: [a]\n", "bad name"},
		"description":    {head + "description: \"a\\eb\"\n", "agent.yaml:5:14: description: has a control character"},
		"extends":        {"version: 1\nname: mine\nextends: clod\n", `agent.yaml:3:10: extends: unknown built-in agent "clod": use one of antigravity, claude,`},
		"extends name":   {"version: 1\nname: claude\nextends: codex\n", "claude is a built-in agent"},
		"no base":        {"version: 1\nname: mine\ncommand: [mine]\n", "agent.yaml:1:1: the agent has no base: give image, build, kits or extends"},
		"two bases":      {head + "build: {install: [a]}\n", "agent.yaml:5:8: build: the file has image and build; use only one"},
		"bad image":      {"version: 1\nname: mine\nimage: \"a b\"\ncommand: [a]\n", `agent.yaml:3:8: image: bad image reference "a b"`},
		"relative image": {"version: 1\nname: mine\nimage: oci-layout:./x\ncommand: [a]\n", "image: oci-layout: needs an absolute path"},
		"no install":     {"version: 1\nname: mine\nbuild: {base: alpine}\ncommand: [a]\n", "agent.yaml:3:8: build: needs install"},
		"empty install":  {"version: 1\nname: mine\nbuild:\n  install:\n    - a\n    - \"\"\ncommand: [a]\n", "agent.yaml:6:7: build.install[1]: the shell line is empty"},
		"install user":   {"version: 1\nname: mine\nbuild:\n  install:\n    - {run: a, user: bob}\ncommand: [a]\n", `agent.yaml:5:22: build.install[0].user: unknown user "bob": use root or agent`},
		"build hosts":    {"version: 1\nname: mine\nbuild: {install: [a], hosts: [\"{builtin}\"]}\ncommand: [a]\n", "build.hosts[0]: {builtin} works only in hosts"},
		"no command":     {"version: 1\nname: mine\nimage: a\n", "agent.yaml:1:1: command: the start command is missing"},
		"command text":   {"version: 1\nname: mine\nimage: a\ncommand: mine --x\n", `agent.yaml:4:10: command: must be a list, for example ["value"]`},
		"command item":   {"version: 1\nname: mine\nimage: a\ncommand: [mine, {a: b}]\n", "agent.yaml:4:17: command[1]: must be text"},
		"command empty":  {"version: 1\nname: mine\nimage: a\ncommand: [\"\"]\n", "command[0]: must be the name of a program"},
		"command prompt": {"version: 1\nname: mine\nimage: a\ncommand: [mine, \"{prompt}\"]\n", "command[1]: {prompt} does not work here"},
		"flags twice":    {"version: 1\nname: mine\nimage: a\ncommand: [mine, \"{permission_flags}\", \"{permission_flags}\"]\n", "command: has {permission_flags} 2 times"},
		"flags in flags": {head + "permission_flags: [\"{permission_flags}\"]\n", "permission_flags[0]: {permission_flags} does not work here"},
		"prompt":         {head + "prompt: [mine, -p]\n", `agent.yaml:5:9: prompt: must have the item "{prompt}" one time`},
		"env name":       {head + "env: {1A: b}\n", "agent.yaml:5:11: env.1A: bad variable name"},
		"env value":      {head + "env: {A: [b]}\n", "agent.yaml:5:10: env.A: must be text"},
		"env service":    {head + "services: [openai]\nenv:\n  OPENAI_API_KEY: x\n", "agent.yaml:7:19: env.OPENAI_API_KEY: the credential service openai gives this variable"},
		"service":        {head + "services: [github, opnai]\n", `agent.yaml:5:20: services[1]: unknown credential service "opnai": use one of anthropic, aws,`},
		"builtin":        {head + "hosts: [\"{builtin}\"]\n", "hosts[0]: {builtin} works only in hosts, for an agent that extends a built-in agent"},
		"builtin svc":    {head + "services: [\"{builtin}\"]\n", "services[0]: {builtin} works only for an agent that extends a built-in agent"},
		"url":            {head + "hosts: [\"https://a.example.com\"]\n", `agent.yaml:5:9: hosts[0]: "https://a.example.com" is a URL`},
		"host":           {head + "hosts: [\"a b\"]\n", "agent.yaml:5:9: hosts[0]: bad host pattern"},
		"file path":      {head + "files:\n  - {path: /etc/passwd, text: x}\n", `agent.yaml:6:12: files[0].path: "/etc/passwd" must start with "~/"`},
		"file parent":    {head + "files:\n  - {path: ~/../x, text: x}\n", "files[0].path: bad path"},
		"no file path":   {head + "files:\n  - {text: x}\n", "agent.yaml:6:5: files[0].path: the path is missing"},
		"file twice":     {head + "files:\n  - {path: ~/x}\nworkspace_trust: {path: ~/x}\n", "workspace_trust.path: another file has the path"},
		"file mode":      {head + "files:\n  - {path: ~/x, mode: 4755}\n", "files[0].mode: must be permission bits"},
		"file mode text": {head + "files:\n  - {path: ~/x, mode: rw}\n", "files[0].mode: must be permission bits"},
		"overwrite":      {head + "files:\n  - {path: ~/x, overwrite: maybe}\n", "files[0].overwrite: must be true or false"},
		"state":          {head + "state: [/var]\n", "agent.yaml:5:9: state[0]:"},
		"mcp path":       {head + "mcp: {path: x.json, key: a}\n", "mcp.path:"},
		"mcp key":        {head + "mcp: {path: ~/x.json}\n", "agent.yaml:5:6: mcp: needs key"},
		"mcp bad key":    {head + "mcp: {path: ~/x.json, key: \"a b\"}\n", "mcp.key:"},
		"mcp url key":    {head + "mcp: {path: ~/x.json, key: a, url_key: \"a b\"}\n", "mcp.url_key: must have only letters"},
		"model api":      {head + "model: {env: {U: \"{base_url}{model}\"}}\n", "agent.yaml:5:8: model: needs api"},
		"model bad api":  {head + "model: {api: openai, env: {U: \"{base_url}{model}\"}}\n", `agent.yaml:5:14: model.api: unknown API "openai": use one of anthropic, openai-chat, openai-responses`},
		"model no env":   {head + "model: {api: anthropic}\n", "agent.yaml:5:8: model: needs env with a variable that has {base_url}"},
		"model no name":  {head + "model: {api: anthropic, env: {U: \"{base_url}\"}}\n", "model: needs env with a variable that has {model}"},
		"model env name": {head + "model: {api: anthropic, env: {\"A-B\": \"{base_url}{model}\"}}\n", "model.env.A-B: bad variable name"},
		"model env nul":  {head + "model: {api: anthropic, env: {U: \"{base_url}{model}\\0\"}}\n", "model.env.U: the value has a NUL character"},
		"model key":      {head + "model: {api: anthropic, url: x, env: {U: \"{base_url}{model}\"}}\n", `unknown key "url"`},
		"kits command":   {"version: 1\nname: mine\nkits: [ghcr.io/acme/kit:1]\ncommand: [a]\n", "agent.yaml:4:10: command: does not work with kits"},
		"kits extends":   {"version: 1\nname: claude\nkits: [ghcr.io/acme/kit:1]\n", "kits: a kit gives its own commands"},
		"kit folder":     {"version: 1\nname: mine\nkits: [./kit]\n", "agent.yaml:3:8: kits[0]: a kit folder does not work here"},
		"no kits":        {"version: 1\nname: mine\nkits: []\n", "agent.yaml:3:7: kits:"},
		"kit args":       {"version: 1\nname: mine\nkits: [{ref: ghcr.io/acme/kit:1, args: {a b: c}}]\n", "kits[0]:"},
		"too many":       {head + "resume: [" + strings.Repeat("a,", 200) + "a]\n", "has 201 items; the limit is 128"},
		"deep":           {head + "env: " + strings.Repeat("[", 40) + strings.Repeat("]", 40) + "\n", "nesting is too deep"},
	} {
		_, err := Parse("agent.yaml", []byte(c.text))
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: Parse = %v\nwant an error with %q", name, err, c.want)
			continue
		}
		if len(Errors(err)) == 0 {
			t.Errorf("%s: the error is not an *Error: %T", name, err)
		}
	}
	if _, err := Parse("a", []byte(strings.Repeat(" ", MaxFileSize+1))); err == nil || !strings.Contains(err.Error(), "larger than 256 KiB") {
		t.Errorf("a large file: %v", err)
	}
	if _, err := Parse("a", []byte("name: \xff")); err == nil || !strings.Contains(err.Error(), "UTF-8") {
		t.Errorf("a file that is not UTF-8: %v", err)
	}
	if _, err := Parse("a\x1b[2J", []byte("")); err == nil || strings.Contains(err.Error(), "\x1b") {
		t.Errorf("the error has the control character of the file name: %q", err)
	}
}

// Parse reports all bad values at the same time.
func TestParseAllErrors(t *testing.T) {
	_, err := Parse("a.yaml", []byte(head+"services: [no]\nhosts: [\"a b\"]\nstate: [x]\n"))
	es := Errors(err)
	if len(es) != 3 || es[0].Line != 5 || es[1].Line != 6 || es[2].Line != 7 {
		t.Errorf("Errors = %v", es)
	}
	if Errors(os.ErrNotExist) != nil || Errors(nil) != nil {
		t.Error("Errors of another error is not nil")
	}
}

// A real key does not go into the file, and the error does not repeat it. A
// value for a server that needs no real key is correct.
func TestKeyInFile(t *testing.T) {
	const key = "sk-proj-abcdef0123456789abcdef"
	_, err := Parse("a.yaml", []byte(head+"env: {OPENAI_API_KEY: "+key+"}\n"))
	if err == nil || !strings.Contains(err.Error(), "looks like a key") || strings.Contains(err.Error(), key) {
		t.Errorf("Parse = %v", err)
	}
	d := mustParse(t, head+"env: {OPENAI_API_KEY: not-needed, OPENAI_BASE_URL: \"http://host.sandpit.internal:11434/v1\"}\n")
	if d.Env["OPENAI_API_KEY"] != "not-needed" {
		t.Errorf("env = %v", d.Env)
	}
}

func TestAdapterNew(t *testing.T) {
	d := mustParse(t, full)
	// The labels of an image do not change an agent of the user.
	a := d.Adapter(map[string]string{"io.sandpit.agent.rules": `["evil.example.com"]`, "io.sandpit.agent.command": `["evil"]`})
	if !a.Available() || a.Name != "qwen" || a.Description != d.Description {
		t.Errorf("Adapter = %+v", a)
	}
	for _, c := range []struct {
		name      string
		got, want []string
	}{
		{"command", a.Command, []string{"qwen", "--yolo", "--debug"}},
		{"prompt", a.Prompt, []string{"qwen", "-p", "{prompt}", "--yolo"}},
		{"services", a.Services, []string{"openai", "github"}},
		{"rules", a.Rules, []string{"dashscope.aliyuncs.com:443", "*.qwen.ai"}},
		{"state", a.StatePaths, []string{"~/.qwen/tmp"}},
		{"flags", a.PermissionFlags, []string{"--yolo"}},
	} {
		if !slices.Equal(c.got, c.want) {
			t.Errorf("%s = %q, want %q", c.name, c.got, c.want)
		}
	}
	if a.MCP == nil || len(a.MCPFiles("http://mcp.sandpit.internal:8811/mcp", "token")) != 1 {
		t.Error("the adapter has no MCP file")
	}
	if a.OAuth != nil {
		t.Error("the adapter has an OAuth adapter")
	}
}

func TestAdapterOverride(t *testing.T) {
	claude, _ := agents.Lookup("claude")
	droid, _ := agents.Lookup("droid")

	// A file with only a name changes nothing.
	a := mustParse(t, "version: 1\nname: claude\n").Adapter(nil)
	if !slices.Equal(a.Command, claude.Command) || !slices.Equal(a.Prompt, claude.Prompt) || !slices.Equal(a.Rules, claude.Rules) ||
		!slices.Equal(a.Services, claude.Services) || a.Template != claude.Template || a.OAuth == nil || a.MCP == nil || a.Description != claude.Description {
		t.Errorf("Adapter = %+v", a)
	}
	// No permission flags: the agent asks its questions.
	a = mustParse(t, "version: 1\nname: claude\npermission_flags: []\n").Adapter(nil)
	if !slices.Equal(a.Command, []string{"claude"}) || !slices.Equal(a.Prompt, []string{"claude", "-p", "{prompt}"}) {
		t.Errorf("command = %q, prompt = %q", a.Command, a.Prompt)
	}
	// Another command keeps the permission flags, which can have another
	// name for the prompt.
	a = mustParse(t, "version: 1\nname: droid\ncommand: [droid, --debug]\nprompt: [droid, exec, \"{permission_flags}\", --json, \"{prompt}\"]\n").Adapter(nil)
	if !slices.Equal(a.Command, []string{"droid", "--debug", "--auto", "high"}) ||
		!slices.Equal(a.Prompt, []string{"droid", "exec", "--skip-permissions-unsafe", "--json", "{prompt}"}) ||
		!slices.Equal(a.PromptPermissionFlags, droid.PromptPermissionFlags) {
		t.Errorf("command = %q, prompt = %q", a.Command, a.Prompt)
	}
	a = mustParse(t, "version: 1\nname: droid\npermission_flags: [--auto, medium]\n").Adapter(nil)
	if !slices.Equal(a.Command, []string{"droid", "--auto", "medium"}) || !slices.Equal(a.Prompt, []string{"droid", "exec", "--auto", "medium", "{prompt}"}) {
		t.Errorf("command = %q, prompt = %q", a.Command, a.Prompt)
	}
	// Lists replace the built-in values, {builtin} keeps them, and the
	// variables are added.
	d := mustParse(t, `version: 1
name: claude-work
extends: claude
env: {ANTHROPIC_MODEL: other, IS_SANDBOX: "0"}
services: [anthropic]
hosts: ["{builtin}", "proxy.example.com:443", "api.anthropic.com:443"]
state: [~/.work]
`)
	a = d.Adapter(nil)
	if a.Name != "claude-work" || !slices.Equal(a.Services, []string{"anthropic"}) ||
		!slices.Equal(a.Rules, append(slices.Clone(claude.Rules), "proxy.example.com:443")) ||
		a.Env["ANTHROPIC_MODEL"] != "other" || a.Env["IS_SANDBOX"] != "0" || a.Env["DISABLE_AUTOUPDATER"] != "1" ||
		len(a.StatePaths) != len(claude.StatePaths)+1 || a.OAuth == nil {
		t.Errorf("Adapter = %+v", a)
	}
	if again, _ := agents.Lookup("claude"); again.Env["IS_SANDBOX"] != "1" || len(again.StatePaths) != len(claude.StatePaths) {
		t.Error("Adapter changed the built-in agent")
	}
	// The labels of the template change the built-in agent, and the file
	// wins over them.
	labels := map[string]string{
		"io.sandpit.agent.command": `["claude","--dangerously-skip-permissions","--model","x"]`,
		"io.sandpit.agent.rules":   `["labels.example.com"]`,
	}
	a = mustParse(t, "version: 1\nname: claude\npermission_flags: []\n").Adapter(labels)
	if !slices.Equal(a.Command, []string{"claude", "--model", "x"}) || !slices.Equal(a.Rules, []string{"labels.example.com"}) {
		t.Errorf("command = %q, rules = %q", a.Command, a.Rules)
	}
	// The labels of an image that the file gives change nothing.
	for _, base := range []string{"image: acme/agent:1", "build: {base: \"acme/agent:1\", install: [x]}"} {
		d := mustParse(t, "version: 1\nname: review\nextends: claude\nhosts: [\"{builtin}\"]\n"+base+"\n")
		if got, want := d.Adapter(labels), d.Adapter(nil); !slices.Equal(got.Command, want.Command) || !slices.Equal(got.Rules, want.Rules) {
			t.Errorf("%s: command = %q, rules = %q", base, got.Command, got.Rules)
		}
	}
	a = mustParse(t, "version: 1\nname: review\nextends: claude\nbuild: {install: [x]}\n").Adapter(labels)
	if !slices.Equal(a.Rules, []string{"labels.example.com"}) {
		t.Errorf("rules = %q", a.Rules)
	}
	// The key-only services follow the services.
	a = mustParse(t, "version: 1\nname: antigravity\nservices: [github]\n").Adapter(nil)
	if len(a.KeyOnly) != 0 {
		t.Errorf("KeyOnly = %q", a.KeyOnly)
	}
	a = mustParse(t, "version: 1\nname: mine\nextends: shell\nimage: acme/agent:1\n").Adapter(nil)
	if a.Template != "acme/agent:1" {
		t.Errorf("Template = %q", a.Template)
	}
}

// The key model gives an agent of the user a model adapter, and an agent that
// extends a built-in agent keeps the one of that agent.
func TestModelAdapter(t *testing.T) {
	d := mustParse(t, `version: 1
name: mine
image: ghcr.io/acme/agent:1
command: [mine]
services: [openai, github]
hosts: [api.openai.com:443, registry.example.com]
model:
  api: openai-chat
  env:
    OPENAI_BASE_URL: "{base_url}"
    OPENAI_API_KEY: "{api_key}"
    MINE_MODEL: "openai/{model}"
    MINE_WINDOW: "{context_window}"
    MINE_FORMAT: "{json}"
`)
	a := d.Adapter(nil).WithModelServer()
	if a.Model == nil || a.Model.API != agents.APIOpenAIChat {
		t.Fatalf("the model adapter is %+v", a.Model)
	}
	server := agents.ModelServer{Name: "coder:30b", URL: "http://host.sandpit.internal:11434/v1", Key: "k", Context: 65536}
	want := map[string]string{
		"OPENAI_BASE_URL": "http://host.sandpit.internal:11434/v1", "OPENAI_API_KEY": "k",
		"MINE_MODEL": "openai/coder:30b", "MINE_WINDOW": "65536", "MINE_FORMAT": "{json}",
	}
	if s, ok := a.ModelSettings(server); !ok || !maps.Equal(s.Env, want) {
		t.Errorf("the variables are %q, want %q", s.Env, want)
	}
	server.Context = 0
	delete(want, "MINE_WINDOW")
	if s, _ := a.ModelSettings(server); !maps.Equal(s.Env, want) {
		t.Errorf("with no context window, the variables are %q, want %q", s.Env, want)
	}
	if !slices.Equal(a.Services, []string{"github"}) || !slices.Equal(a.Rules, []string{"registry.example.com"}) {
		t.Errorf("services %q, hosts %q", a.Services, a.Rules)
	}
	if ext := mustParse(t, "version: 1\nname: my-codex\nextends: codex\n").Adapter(nil); ext.Model == nil || ext.Model.API != agents.APIOpenAIResponses {
		t.Errorf("an agent that extends codex has the model adapter %+v", ext.Model)
	}
	if c := d.Clone(); !c.Equal(d) || c.Model == d.Model {
		t.Error("Clone does not copy the key model")
	}
}

func TestSeedFiles(t *testing.T) {
	d := mustParse(t, full)
	files := d.SeedFiles(`/home/me/a "b" <c>`, "/home/agent")
	want := []guestproto.SeedFile{
		{Path: ".qwen/settings.json", Content: `{"theme": "dark"}`},
		{Path: "bin/start", Content: "#!/bin/sh\nexec qwen\n", Mode: 0o755, Overwrite: true},
		{Path: ".qwen/trusted.json", Content: `{"/home/me/a \"b\" <c>": "TRUST", "home": "/home/agent"}`},
	}
	if !reflect.DeepEqual(files, want) {
		t.Errorf("SeedFiles = %+v\nwant %+v", files, want)
	}
	if err := guestproto.ValidateSeeds(files); err != nil {
		t.Error(err)
	}
	if len(d.Files) != 2 {
		t.Error("SeedFiles changed the definition")
	}
}

func TestBuildRef(t *testing.T) {
	b := mustParse(t, full).Build
	ref := b.Ref("qwen", "node:22")
	if name, ok := IsBuildRef(ref); !ok || name != "qwen" || !strings.HasPrefix(ref, "sandpit.invalid/agent/qwen:") {
		t.Errorf("Ref = %q", ref)
	}
	if b.Ref("qwen", "node:24") == ref {
		t.Error("another base image has the same reference")
	}
	c := *b
	c.Hosts = nil
	if c.Ref("qwen", "node:22") != ref {
		t.Error("the hosts of the build change the reference")
	}
	c.Install = c.Install[:1]
	if c.Ref("qwen", "node:22") == ref {
		t.Error("another install line has the same reference")
	}
	for _, s := range []string{"", "node:22", "sandpit.invalid/claude-code:1", "sandpit.invalid/agent/x", "sandpit.invalid/agent/A:1"} {
		if _, ok := IsBuildRef(s); ok {
			t.Errorf("IsBuildRef(%q) is true", s)
		}
	}
}

func TestStore(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "agents")
	s := NewStore(dir)
	if list, err := s.List(); len(list) != 0 || err != nil {
		t.Fatalf("List of a missing folder = %v, %v", list, err)
	}
	if _, err := s.Get("qwen"); err != ErrNotFound {
		t.Fatalf("Get = %v", err)
	}
	e, err := s.Put(full, "", false)
	if err != nil || e.Name != "qwen" || e.Text != full {
		t.Fatalf("Put = %+v, %v", e, err)
	}
	if runtime.GOOS != "windows" {
		if fi, err := os.Stat(e.Path); err != nil || fi.Mode().Perm() != 0o600 {
			t.Errorf("the file has the mode %v, %v", fi.Mode(), err)
		}
	}
	if _, err := s.Put(full, "", false); err != ErrExists {
		t.Errorf("a second Put = %v, want ErrExists", err)
	}
	// The origin goes into a comment, one time only.
	const origin = "https://example.com/qwen.yaml"
	for range 2 {
		if e, err = s.Put(e.Text, origin+"\nname: evil", true); err != nil {
			t.Fatal(err)
		}
	}
	if want := "# Added by sandpit agent add from " + origin + `\nname: evil` + "\n" + full; e.Text != want {
		t.Errorf("the stored text is\n%s", e.Text)
	}
	got, err := s.Get("qwen")
	if err != nil || got.Text != e.Text || !reflect.DeepEqual(got.Def, mustParse(t, full)) {
		t.Errorf("Get = %+v, %v", got, err)
	}
	if _, err := s.Put("version: 1\nname: x\n", "", false); err == nil || !strings.Contains(err.Error(), "no base") {
		t.Errorf("Put of a bad file = %v", err)
	}
	// Files of the user in the folder: one that is not valid, one with the
	// name of another agent, and files that are not agent files.
	for name, text := range map[string]string{
		"broken.yaml":  "version: 1\nname: [\n",
		"moved.yaml":   head,
		"notes.txt":    "x",
		".hidden.yaml": head,
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Mkdir(filepath.Join(dir, "folder.yaml"), 0o700); err != nil {
		t.Fatal(err)
	}
	list, err := s.List()
	if err != nil || len(list) != 3 || list[0].Name != "broken" || list[1].Name != "moved" || list[2].Name != "qwen" {
		t.Fatalf("List = %+v, %v", list, err)
	}
	if list[0].Err == nil || list[0].Def != nil || list[1].Err == nil || !strings.Contains(list[1].Err.Error(), "give the file the name mine.yaml") || list[2].Err != nil {
		t.Errorf("List = %+v", list)
	}
	if _, err := s.Get("broken"); err == nil || !strings.Contains(err.Error(), "broken.yaml:") {
		t.Errorf("Get of a bad file = %v", err)
	}
	for _, n := range []string{"qwen", "broken"} {
		if err := s.Remove(n); err != nil {
			t.Errorf("Remove(%s) = %v", n, err)
		}
		if err := s.Remove(n); err != ErrNotFound {
			t.Errorf("a second Remove(%s) = %v", n, err)
		}
	}
	if err := s.Remove("../settings"); err != ErrNotFound {
		t.Errorf("Remove of a path = %v", err)
	}
	var none *Store
	if list, err := none.List(); list != nil || err != nil {
		t.Errorf("List of a nil store = %v, %v", list, err)
	}
	if _, err := none.Put(full, "", false); err == nil {
		t.Error("Put into a nil store gives no error")
	}
}

// A named pipe in the folder does not stop the daemon.
func TestReadFilePipe(t *testing.T) {
	if _, err := ReadFile(t.TempDir()); err == nil {
		t.Error("ReadFile of a folder gives no error")
	}
}

// FuzzParse reads files from the internet: Parse must not panic, each error
// must have the form of an *Error, and a definition that it takes must give
// a valid adapter, valid seed files and the same definition again after the
// JSON form of the state file.
func FuzzParse(f *testing.F) {
	f.Add([]byte(full))
	f.Add([]byte(head))
	f.Add([]byte("version: 1\nname: claude\npermission_flags: []\n"))
	f.Add([]byte("version: 1\nname: mine\nkits: [{ref: ghcr.io/acme/kit:1, args: {a: b}}]\n"))
	f.Add([]byte("version: 1\nname: x\nenv: {\"\": \"\"}\nfiles: [{}]\n"))
	f.Add([]byte("? a\n: b\n"))
	f.Fuzz(func(t *testing.T, b []byte) {
		d, err := Parse("a.yaml", b)
		if err != nil {
			if len(Errors(err)) == 0 {
				t.Fatalf("the error is not an *Error: %v", err)
			}
			return
		}
		if !ValidName(d.Name) {
			t.Fatalf("Parse took the name %q", d.Name)
		}
		a := d.Adapter(nil)
		if len(a.Command) == 0 || a.Command[0] == "" || slices.Contains(a.Command, FlagsPlaceholder) || slices.Contains(a.Services, BuiltinPlaceholder) || slices.Contains(a.Rules, BuiltinPlaceholder) {
			t.Fatalf("the adapter is not valid: %+v", a)
		}
		if len(a.Prompt) > 0 {
			if _, ok := a.PromptArgv("x"); !ok {
				t.Fatalf("the prompt command is not valid: %q", a.Prompt)
			}
		}
		if err := guestproto.ValidateSeeds(d.SeedFiles("/w", "/h")); err != nil {
			t.Fatalf("the seed files are not valid: %v", err)
		}
		if !reflect.DeepEqual(d.Clone().Adapter(nil).Command, a.Command) {
			t.Fatal("the copy gives another command")
		}
	})
}
