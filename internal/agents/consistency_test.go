package agents_test

import (
	"encoding/json"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"testing"

	"go.yaml.in/yaml/v3"

	"github.com/itbm-labs/sandpit/internal/agents"
	"github.com/itbm-labs/sandpit/internal/credentials"
	"github.com/itbm-labs/sandpit/internal/policy"
	officialtemplates "github.com/itbm-labs/sandpit/templates"
)

// The tests in this file check that the adapters, the template Dockerfiles
// in templates/, the bake file and the templates workflow agree.

const (
	// baseImage is the default base template, the default of
	// ARG BASE_IMAGE in each agent Dockerfile.
	baseImage    = "ghcr.io/itbm-labs/sandpit/base:1-docker"
	baseTemplate = "base"
	bakeFile     = "templates/docker-bake.hcl"
	workflowFile = ".github/workflows/templates.yml"
)

// versionRe is the version of an agent. The version of Cursor CLI is a date
// and a commit.
var (
	versionRe       = regexp.MustCompile(`^v?\d+\.\d+\.\d+$`)
	cursorVersionRe = regexp.MustCompile(`^\d{4}\.\d{2}\.\d{2}-[0-9a-f]{7,40}$`)
)

// repoRoot is the root of the repository, from the folder of this package.
var repoRoot = filepath.Join("..", "..")

// templateDir returns the folder in templates/ of an official template
// reference: "base" for the base image, and for example "copilot" for the
// derived name of the copilot template of this version and the default
// base image.
func templateDir(ref string) (string, bool) {
	if ref == baseImage {
		return baseTemplate, true
	}
	dir, _, ok := officialtemplates.ParseRef(ref)
	if !ok || !officialtemplates.IsCurrent(ref, baseImage) {
		return "", false
	}
	return dir, true
}

// templateDirs returns the folders in templates/ that have a Dockerfile,
// sorted by name.
func templateDirs(t *testing.T) []string {
	t.Helper()
	entries, err := os.ReadDir(filepath.Join(repoRoot, "templates"))
	if err != nil {
		t.Fatal(err)
	}
	var dirs []string
	for _, e := range entries {
		if e.IsDir() {
			if _, err := os.Stat(filepath.Join(repoRoot, "templates", e.Name(), "Dockerfile")); err == nil {
				dirs = append(dirs, e.Name())
			}
		}
	}
	if !slices.Contains(dirs, baseTemplate) || len(dirs) < 2 {
		t.Fatalf("template folders %q", dirs)
	}
	return dirs
}

// agentDirs returns the template folders other than the base template.
func agentDirs(t *testing.T) []string {
	t.Helper()
	return slices.DeleteFunc(templateDirs(t), func(d string) bool { return d == baseTemplate })
}

// TestAdapterServicesAndRules checks each adapter: its services exist and
// are available, its rules are valid host patterns, and an available
// adapter has an official template with a folder in templates/.
func TestAdapterServicesAndRules(t *testing.T) {
	for _, a := range agents.Builtin() {
		if len(a.Command) == 0 || a.Command[0] == "" {
			t.Errorf("%s: no command", a.Name)
		}
		seen := map[string]bool{}
		for _, s := range a.Services {
			svc, ok := credentials.LookupService(s)
			switch {
			case !ok:
				t.Errorf("%s: service %q does not exist", a.Name, s)
			case a.Available() && !svc.Available():
				t.Errorf("%s: service %q is not available", a.Name, s)
			}
			if seen[s] {
				t.Errorf("%s: service %q two times", a.Name, s)
			}
			seen[s] = true
		}
		seen = map[string]bool{}
		for _, r := range a.Rules {
			if _, err := policy.ParsePattern(r); err != nil {
				t.Errorf("%s: rule %q: %v", a.Name, r, err)
			}
			if seen[r] {
				t.Errorf("%s: rule %q two times", a.Name, r)
			}
			seen[r] = true
		}
		// The agent reaches the hosts of its own services with the
		// template rules only. The github and aws hosts come from the
		// policy presets.
		for _, s := range a.Services {
			svc, ok := credentials.LookupService(s)
			if !ok || s == "github" || s == "aws" {
				continue
			}
			for _, h := range svc.Hosts {
				if !slices.Contains(a.Rules, h+":443") {
					t.Errorf("%s: no rule %q for the service %s", a.Name, h+":443", s)
				}
			}
		}
		for k := range a.Env {
			if k == "" || strings.ContainsAny(k, "= \x00") {
				t.Errorf("%s: env name %q", a.Name, k)
			}
		}
		if !a.Available() {
			continue
		}
		dir, ok := templateDir(a.Template)
		if !ok {
			t.Errorf("%s: template %q is not an official template", a.Name, a.Template)
			continue
		}
		for _, f := range []string{"Dockerfile", "README.md"} {
			if _, err := os.Stat(filepath.Join(repoRoot, "templates", dir, f)); err != nil {
				t.Errorf("%s: %v", a.Name, err)
			}
		}
	}
}

