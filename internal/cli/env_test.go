package cli

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/itbm-labs/sandpit/internal/envfile"
	"github.com/itbm-labs/sandpit/internal/shellquote"
	"github.com/itbm-labs/sandpit/pkg/api"
	"github.com/itbm-labs/sandpit/pkg/client/clienttest"
)

// envFile is a test environment file with two entries.
const envFile = `version: 1
sandboxes:
  web:
    agent: claude
    name: web-dev
    ports: ["8080:3000"]
    network:
      allow: [registry.npmjs.org]
    setup:
      - npm ci
      - make build
  db:
    agent: shell
    name: db-dev
    mode: mountless
`

// envSecretFile has an entry with a custom secret.
const envSecretFile = `version: 1
sandboxes:
  web:
    agent: claude
    name: web-dev
    secrets:
      custom:
        stripe: {host: api.stripe.com, env: [STRIPE_KEY]}
`

// envSecretValue is the value of the custom secret of the tests.
const envSecretValue = "sk-test-env-0123456789"

// setupRecorder records the commands of the setup lines in the fake
// daemon.
type setupRecorder struct {
	mu   sync.Mutex
	cmds []string
	// out is the output of each command, by the text of the command.
	out map[string]string
	// fail is the exit code of each command, by the text of the command.
	fail map[string]int
}

func (r *setupRecorder) run(x *clienttest.ExecIO) int {
	if len(x.Cmd) == 0 {
		// The agent session.
		return 0
	}
	cmd := strings.Join(x.Cmd, " ")
	r.mu.Lock()
	r.cmds = append(r.cmds, cmd)
	out, code := r.out[cmd], r.fail[cmd]
	r.mu.Unlock()
	if out != "" {
		_, _ = io.WriteString(x.Stdout, out)
	}
	return code
}

func (r *setupRecorder) list() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.cmds)
}

// envHarness returns a harness whose current folder is a project folder
// with the file text as sandpit.yaml, and the recorder of the setup lines.
func envHarness(t *testing.T, text string) (*harness, *setupRecorder) {
	t.Helper()
	h := newHarness(t)
	h.wd = h.workspace("proj")
	h.writeEnv(t, text)
	r := &setupRecorder{out: map[string]string{}, fail: map[string]int{}}
	h.srv.Lock()
	h.srv.ExecFunc = r.run
	h.srv.Unlock()
	return h, r
}

