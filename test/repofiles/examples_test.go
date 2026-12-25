package repofiles

import (
	"fmt"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"go.yaml.in/yaml/v3"

	"github.com/itbm-labs/sandpit/internal/envfile"
	officialtemplates "github.com/itbm-labs/sandpit/templates"
)

// exampleFolders returns the names of the folders in examples.
func exampleFolders(t *testing.T) []string {
	t.Helper()
	entries, err := os.ReadDir(filepath.Join(root, "examples"))
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, e := range entries {
		if e.IsDir() {
			out = append(out, e.Name())
		}
	}
	if len(out) == 0 {
		t.Fatal("examples has no folder")
	}
	return out
}

// TestExamplesListed checks that each example has a README.md, and that
// examples/README.md lists it.
func TestExamplesListed(t *testing.T) {
	list := read(t, "examples/README.md")
	for _, name := range exampleFolders(t) {
		if !strings.HasPrefix(read(t, path.Join("examples", name, "README.md")), "# ") {
			t.Errorf("examples/%s/README.md does not start with a title", name)
		}
		if !strings.Contains(list, "("+name+"/README.md)") {
			t.Errorf("examples/README.md does not list %s", name)
		}
	}
}

// databaseService finds a line that starts a database server of the full
// base template.
var databaseService = regexp.MustCompile(`service (postgresql|mariadb|valkey-server|redis-server) start`)

// TestExampleEnvironmentFiles reads each sandpit.yaml of the examples as
// "sandpit env up" does.
func TestExampleEnvironmentFiles(t *testing.T) {
	n := 0
	walk(t, func(file string) {
		if !strings.HasPrefix(file, "examples/") {
			return
		}
		n++
		abs, err := filepath.Abs(filepath.Join(root, filepath.FromSlash(file)))
		if err != nil {
			t.Fatal(err)
		}
		f, err := envfile.Load(abs)
		if err != nil {
			t.Errorf("%s: %v", file, err)
			return
		}
		if err := f.Validate(); err != nil {
			t.Errorf("%s: %v", file, err)
		}
		for _, key := range f.Keys() {
			// The commands in the README use this name.
			spec := f.Lookup(key)
			if spec.Name != "" && !strings.Contains(read(t, path.Join(path.Dir(file), "README.md")), spec.Name) {
				t.Errorf("%s: the README.md does not use the sandbox name %s", file, spec.Name)
			}
			// Only the full base template has the database servers.
			if setup := fmt.Sprint(spec.Setup); databaseService.MatchString(setup) && spec.Template != "full" {
				t.Errorf("%s: the setup lines of %s start a database server, which the template %q does not have", file, key, spec.Template)
			}
		}
	}, envfile.FileName)
	if n < 2 {
		t.Errorf("found %d environment files in examples, want 2 or more", n)
	}
}

// TestExampleDockerfiles checks the rules of docs/templates.md for a custom
// template: it starts from the current base template, and Sandpit starts the
// agent as the user agent in a folder of the image.
func TestExampleDockerfiles(t *testing.T) {
	from := regexp.MustCompile(`(?m)^ARG BASE_IMAGE=(\S+)\nFROM \$\{BASE_IMAGE\}$`)
	user := regexp.MustCompile(`(?m)^USER (\S+)$`)
	n := 0
	walk(t, func(file string) {
		if !strings.HasPrefix(file, "examples/") {
			return
		}
		n++
		text := read(t, file)
		if m := from.FindStringSubmatch(text); m == nil || m[1] != officialtemplates.DefaultBaseImage() {
			t.Errorf("%s does not start from the base template %s", file, officialtemplates.DefaultBaseImage())
		}
		if m := user.FindAllStringSubmatch(text, -1); len(m) == 0 || m[len(m)-1][1] != "agent" {
			t.Errorf("%s: the last user is not agent", file)
		}
		if !strings.Contains(text, "\nWORKDIR /home/agent/workspace\n") {
			t.Errorf("%s has no WORKDIR", file)
		}
	}, "Dockerfile")
	if n == 0 {
		t.Error("found no Dockerfile in examples")
	}
}

// TestExampleWorkflow checks that the CI example keeps its promises: it
// needs no write access, and the shell gets the text of a person only in a
// variable. make actionlint checks the syntax.
func TestExampleWorkflow(t *testing.T) {
	const file = "examples/ci-agent/agent.yml"
	var wf struct {
		Permissions map[string]string `yaml:"permissions"`
		Jobs        map[string]struct {
			Permissions map[string]string `yaml:"permissions"`
			Steps       []struct {
				Name string            `yaml:"name"`
				Run  string            `yaml:"run"`
				Env  map[string]string `yaml:"env"`
			} `yaml:"steps"`
		} `yaml:"jobs"`
	}
	if err := yaml.Unmarshal([]byte(read(t, file)), &wf); err != nil {
		t.Fatalf("%s: %v", file, err)
	}
	if len(wf.Permissions) != 1 || wf.Permissions["contents"] != "read" {
		t.Errorf("%s: permissions %v, want only contents: read", file, wf.Permissions)
	}
	var runs []string
	for name, job := range wf.Jobs {
		if job.Permissions != nil {
			t.Errorf("%s: the job %s has more permissions", file, name)
		}
		for _, s := range job.Steps {
			runs = append(runs, s.Run)
			if strings.Contains(s.Run, "${{") {
				t.Errorf("%s: the step %q puts an expression into the shell script", file, s.Name)
			}
		}
	}
	if !slices.ContainsFunc(runs, func(s string) bool { return strings.Contains(s, "sandpit run ") }) {
		t.Errorf("%s: no step runs an agent", file)
	}
}

// TestExampleWebProject runs the tests of the web project.
func TestExampleWebProject(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is not in PATH")
	}
	cmd := exec.Command(node, "--test")
	cmd.Dir = filepath.Join(root, "examples", "web-project")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Errorf("node --test: %v\n%s", err, out)
	}
}