// TestTemplateLabels checks that the labels of each template Dockerfile
// equal its adapter: the same name, command, services and rules, and an
// env label that is a subset of the adapter environment. The base template
// has no agent labels, and the shell adapter uses it.
func TestTemplateLabels(t *testing.T) {
	for _, dir := range templateDirs(t) {
		t.Run(dir, func(t *testing.T) {
			data, err := os.ReadFile(filepath.Join(repoRoot, "templates", dir, "Dockerfile"))
			if err != nil {
				t.Fatal(err)
			}
			if dir == baseTemplate {
				// Each stage can set a label again.
				for _, stage := range strings.Split(string(data), "\nFROM ") {
					for k := range dockerfileLabels(t, stage) {
						if strings.HasPrefix(k, "io.sandpit.agent.") {
							t.Errorf("a base template has the label %s", k)
						}
					}
				}
				if shell, _ := agents.Lookup("shell"); shell.Template != baseImage {
					t.Errorf("shell template %q", shell.Template)
				}
				return
			}
			labels := dockerfileLabels(t, string(data))
			checkAgentDockerfile(t, string(data))
			// The daemon makes the template from the Dockerfile with its own
			// reader.
			tp, ok := officialtemplates.Lookup(dir)
			if !ok {
				t.Fatalf("%s is not in the table of the official templates", dir)
			}
			l, err := tp.Layer(officialtemplates.Platform{Arch: "amd64"})
			if err != nil {
				t.Fatal(err)
			}
			if !maps.Equal(l.Config.Labels, labels) {
				t.Errorf("the layer of the daemon has the labels %q, the Dockerfile %q", l.Config.Labels, labels)
			}
			version := versionRe
			if dir == "cursor" {
				version = cursorVersionRe
			}
			if v := labels["io.sandpit.agent.version"]; !version.MatchString(v) {
				t.Errorf("label io.sandpit.agent.version %q", v)
			}
			name := labels["io.sandpit.agent.name"]
			a, ok := agents.Lookup(name)
			if !ok {
				t.Fatalf("label io.sandpit.agent.name %q is not an adapter", name)
			}
			if !a.Available() {
				t.Errorf("adapter %s is not available", name)
			}
			if d, ok := templateDir(a.Template); !ok || d != dir {
				t.Errorf("adapter %s has the template %q", name, a.Template)
			}
			var cmd, services, rules []string
			var env map[string]string
			for k, v := range map[string]any{
				"io.sandpit.agent.command":  &cmd,
				"io.sandpit.agent.services": &services,
				"io.sandpit.agent.rules":    &rules,
				"io.sandpit.agent.env":      &env,
			} {
				raw, ok := labels[k]
				if !ok {
					if k != "io.sandpit.agent.env" {
						t.Errorf("no label %s", k)
					}
					continue
				}
				if err := json.Unmarshal([]byte(raw), v); err != nil {
					t.Errorf("label %s: %v", k, err)
				}
			}
			if !slices.Equal(cmd, a.Command) {
				t.Errorf("command label %q, adapter %q", cmd, a.Command)
			}
			if !slices.Equal(services, a.Services) {
				t.Errorf("services label %q, adapter %q", services, a.Services)
			}
			if !slices.Equal(rules, a.Rules) {
				t.Errorf("rules label %q, adapter %q", rules, a.Rules)
			}
			for k, v := range env {
				if w, ok := a.Env[k]; !ok || w != v {
					t.Errorf("env label %s=%q, adapter %q", k, v, a.Env[k])
				}
			}
			// The labels are valid for WithLabels, so the template gives
			// the adapter values.
			if got := a.WithLabels(labels); !slices.Equal(got.Command, a.Command) || !slices.Equal(got.Services, a.Services) ||
				!slices.Equal(got.Rules, a.Rules) || !maps.Equal(got.Env, a.Env) {
				t.Errorf("WithLabels gives %+v, adapter %+v", got, a)
			}
		})
	}
	// Each available adapter with an official template other than the
	// base template has a folder.
	dirs := agentDirs(t)
	for _, a := range agents.Builtin() {
		dir, ok := templateDir(a.Template)
		if a.Available() && ok && dir != baseTemplate && !slices.Contains(dirs, dir) {
			t.Errorf("%s: no folder templates/%s", a.Name, dir)
		}
	}
}