// writeEnv writes text to sandpit.yaml in the current folder.
func (h *harness) writeEnv(t *testing.T, text string) string {
	t.Helper()
	p := filepath.Join(h.wd, "sandpit.yaml")
	if err := os.WriteFile(p, []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

// envSandboxes returns the names of the sandboxes of the fake daemon.
func (h *harness) envSandboxes() []string {
	h.srv.Lock()
	defer h.srv.Unlock()
	var out []string
	for _, sb := range h.srv.Sandboxes {
		out = append(out, sb.Name)
	}
	slices.Sort(out)
	return out
}

// envRules returns the hosts of the env rules of the sandbox name.
func (h *harness) envRules(name string) []string {
	h.srv.Lock()
	defer h.srv.Unlock()
	var out []string
	for _, r := range h.srv.Rules {
		if r.Source == api.PolicyRuleSourceEnv && str(r.Sandbox) == name {
			out = append(out, strings.Join(r.Hosts, ","))
		}
	}
	slices.Sort(out)
	return out
}

// trustState returns the trust state of the file at path in the trust
// store of the harness.
func (h *harness) trustState(t *testing.T, path string) envfile.TrustState {
	t.Helper()
	b, err := os.ReadFile(h.paths.EnvTrustFile())
	if os.IsNotExist(err) {
		return envfile.TrustNew
	}
	if err != nil {
		t.Fatal(err)
	}
	var tf struct {
		Files map[string]struct {
			SHA256 string `json:"sha256"`
		} `json:"files"`
	}
	if err := json.Unmarshal(b, &tf); err != nil {
		t.Fatal(err)
	}
	if _, ok := tf.Files[path]; ok {
		return envfile.TrustTrusted
	}
	return envfile.TrustNew
}

// resultRows returns the table rows of the output, with no header.
func resultRows(out string) [][]string {
	var rows [][]string
	for i, line := range strings.Split(strings.TrimSpace(out), "\n") {
		if i == 0 || line == "" {
			continue
		}
		rows = append(rows, strings.Fields(line))
	}
	return rows
}

func TestEnvUpCreatesAndIsIdempotent(t *testing.T) {
	h, rec := envHarness(t, envFile)
	file := filepath.Join(h.wd, "sandpit.yaml")
	h.mustRun(0, "env", "up", "--yes")

	if got := h.envSandboxes(); !slices.Equal(got, []string{"db-dev", "web-dev"}) {
		t.Fatalf("sandboxes %v", got)
	}
	creates := h.srv.RequestsTo("POST", "/v1/sandboxes")
	if len(creates) != 2 {
		t.Fatalf("%d creates, want 2", len(creates))
	}
	var req api.SandboxCreate
	if err := json.Unmarshal(creates[0].Body, &req); err != nil {
		t.Fatal(err)
	}
	if req.Labels == nil || (*req.Labels)[envfile.LabelFile] != file || (*req.Labels)[envfile.LabelKey] != "web" {
		t.Errorf("labels of the create %v", req.Labels)
	}
	if req.Workspace == nil || *req.Workspace != h.wd {
		t.Errorf("workspace %v, want %s", req.Workspace, h.wd)
	}
	if got := h.envRules("web-dev"); !slices.Equal(got, []string{"registry.npmjs.org"}) {
		t.Errorf("env rules %v", got)
	}
	if got := rec.list(); !slices.Equal(got, []string{"sh -c npm ci", "sh -c make build"}) {
		t.Errorf("setup commands %v", got)
	}
	rows := resultRows(h.out())
	want := [][]string{{"web", "web-dev", "running", "created"}, {"db", "db-dev", "running", "created"}}
	if !slices.EqualFunc(rows, want, slices.Equal) {
		t.Errorf("rows %q, want %q\n%s", rows, want, h.out())
	}
	if !strings.HasPrefix(h.out(), "KEY") {
		t.Errorf("no header:\n%s", h.out())
	}
	if !strings.Contains(h.errs(), "web: Running setup line 1 of 2") {
		t.Errorf("no progress on stderr:\n%s", h.errs())
	}
	if h.trustState(t, file) != envfile.TrustTrusted {
		t.Error("--yes did not trust the file")
	}

	// The second up asks nothing (the file is trusted), changes nothing
	// and does not run the setup again.
	h.mustRun(0, "env", "up")
	rows = resultRows(h.out())
	want = [][]string{{"web", "web-dev", "running", "unchanged"}, {"db", "db-dev", "running", "unchanged"}}
	if !slices.EqualFunc(rows, want, slices.Equal) {
		t.Errorf("rows of the second up %q, want %q", rows, want)
	}
	if n := len(h.srv.RequestsTo("POST", "/v1/sandboxes")); n != 2 {
		t.Errorf("%d creates after the second up, want 2", n)
	}
	if got := rec.list(); len(got) != 2 {
		t.Errorf("the setup ran again: %v", got)
	}
	if strings.Contains(h.errs(), "Plan for") {
		t.Errorf("the second up showed the plan of a trusted file:\n%s", h.errs())
	}
}

func TestEnvUpAsksForNewFile(t *testing.T) {
	h, _ := envHarness(t, envFile)
	file := filepath.Join(h.wd, "sandpit.yaml")

	// No terminal: stop with exit 125 and the command to run.
	h.mustRun(exitSandpit, "env", "up")
	for _, want := range []string{
		"Plan for " + file + " (you did not accept this file before)",
		"web: create the sandbox web-dev",
		`! add the env rule: allow network "registry.npmjs.org"`,
		`- run once in the guest: "npm ci"`,
		"A line that starts with ! widens what a sandbox can do",
		"Hint: Examine the plan above. Then run: sandpit env up --yes",
	} {
		if !strings.Contains(h.errs(), want) {
			t.Errorf("no %q in stderr:\n%s", want, h.errs())
		}
	}
	if n := len(h.srv.RequestsTo("POST", "/v1/sandboxes")); n != 0 {
		t.Fatalf("%d creates with no answer", n)
	}

	// --no-input stops also in a terminal.
	h.term.isTerm = true
	h.mustRun(exitSandpit, "--no-input", "env", "up", "web", "-f", file)
	if !strings.Contains(h.errs(), "Then run: sandpit env up --yes -f "+file+" web") {
		t.Errorf("the hint has no -f and KEY:\n%s", h.errs())
	}

	// The answer no changes nothing and trusts nothing.
	h.stdin = strings.NewReader("n\n")
	h.mustRun(exitFailed, "env", "up")
	if !strings.Contains(h.errs(), "Apply this plan, and trust this version of the file? [y/N]") || !strings.Contains(h.errs(), "Error: cancelled") {
		t.Errorf("stderr after no:\n%s", h.errs())
	}
	if n := len(h.srv.RequestsTo("POST", "/v1/sandboxes")); n != 0 || h.trustState(t, file) != envfile.TrustNew {
		t.Fatalf("the answer no changed something: %d creates", n)
	}

	// The answer yes applies and trusts the file.
	h.stdin = strings.NewReader("y\n")
	h.mustRun(0, "env", "up")
	if got := h.envSandboxes(); len(got) != 2 || h.trustState(t, file) != envfile.TrustTrusted {
		t.Fatalf("after yes: sandboxes %v", got)
	}

	// A changed file asks again.
	h.term.isTerm = false
	h.writeEnv(t, strings.Replace(envFile, "allow: [registry.npmjs.org]", "allow: [registry.npmjs.org, api.github.com]", 1))
	h.mustRun(exitSandpit, "env", "up")
	for _, want := range []string{"(the file changed after you accepted it)", "web: change the sandbox web-dev", `! add the env rule: allow network "api.github.com"`, "db: no change to the sandbox db-dev"} {
		if !strings.Contains(h.errs(), want) {
			t.Errorf("no %q in stderr:\n%s", want, h.errs())
		}
	}
	if got := h.envRules("web-dev"); !slices.Equal(got, []string{"registry.npmjs.org"}) {
		t.Errorf("the rules changed with no answer: %v", got)
	}
	h.mustRun(0, "env", "up", "--yes")
	if got := h.envRules("web-dev"); !slices.Equal(got, []string{"api.github.com", "registry.npmjs.org"}) {
		t.Errorf("env rules after --yes: %v", got)
	}
	if rows := resultRows(h.out()); len(rows) != 2 || rows[0][3] != "updated" || rows[1][3] != "unchanged" {
		t.Errorf("rows %q", rows)
	}
}

func TestEnvUpDryRun(t *testing.T) {
	h, _ := envHarness(t, envFile)
	file := filepath.Join(h.wd, "sandpit.yaml")
	h.mustRun(0, "env", "up", "--dry-run")
	if !strings.Contains(h.out(), "Plan for "+file) || !strings.Contains(h.out(), "web: create the sandbox web-dev") {
		t.Errorf("no plan on stdout:\n%s", h.out())
	}
	h.mustRun(0, "--format", "json", "env", "up", "--dry-run", "web")
	var p struct {
		File   string `json:"file"`
		Trust  string `json:"trust"`
		Digest string `json:"digest"`
		Items  []struct {
			Key     string `json:"key"`
			Name    string `json:"name"`
			Action  string `json:"action"`
			Changes []struct {
				Text      string `json:"text"`
				Sensitive bool   `json:"sensitive"`
			} `json:"changes"`
			Sensitive []string `json:"sensitive"`
		} `json:"items"`
	}
	if err := json.Unmarshal([]byte(h.out()), &p); err != nil {
		t.Fatalf("JSON plan: %v\n%s", err, h.out())
	}
	if p.File != file || p.Trust != "new" || !strings.HasPrefix(p.Digest, "sha256:") || len(p.Items) != 1 {
		t.Fatalf("plan %+v", p)
	}
	it := p.Items[0]
	if it.Key != "web" || it.Name != "web-dev" || it.Action != "create" || !slices.Contains(it.Sensitive, `network rule: allow "registry.npmjs.org"`) {
		t.Errorf("item %+v", it)
	}
	if !slices.ContainsFunc(it.Changes, func(c struct {
		Text      string `json:"text"`
		Sensitive bool   `json:"sensitive"`
	}) bool {
		return c.Sensitive && strings.Contains(c.Text, "add the env rule")
	}) {
		t.Errorf("no sensitive rule change: %+v", it.Changes)
	}
	// A dry run changes nothing and trusts nothing.
	for _, m := range []string{"POST", "PUT", "DELETE"} {
		for _, r := range h.srv.Requests {
			if r.Method == m {
				t.Errorf("dry run sent %s %s", r.Method, r.Path)
			}
		}
	}
	if h.trustState(t, file) != envfile.TrustNew {
		t.Error("the dry run trusted the file")
	}
}

// The local file changes the plan, and a change of it asks again.
func TestEnvUpLocalFile(t *testing.T) {
	h, _ := envHarness(t, "version: 1\nsandboxes:\n  web: {agent: claude, name: web-dev, ports: [\"8080:3000\"]}\n")
	local := filepath.Join(h.wd, "sandpit.local.yaml")
	write := func(text string) {
		t.Helper()
		if err := os.WriteFile(local, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	h.mustRun(0, "env", "up", "--yes")
	h.mustRun(0, "env", "up", "--no-input")
	write("sandboxes: {web: {ports: [\"18080:3000\"]}}\n")
	if code := h.run("env", "up", "--no-input"); code != 125 || !strings.Contains(h.errs(), "sandpit.yaml with your local file "+local+" (the file changed after you accepted it)") {
		t.Fatalf("exit %d, %q", code, h.errs())
	}
	h.mustRun(0, "--format", "json", "env", "up", "--dry-run")
	if name, err := json.Marshal(local); err != nil || !strings.Contains(h.out(), `"local_file": `+string(name)) {
		t.Errorf("JSON plan: %s", h.out())
	}
	h.mustRun(0, "env", "up", "--yes")
	h.mustRun(0, "port", "ls", "web-dev")
	if !strings.Contains(h.out(), "18080") {
		t.Errorf("ports: %s", h.out())
	}
	h.mustRun(0, "env", "up", "--yes")
	if strings.Contains(h.errs(), "Git tracks") {
		t.Errorf("a warning with no Git: %q", h.errs())
	}
	write("sandboxes: {web: {agnet: x}}\n")
	if code := h.run("env", "down"); code != 125 || !strings.Contains(h.errs(), local+":1:19: sandboxes.web: unknown key") {
		t.Errorf("exit %d, %q", code, h.errs())
	}

	// A warning when Git tracks the file.
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("no git")
	}
	write("version: 1\n")
	for _, args := range [][]string{{"init", "-q"}, {"add", "sandpit.local.yaml"}} {
		if out, err := exec.Command("git", append([]string{"-C", h.wd}, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v: %s", args, err, out)
		}
	}
	h.mustRun(0, "env", "up", "--dry-run")
	if !strings.Contains(h.errs(), "Warning: Git tracks "+local) || !strings.Contains(h.errs(), "git rm --cached") {
		t.Errorf("stderr = %q", h.errs())
	}
}

func TestEnvUpJSON(t *testing.T) {
	h, _ := envHarness(t, envFile)
	h.mustRun(0, "--format", "json", "env", "up", "--yes", "web")
	var res struct {
		File  string `json:"file"`
		Items []struct {
			Key    string `json:"key"`
			Name   string `json:"name"`
			State  string `json:"state"`
			Action string `json:"action"`
			Setup  int    `json:"setup"`
		} `json:"items"`
	}
	if err := json.Unmarshal([]byte(h.out()), &res); err != nil {
		t.Fatalf("JSON result: %v\n%s", err, h.out())
	}
	if res.File != filepath.Join(h.wd, "sandpit.yaml") || len(res.Items) != 1 {
		t.Fatalf("result %+v", res)
	}
	if it := res.Items[0]; it.Key != "web" || it.Name != "web-dev" || it.State != "running" || it.Action != "created" || it.Setup != 2 {
		t.Errorf("item %+v", it)
	}
	// The plan of the new file goes to stderr, so stdout has only JSON.
	if !strings.Contains(h.errs(), "Plan for") {
		t.Errorf("no plan on stderr:\n%s", h.errs())
	}

	h.mustRun(0, "-q", "env", "up")
	if got := strings.Fields(h.out()); !slices.Equal(got, []string{"web-dev", "db-dev"}) {
		t.Errorf("--quiet output %q", got)
	}
}

func TestEnvUpSecretPrompt(t *testing.T) {
	h, _ := envHarness(t, envSecretFile)
	h.term.isTerm = true
	h.term.password = "  " + envSecretValue + "\n"
	h.mustRun(0, "env", "up", "--yes")
	if !strings.Contains(h.errs(), `Value of the custom secret stripe for the host "api.stripe.com" (entry web) (no echo): `) {
		t.Errorf("no prompt for the secret:\n%s", h.errs())
	}
	if strings.Contains(h.out()+h.errs(), envSecretValue) {
		t.Fatalf("the output has the secret value:\n%s\n%s", h.out(), h.errs())
	}
	h.srv.Lock()
	got, spec := h.srv.SecretValues["web-dev/stripe"], h.srv.CustomSecrets["web-dev/stripe"]
	h.srv.Unlock()
	if got != envSecretValue {
		t.Errorf("the daemon got the value %q, want %q", got, envSecretValue)
	}
	if !slices.Equal(strs(spec.Hosts), []string{"api.stripe.com"}) || spec.Env == nil || !slices.Equal(*spec.Env, []string{"STRIPE_KEY"}) {
		t.Errorf("custom secret %+v", spec)
	}
	h.term.mu.Lock()
	raw, restored := h.term.raw, h.term.restored
	h.term.mu.Unlock()
	if raw != 1 || restored != 1 {
		t.Errorf("the terminal went to raw mode %d times and back %d times, want 1", raw, restored)
	}

	// The secret has a value now, so up does not ask again.
	h.term.password = ""
	h.mustRun(0, "env", "up")
	if strings.Contains(h.errs(), "no echo") {
		t.Errorf("up asked again:\n%s", h.errs())
	}
}

func TestEnvUpSecretNoInput(t *testing.T) {
	h, _ := envHarness(t, envSecretFile)
	h.mustRun(exitSandpit, "env", "up", "--yes")
	if !strings.Contains(h.errs(), "the custom secret stripe of the entry web needs a value") || !strings.Contains(h.errs(), "Hint: Run the command in a terminal") {
		t.Errorf("stderr does not name the secret:\n%s", h.errs())
	}
	if n := len(h.srv.RequestsTo("POST", "/v1/sandboxes")); n != 0 {
		t.Errorf("%d creates with no secret value", n)
	}
	if rows := resultRows(h.out()); len(rows) != 1 || rows[0][0] != "web" || rows[0][len(rows[0])-1] != "failed" {
		t.Errorf("rows %q", rows)
	}

	// A short value is refused, and nothing is created.
	h.term.isTerm = true
	h.term.password = "short"
	h.mustRun(exitSandpit, "env", "up", "--yes")
	if !strings.Contains(h.errs(), "must have at least 8 bytes") || strings.Contains(h.errs(), "short\n") {
		t.Errorf("stderr:\n%s", h.errs())
	}
	if n := len(h.srv.RequestsTo("POST", "/v1/sandboxes")); n != 0 {
		t.Errorf("%d creates with a short value", n)
	}
}

func TestEnvUpDriftAndRecreate(t *testing.T) {
	h, _ := envHarness(t, envFile)
	file := filepath.Join(h.wd, "sandpit.yaml")
	h.mustRun(0, "env", "up", "--yes", "web")
	// The file asks for another template than the sandbox has.
	h.writeEnv(t, strings.Replace(envFile, "    name: web-dev\n", "    name: web-dev\n    template: my-tools:1\n", 1))
	h.mustRun(0, "env", "up", "--yes", "web")
	if !strings.Contains(h.errs(), "Warning: web: drift: template is") || !strings.Contains(h.errs(), "Recreate the sandbox to change it") {
		t.Errorf("no drift warning:\n%s", h.errs())
	}
	if n := len(h.srv.RequestsTo("POST", "/v1/sandboxes")); n != 1 {
		t.Errorf("%d creates with no --recreate", n)
	}

	// --recreate asks; with --no-input and no --yes it stops.
	h.mustRun(exitSandpit, "--no-input", "env", "up", "--recreate", "web")
	if !strings.Contains(h.errs(), "Remove sandbox web-dev and create it again?") || !strings.Contains(h.errs(), "add --yes") {
		t.Errorf("stderr:\n%s", h.errs())
	}
	if n := len(h.srv.RequestsTo("DELETE", "/v1/sandboxes/web-dev")); n != 0 {
		t.Fatalf("%d removals with no answer", n)
	}
	h.mustRun(0, "env", "up", "--dry-run", "--recreate", "-f", file)
	if !strings.Contains(h.out(), "web: remove the sandbox web-dev and create it again, after a question") {
		t.Errorf("dry run of a recreate:\n%s", h.out())
	}
	h.term.isTerm = true
	h.stdin = strings.NewReader("y\n")
	h.mustRun(0, "env", "up", "--recreate", "web")
	if n := len(h.srv.RequestsTo("POST", "/v1/sandboxes")); n != 2 {
		t.Errorf("%d creates after the recreate, want 2", n)
	}
	if rows := resultRows(h.out()); len(rows) != 1 || rows[0][3] != "recreated" {
		t.Errorf("rows %q", rows)
	}
}

func TestEnvDown(t *testing.T) {
	h, _ := envHarness(t, envFile)
	h.mustRun(0, "env", "up", "--yes")

	h.mustRun(0, "env", "down")
	want := [][]string{{"web", "web-dev", "stopped", "stopped"}, {"db", "db-dev", "stopped", "stopped"}}
	if rows := resultRows(h.out()); !slices.EqualFunc(rows, want, slices.Equal) {
		t.Errorf("rows %q, want %q", rows, want)
	}
	h.mustRun(0, "env", "down", "web")
	if rows := resultRows(h.out()); len(rows) != 1 || rows[0][3] != "unchanged" {
		t.Errorf("rows of a second down %q", rows)
	}

	// --rm asks; with no terminal it stops with the command to run.
	h.mustRun(exitSandpit, "env", "down", "--rm")
	if !strings.Contains(h.errs(), "Remove the sandboxes web-dev, db-dev and their disks?") || !strings.Contains(h.errs(), "Hint: Run: sandpit env down --rm --yes") {
		t.Errorf("stderr:\n%s", h.errs())
	}
	h.term.isTerm = true
	h.stdin = strings.NewReader("no\n")
	h.mustRun(exitFailed, "env", "down", "--rm")
	if got := h.envSandboxes(); len(got) != 2 {
		t.Fatalf("the answer no removed sandboxes: %v", got)
	}
	h.mustRun(0, "--format", "json", "env", "down", "--rm", "--yes")
	var res struct {
		Items []envfile.ResultItem `json:"items"`
	}
	if err := json.Unmarshal([]byte(h.out()), &res); err != nil || len(res.Items) != 2 || res.Items[0].Action != "removed" || res.Items[1].Action != "removed" {
		t.Fatalf("JSON result %v: %s", err, h.out())
	}
	if got := h.envSandboxes(); len(got) != 0 {
		t.Errorf("sandboxes after down --rm: %v", got)
	}
	h.mustRun(0, "env", "down")
	want = [][]string{{"web", "-", "-", "missing"}, {"db", "-", "-", "missing"}}
	if rows := resultRows(h.out()); !slices.EqualFunc(rows, want, slices.Equal) {
		t.Errorf("rows %q, want %q", rows, want)
	}
}

func TestEnvFileLookup(t *testing.T) {
	h, _ := envHarness(t, envFile)
	file := filepath.Join(h.wd, "sandpit.yaml")
	sub := filepath.Join(h.wd, "src", "pkg")
	if err := os.MkdirAll(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	// From a sub folder, up finds the file in a parent folder.
	h.wd = sub
	h.mustRun(0, "env", "up", "--dry-run")
	if !strings.Contains(h.out(), "Plan for "+file) {
		t.Errorf("the file in the parent folder was not found:\n%s", h.out())
	}
	// The search stops at a .git folder.
	if err := os.Mkdir(filepath.Join(sub, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	h.mustRun(exitSandpit, "env", "up", "--dry-run")
	if !strings.Contains(h.errs(), "no sandpit.yaml found") || !strings.Contains(h.errs(), "-f FILE") {
		t.Errorf("stderr:\n%s", h.errs())
	}
	// -f gives the file, relative to the current folder.
	h.mustRun(0, "env", "up", "--dry-run", "-f", "../../sandpit.yaml")
	if !strings.Contains(h.out(), "Plan for "+file) {
		t.Errorf("-f:\n%s", h.out())
	}
	h.mustRun(exitSandpit, "env", "up", "-f", "nosuch.yaml")
	if !strings.Contains(h.errs(), "does not exist") {
		t.Errorf("stderr:\n%s", h.errs())
	}
	// An unknown KEY is a usage error.
	h.mustRun(exitSandpit, "env", "down", "nosuch", "-f", file)
	if !strings.Contains(h.errs(), `has no entry "nosuch"; the entries are web, db`) || !strings.Contains(h.errs(), "Run 'sandpit env down --help'") {
		t.Errorf("stderr:\n%s", h.errs())
	}
}

func TestEnvFileErrors(t *testing.T) {
	h, _ := envHarness(t, "version: 1\nsandboxes:\n  web:\n    agent: claude\n    lifecycle: [rm -rf /]\n")
	h.mustRun(exitSandpit, "env", "up", "--yes")
	if !strings.Contains(h.errs(), "sandpit.yaml:5:5:") || !strings.Contains(h.errs(), "lifecycle") || !strings.Contains(h.errs(), "Hint: Correct the file") {
		t.Errorf("stderr:\n%s", h.errs())
	}
	// An env variable of a credential service is refused by the plan.
	h.srv.Lock()
	h.srv.Services = []api.Service{{Name: "anthropic", Env: []string{"ANTHROPIC_API_KEY"}}}
	h.srv.Unlock()
	h.writeEnv(t, "version: 1\nsandboxes:\n  web:\n    agent: claude\n    env: {ANTHROPIC_API_KEY: x}\n")
	h.mustRun(exitSandpit, "env", "up", "--yes")
	if !strings.Contains(h.errs(), "ANTHROPIC_API_KEY is a guest variable of the service anthropic") {
		t.Errorf("stderr:\n%s", h.errs())
	}
	if n := len(h.srv.RequestsTo("POST", "/v1/sandboxes")); n != 0 {
		t.Errorf("%d creates", n)
	}
}

func TestEnvUpBadTrustStore(t *testing.T) {
	h, _ := envHarness(t, envFile)
	p := h.paths.EnvTrustFile()
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte("not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	h.mustRun(exitSandpit, "env", "up", "--yes")
	if !strings.Contains(h.errs(), "cannot read the trust store") || !strings.Contains(h.errs(), "Hint: Correct or remove "+p) {
		t.Errorf("stderr:\n%s", h.errs())
	}
	if n := len(h.srv.RequestsTo("POST", "/v1/sandboxes")); n != 0 {
		t.Errorf("%d creates with a bad trust store", n)
	}
	// A dry run still shows the plan.
	h.mustRun(0, "env", "up", "--dry-run")
	if !strings.Contains(h.out(), "(the trust store cannot be read)") || !strings.Contains(h.errs(), "Warning: cannot read the trust store") {
		t.Errorf("dry run:\nstdout: %s\nstderr: %s", h.out(), h.errs())
	}
}

func TestEnvUpSetupOutput(t *testing.T) {
	h, rec := envHarness(t, envFile)
	rec.out["sh -c npm ci"] = "added \x1b[31m3 packages\u202e\nno new line"
	rec.fail["sh -c make build"] = 2
	h.mustRun(exitFailed, "env", "up", "--yes", "web")
	errs := h.errs()
	if strings.ContainsAny(errs, "\x1b\u202e") {
		t.Fatalf("raw control characters from the guest on stderr: %q", errs)
	}
	if !strings.Contains(errs, `added \x1b[31m3 packages\u202e`+"\nno new line\nweb: Running setup line 2 of 2") {
		t.Errorf("setup output not escaped or not ended:\n%q", errs)
	}
	if !strings.Contains(errs, "Error: web: setup line 2 exited with code 2") {
		t.Errorf("no error for the setup line:\n%s", errs)
	}
	if !strings.Contains(errs, "exited with code 2 (make build). The sandbox stays.") {
		t.Errorf("no text of the setup line:\n%s", errs)
	}
	// The sandbox stays after a failed setup line.
	if got := h.envSandboxes(); !slices.Equal(got, []string{"web-dev"}) {
		t.Errorf("sandboxes %v", got)
	}
	if rows := resultRows(h.out()); len(rows) != 1 || rows[0][3] != "created" {
		t.Errorf("rows %q", rows)
	}
}

// When more than one entry fails, each hint comes after its own error.
func TestEnvUpHints(t *testing.T) {
	h, rec := envHarness(t, `version: 1
sandboxes:
  api:
    agent: codex
    mode: mountless
    secrets:
      custom:
        stripe: {host: api.stripe.com}
  web:
    agent: claude
    setup: ["npm ci"]
`)
	rec.fail["sh -c npm ci"] = 2
	h.mustRun(exitSandpit, "env", "up", "--yes")
	want := regexp.MustCompile(`Error: api: [^\n]* needs a value\nHint: Run the command in a terminal[^\n]*\nError: web: setup line 1 [^\n]*\n$`)
	if !want.MatchString(h.errs()) {
		t.Errorf("stderr:\n%s", h.errs())
	}
}

func TestEnvCommandHint(t *testing.T) {
	f := &envfile.File{Path: "/home/me/my app/sandpit.yaml"}
	if got := envCommand("up", f, true, []string{"web"}, "--yes", true); got != "sandpit env up --yes --recreate -f "+shellQuoted("/home/me/my app/sandpit.yaml")+" web" {
		t.Errorf("got %s", got)
	}
	if got := envCommand("down", f, false, nil, "--rm --yes", false); got != "sandpit env down --rm --yes" {
		t.Errorf("got %s", got)
	}
	want := `'it'\''s'`
	if runtime.GOOS == "windows" {
		want = `"it's"`
	}
	if got := shellquote.Word("it's"); got != want {
		t.Errorf("got %s", got)
	}
}

// envMCPFile has an MCP server for the entry web, and none for db.
const envMCPFile = `version: 1
mcp:
  servers:
    - name: tracker
      url: https://mcp.example.test/u/abc123secret/mcp
      headers: {X-Team: %s}
sandboxes:
  web:
    agent: claude
    name: web-dev
  db:
    agent: shell
    name: db-dev
    mode: mountless
    mcp: []
`

// envMCP returns "name source approved X-Team" for each MCP server
// definition of the fake daemon in the scope of the sandbox name.
func (h *harness) envMCP(name string) []string {
	var out []string
	for _, m := range h.srv.MCPServers() {
		if str(m.Scope) != name {
			continue
		}
		team := ""
		if m.Headers != nil {
			team = (*m.Headers)["X-Team"]
		}
		out = append(out, strings.Join([]string{str(m.Name), string(*m.Source), strconv.FormatBool(*m.Approved), team}, " "))
	}
	return out
}

func TestEnvUpMCP(t *testing.T) {
	h, _ := envHarness(t, fmt.Sprintf(envMCPFile, "web"))

	// The plan defines the MCP server for web only. It names the host of
	// the server, not its URL.
	type planItem struct {
		Key       string   `json:"key"`
		Sensitive []string `json:"sensitive"`
		MCP       []struct {
			Name   string `json:"name"`
			Action string `json:"action"`
			Reason string `json:"reason"`
		} `json:"mcp"`
	}
	plan := func() []planItem {
		t.Helper()
		h.mustRun(0, "--format", "json", "env", "up", "--dry-run")
		var p struct {
			Items []planItem `json:"items"`
		}
		if err := json.Unmarshal([]byte(h.out()), &p); err != nil || len(p.Items) != 2 {
			t.Fatalf("JSON plan %v:\n%s", err, h.out())
		}
		return p.Items
	}
	items := plan()
	if web := items[0]; len(web.MCP) != 1 || web.MCP[0].Name != "tracker" || web.MCP[0].Action != "define" || web.MCP[0].Reason != "new" ||
		!slices.Contains(web.Sensitive, "MCP server tracker: connects to https://mcp.example.test") {
		t.Errorf("plan of web %+v", web)
	}
	if db := items[1]; len(db.MCP) != 0 {
		t.Errorf("plan of db %+v", db)
	}
	h.mustRun(0, "env", "up", "--dry-run")
	if strings.Contains(h.out(), "abc123secret") {
		t.Errorf("the plan shows the path of the URL:\n%s", h.out())
	}

	// Up defines the server with the source env, and it waits for an
	// approval.
	h.mustRun(0, "--format", "json", "env", "up", "--yes")
	var res struct {
		Items []envfile.ResultItem `json:"items"`
	}
	if err := json.Unmarshal([]byte(h.out()), &res); err != nil || len(res.Items) != 2 ||
		!slices.Equal(res.Items[0].MCPApproval, []string{"tracker"}) || len(res.Items[1].MCPApproval) != 0 {
		t.Fatalf("JSON result %v:\n%s", err, h.out())
	}
	if !strings.Contains(h.errs(), "the MCP server tracker waits for an approval. Check it and approve it with: sandpit mcp approve tracker --sandbox web-dev") {
		t.Errorf("no approval warning:\n%s", h.errs())
	}
	if got := h.envMCP("web-dev"); !slices.Equal(got, []string{"tracker env false web"}) {
		t.Errorf("MCP servers of web-dev %v", got)
	}
	if got := h.envMCP("db-dev"); len(got) != 0 {
		t.Errorf("MCP servers of db-dev %v", got)
	}

	// After the approval, up keeps it.
	h.mustRun(0, "mcp", "approve", "tracker", "--sandbox", "web-dev", "--yes")
	h.mustRun(0, "env", "up")
	if rows := resultRows(h.out()); len(rows) != 2 || rows[0][3] != "unchanged" || strings.Contains(h.errs(), "waits for an approval") {
		t.Errorf("up after the approval: %q\n%s", rows, h.errs())
	}
	if got := h.envMCP("web-dev"); !slices.Equal(got, []string{"tracker env true web"}) {
		t.Errorf("MCP servers after the approval %v", got)
	}

	// A change of the server needs a new approval.
	h.writeEnv(t, fmt.Sprintf(envMCPFile, "api"))
	if items := plan(); len(items[0].MCP) != 1 || items[0].MCP[0].Reason != "changed" {
		t.Errorf("plan of the change %+v", items[0])
	}
	h.mustRun(0, "env", "up", "--yes")
	if rows := resultRows(h.out()); len(rows) != 2 || rows[0][3] != "updated" {
		t.Errorf("up of the change: %q", rows)
	}
	if got := h.envMCP("web-dev"); !slices.Equal(got, []string{"tracker env false api"}) {
		t.Errorf("MCP servers after the change %v", got)
	}

	// A server of the file that the user added is not changed.
	h.srv.AddMCPServer(api.McpServer{Name: ptr("tracker"), Scope: ptr("db-dev"), Transport: api.McpTransportHTTP,
		Url: ptr("https://mine.example.test/mcp")})
	h.writeEnv(t, strings.Replace(fmt.Sprintf(envMCPFile, "api"), "    mcp: []\n", "", 1))
	h.mustRun(0, "env", "up", "--yes")
	if !strings.Contains(h.errs(), "sandbox db-dev already has the MCP server tracker, which did not come from an environment file") {
		t.Errorf("no warning for the user definition:\n%s", h.errs())
	}
	if got := h.envMCP("db-dev"); !slices.Equal(got, []string{"tracker user true "}) {
		t.Errorf("MCP servers of db-dev %v", got)
	}

	// With no MCP server in the file, up removes the definition from the
	// file, and keeps the definition of the user.
	h.writeEnv(t, envFile)
	h.mustRun(0, "env", "up", "--yes")
	if got := h.envMCP("web-dev"); len(got) != 0 {
		t.Errorf("MCP servers of web-dev after the removal from the file %v", got)
	}
	if got := h.envMCP("db-dev"); len(got) != 1 {
		t.Errorf("MCP servers of db-dev after the removal from the file %v", got)
	}

	// Down --rm removes the definitions from the file.
	h.writeEnv(t, fmt.Sprintf(envMCPFile, "web"))
	h.mustRun(0, "env", "up", "--yes")
	h.mustRun(0, "env", "down")
	if got := h.envMCP("web-dev"); len(got) != 1 {
		t.Errorf("MCP servers of web-dev after down %v", got)
	}
	h.mustRun(0, "env", "down", "--rm", "--yes")
	if got := h.envMCP("web-dev"); len(got) != 0 {
		t.Errorf("MCP servers of web-dev after down --rm %v", got)
	}
}