// checkAgentDockerfile checks the start of an agent template: the base
// image comes from BASE_IMAGE, so that the bake file can give the base-docker
// target, and the default is the published base template docker.
func checkAgentDockerfile(t *testing.T, data string) {
	t.Helper()
	lines := strings.Split(data, "\n")
	argIdx := slices.Index(lines, "ARG BASE_IMAGE="+baseImage)
	fromIdx := slices.Index(lines, "FROM ${BASE_IMAGE}")
	if argIdx < 0 || fromIdx < argIdx {
		t.Errorf("no ARG BASE_IMAGE=%s before FROM ${BASE_IMAGE}", baseImage)
	}
	froms := 0
	for _, l := range lines {
		if strings.HasPrefix(strings.ToUpper(l), "FROM ") {
			froms++
		}
	}
	if froms != 1 {
		t.Errorf("%d FROM lines, want 1", froms)
	}
	if !strings.HasPrefix(data, "# syntax=docker/dockerfile:1\n") {
		t.Error("no syntax line")
	}
}

// dockerfileLabels returns the labels of all LABEL instructions of a
// Dockerfile. It supports the forms that the template Dockerfiles use:
// key="value" (with backslash escapes), key='value' and key=value, with
// line continuations and comment lines.
func dockerfileLabels(t *testing.T, data string) map[string]string {
	t.Helper()
	labels := map[string]string{}
	args := map[string]string{}
	for _, inst := range dockerfileInstructions(data) {
		if arg, ok := cutKeyword(inst, "ARG"); ok {
			if k, v, ok := strings.Cut(strings.TrimSpace(arg), "="); ok {
				args[k] = v
			}
			continue
		}
		rest, ok := cutKeyword(inst, "LABEL")
		if !ok {
			continue
		}
		for {
			rest = strings.TrimLeft(rest, " \t")
			if rest == "" {
				break
			}
			eq := strings.IndexByte(rest, '=')
			if eq <= 0 || strings.ContainsAny(rest[:eq], " \t\"'") {
				t.Fatalf("LABEL syntax: %q", rest)
			}
			key := rest[:eq]
			rest = rest[eq+1:]
			var val strings.Builder
			switch {
			case strings.HasPrefix(rest, "'"):
				end := strings.IndexByte(rest[1:], '\'')
				if end < 0 {
					t.Fatalf("LABEL %s: no closing quote", key)
				}
				val.WriteString(rest[1 : end+1])
				rest = rest[end+2:]
			case strings.HasPrefix(rest, `"`):
				i := 1
				for ; i < len(rest) && rest[i] != '"'; i++ {
					if rest[i] == '\\' && i+1 < len(rest) {
						i++
					}
					val.WriteByte(rest[i])
				}
				if i >= len(rest) {
					t.Fatalf("LABEL %s: no closing quote", key)
				}
				rest = rest[i+1:]
				// A build argument in double quotes, "${NAME}".
				if name, ok := strings.CutPrefix(val.String(), "${"); ok {
					v, ok := args[strings.TrimSuffix(name, "}")]
					if !ok {
						t.Fatalf("LABEL %s: no ARG for %q", key, val.String())
					}
					val.Reset()
					val.WriteString(v)
				}
			default:
				end := strings.IndexAny(rest, " \t")
				if end < 0 {
					end = len(rest)
				}
				val.WriteString(rest[:end])
				rest = rest[end:]
			}
			if _, dup := labels[key]; dup {
				t.Errorf("label %s two times", key)
			}
			labels[key] = val.String()
		}
	}
	return labels
}

// dockerfileInstructions joins the continuation lines of a Dockerfile and
// drops the comment lines and the empty lines.
func dockerfileInstructions(data string) []string {
	var out []string
	var cur strings.Builder
	for _, line := range strings.Split(data, "\n") {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "#") || (trimmed == "" && cur.Len() == 0) {
			continue
		}
		if s, ok := strings.CutSuffix(trimmed, `\`); ok {
			cur.WriteString(s)
			cur.WriteByte(' ')
			continue
		}
		cur.WriteString(trimmed)
		if s := strings.TrimSpace(cur.String()); s != "" {
			out = append(out, s)
		}
		cur.Reset()
	}
	if s := strings.TrimSpace(cur.String()); s != "" {
		out = append(out, s)
	}
	return out
}

// cutKeyword returns the rest of an instruction that starts with the
// keyword, in any case.
func cutKeyword(inst, keyword string) (string, bool) {
	if len(inst) <= len(keyword) || !strings.EqualFold(inst[:len(keyword)], keyword) || (inst[len(keyword)] != ' ' && inst[len(keyword)] != '\t') {
		return "", false
	}
	return inst[len(keyword)+1:], true
}

var (
	bakeGroupRe   = regexp.MustCompile(`(?s)group\s+"default"\s*\{\s*targets\s*=\s*\[([^\]]*)\]`)
	bakeTargetRe  = regexp.MustCompile(`(?s)target\s+"([^"]+)"\s*\{(.*?)\n\}`)
	bakeContextRe = regexp.MustCompile(`(?m)^\s*context\s*=\s*"([^"]+)"`)
	bakeInheritRe = regexp.MustCompile(`(?m)^\s*inherits\s*=\s*\[\s*"([^"]+)"\s*\]`)
	bakeStageRe   = regexp.MustCompile(`(?m)^\s*target\s*=\s*"([^"]+)"`)
	quotedRe      = regexp.MustCompile(`"([^"]*)"`)
)

// TestTemplatesInBakeFile checks that the default group of the bake file
// builds each template folder, with the folder as the context, that the
// folder base gives the three base templates, and that each agent template
// inherits _agent.
func TestTemplatesInBakeFile(t *testing.T) {
	data, err := os.ReadFile(filepath.Join(repoRoot, bakeFile))
	if err != nil {
		t.Fatal(err)
	}
	m := bakeGroupRe.FindSubmatch(data)
	if m == nil {
		t.Fatal("no default group")
	}
	var group []string
	for _, q := range quotedRe.FindAllSubmatch(m[1], -1) {
		group = append(group, string(q[1]))
	}
	// want has the folder, the parent and the stage of each target.
	type target struct{ context, inherits, stage string }
	want := map[string]target{
		"base-slim":   {"templates/base", "_base", "slim"},
		"base-docker": {"templates/base", "_base", "docker"},
		"base":        {"templates/base", "_base", "full"},
	}
	for _, dir := range agentDirs(t) {
		want[dir] = target{"templates/" + dir, "_agent", ""}
	}
	sort.Strings(group)
	if names := slices.Sorted(maps.Keys(want)); !slices.Equal(group, names) {
		t.Errorf("default group %q, want %q", group, names)
	}
	first := func(re *regexp.Regexp, body []byte) string {
		if m := re.FindSubmatch(body); m != nil {
			return string(m[1])
		}
		return ""
	}
	bodies := map[string][]byte{}
	for _, tm := range bakeTargetRe.FindAllSubmatch(data, -1) {
		bodies[string(tm[1])] = tm[2]
	}
	for name, body := range bodies {
		if strings.HasPrefix(name, "_") {
			continue
		}
		got := target{first(bakeContextRe, body), first(bakeInheritRe, body), first(bakeStageRe, body)}
		if got.context == "" {
			got.context = first(bakeContextRe, bodies[got.inherits])
		}
		if got != want[name] {
			t.Errorf("target %s = %+v, want %+v", name, got, want[name])
		}
		delete(want, name)
	}
	if len(want) != 0 {
		t.Errorf("no targets %v", slices.Sorted(maps.Keys(want)))
	}
}

// TestTemplatesInWorkflow checks that each matrix of agent templates in the
// templates workflow lists all the agent template folders.
func TestTemplatesInWorkflow(t *testing.T) {
	data, err := os.ReadFile(filepath.Join(repoRoot, workflowFile))
	if err != nil {
		t.Fatal(err)
	}
	var wf struct {
		Jobs map[string]struct {
			Strategy struct {
				Matrix struct {
					Template []string `yaml:"template"`
				} `yaml:"matrix"`
			} `yaml:"strategy"`
		} `yaml:"jobs"`
	}
	if err := yaml.Unmarshal(data, &wf); err != nil {
		t.Fatal(err)
	}
	want := agentDirs(t)
	n := 0
	for name, job := range wf.Jobs {
		got := job.Strategy.Matrix.Template
		if got == nil {
			continue
		}
		n++
		got = slices.Clone(got)
		sort.Strings(got)
		if !slices.Equal(got, want) {
			t.Errorf("job %s: matrix %q, want %q", name, got, want)
		}
	}
	if n == 0 {
		t.Error("no job with a template matrix")
	}
}

func TestDockerfileLabels(t *testing.T) {
	data := `# syntax=docker/dockerfile:1
FROM x
ARG X_VERSION=1.2.3
# A comment.
LABEL a="b c" \
      # A comment line in a continuation.
      io.sandpit.agent.command='["a","b c"]' \
      e="q\"uote" f=plain
label g='h' v="${X_VERSION}"
RUN echo LABEL x=y
`
	got := dockerfileLabels(t, data)
	want := map[string]string{"a": "b c", "io.sandpit.agent.command": `["a","b c"]`, "e": `q"uote`, "f": "plain", "g": "h", "v": "1.2.3"}
	if !maps.Equal(got, want) {
		t.Errorf("labels %q, want %q", got, want)
	}
	cur, err := officialtemplates.RefFor("copilot", baseImage)
	if err != nil {
		t.Fatal(err)
	}
	if d, ok := templateDir(cur); !ok || d != "copilot" {
		t.Errorf("templateDir = %q, %v", d, ok)
	}
	if d, ok := templateDir(baseImage); !ok || d != baseTemplate {
		t.Errorf("templateDir(%s) = %q, %v", baseImage, d, ok)
	}
	for _, ref := range []string{"ghcr.io/itbm-labs/sandpit/copilot:1", "sandpit.invalid/copilot:0123456789ab", "sandpit.invalid/x:1", "docker.io/x:1", "ghcr.io/itbm-labs/sandpit/base:2"} {
		if d, ok := templateDir(ref); ok {
			t.Errorf("templateDir(%q) = %q", ref, d)
		}
	}
}

// TestCustomTemplateDocs checks the example Dockerfile of "Make a custom
// template" in docs/templates.md. The page uses the template with claude, and
// the base templates have no agent, so the Dockerfile must install the npm
// package of the official template claude-code.
func TestCustomTemplateDocs(t *testing.T) {
	read := func(elem ...string) string {
		data, err := os.ReadFile(filepath.Join(append([]string{repoRoot}, elem...)...))
		if err != nil {
			t.Fatal(err)
		}
		return string(data)
	}
	_, section, ok := strings.Cut(read("docs", "templates.md"), "\n## Make a custom template\n")
	if !ok {
		t.Fatal("docs/templates.md has no section \"Make a custom template\"")
	}
	section, _, _ = strings.Cut(section, "\n## ")
	if !strings.Contains(section, "$ sandpit run claude --template ") {
		t.Error("the section does not use the template with claude")
	}
	block := regexp.MustCompile("(?s)\n *```dockerfile\n(.*?)\n *```\n").FindStringSubmatch(section)
	if block == nil {
		t.Fatal("the section has no Dockerfile")
	}
	insts := dockerfileInstructions(block[1])
	if len(insts) == 0 || insts[0] != "FROM "+baseImage {
		t.Errorf("the Dockerfile does not start from the default base template %s:\n%s", baseImage, block[1])
	}

	official := regexp.MustCompile(`npm install --global --prefix /usr/local "([^"$]+@)\$\{CLAUDE_CODE_VERSION\}"`).
		FindStringSubmatch(read("templates", "claude-code", "Dockerfile"))
	if official == nil {
		t.Fatal("templates/claude-code/Dockerfile installs no npm package")
	}
	install := regexp.MustCompile(`^RUN npm install --global --prefix /usr/local ` + regexp.QuoteMeta(official[1]) + `\d+\.\d+\.\d+( |$)`)
	if !slices.ContainsFunc(insts, install.MatchString) {
		t.Errorf("the Dockerfile does not install Claude Code (%s):\n%s", install, block[1])
	}
}
