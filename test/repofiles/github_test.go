package repofiles

import (
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"go.yaml.in/yaml/v3"

	"github.com/itbm-labs/sandpit/internal/agents"
)

// issueForm is the part of a GitHub issue form that the tests check. See
// https://docs.github.com/en/communities/using-templates-to-encourage-useful-issues-and-pull-requests/syntax-for-githubs-form-schema.
type issueForm struct {
	Name        string   `yaml:"name"`
	Description string   `yaml:"description"`
	Title       string   `yaml:"title"`
	Labels      []string `yaml:"labels"`
	Body        []struct {
		Type       string `yaml:"type"`
		ID         string `yaml:"id"`
		Attributes struct {
			Label       string `yaml:"label"`
			Description string `yaml:"description"`
			Placeholder string `yaml:"placeholder"`
			Value       string `yaml:"value"`
			Render      string `yaml:"render"`
			Multiple    bool   `yaml:"multiple"`
			// Options are strings in a dropdown, and maps with a label in
			// a list of checkboxes.
			Options []yaml.Node `yaml:"options"`
		} `yaml:"attributes"`
		Validations struct {
			Required bool `yaml:"required"`
		} `yaml:"validations"`
	} `yaml:"body"`
}

const issueForms = ".github/ISSUE_TEMPLATE"

// readForm reads an issue form. A key that issueForm does not have is an
// error, because GitHub refuses a form with an unknown key.
func readForm(t *testing.T, name string) issueForm {
	t.Helper()
	var f issueForm
	dec := yaml.NewDecoder(strings.NewReader(read(t, path.Join(issueForms, name))))
	dec.KnownFields(true)
	if err := dec.Decode(&f); err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	return f
}

// TestIssueForms checks the rules of GitHub for the issue forms. GitHub does
// not show a form that breaks one of them.
func TestIssueForms(t *testing.T) {
	files, err := os.ReadDir(filepath.Join(root, filepath.FromSlash(issueForms)))
	if err != nil {
		t.Fatal(err)
	}
	id := regexp.MustCompile(`^[A-Za-z0-9_-]+$`)
	for _, file := range files {
		if file.Name() == "config.yml" {
			continue
		}
		t.Run(file.Name(), func(t *testing.T) {
			f := readForm(t, file.Name())
			if f.Name == "" || f.Description == "" {
				t.Error("the form has no name or no description")
			}
			ids, labels := map[string]bool{}, map[string]bool{}
			inputs := 0
			for _, b := range f.Body {
				if b.Type == "markdown" {
					if b.Attributes.Value == "" {
						t.Error("a markdown block has no value")
					}
					continue
				}
				inputs++
				label := b.Attributes.Label
				if !slices.Contains([]string{"input", "textarea", "dropdown", "checkboxes"}, b.Type) {
					t.Errorf("%q has the unknown type %q", label, b.Type)
				}
				if !id.MatchString(b.ID) || ids[b.ID] {
					t.Errorf("%q has the id %q, which is not valid or not unique", label, b.ID)
				}
				if label == "" || labels[label] {
					t.Errorf("the label %q of %s is empty or not unique", label, b.ID)
				}
				ids[b.ID], labels[label] = true, true
				if b.Type != "dropdown" && b.Type != "checkboxes" {
					continue
				}
				seen := map[string]bool{}
				for _, o := range b.Attributes.Options {
					text := o.Value
					if b.Type == "checkboxes" {
						var c struct {
							Label    string `yaml:"label"`
							Required bool   `yaml:"required"`
						}
						if err := o.Decode(&c); err != nil {
							t.Errorf("%s: %v", b.ID, err)
						}
						text = c.Label
					} else if o.ShortTag() != "!!str" {
						t.Errorf("the option %q of %s is not a string: put it in quotes", o.Value, b.ID)
					}
					// GitHub adds the option None to a dropdown itself.
					if text == "" || strings.EqualFold(text, "none") || seen[text] {
						t.Errorf("the option %q of %s is empty, reserved or not unique", text, b.ID)
					}
					seen[text] = true
				}
				if len(seen) == 0 {
					t.Errorf("%s has no options", b.ID)
				}
			}
			if inputs == 0 {
				t.Error("the form has no input")
			}
		})
	}
}

// TestBugReportFields checks that a bug report must give the facts that a
// maintainer always needs, and that the form has each built-in agent.
func TestBugReportFields(t *testing.T) {
	options := map[string][]string{}
	required := map[string]bool{}
	for _, b := range readForm(t, "bug_report.yml").Body {
		required[b.ID] = b.Validations.Required
		for _, o := range b.Attributes.Options {
			options[b.ID] = append(options[b.ID], o.Value)
		}
	}
	for _, id := range []string{"backend", "agent", "os", "version", "doctor"} {
		if !required[id] {
			t.Errorf("the field %s is missing or not required", id)
		}
	}
	for _, a := range agents.Builtin() {
		if !slices.Contains(options["agent"], a.Name) {
			t.Errorf("the field agent has no option for the built-in agent %s", a.Name)
		}
	}
	for _, b := range []string{"libkrun", "gvisor", "vz", "openvmm"} {
		if !slices.Contains(options["backend"], b) {
			t.Errorf("the field backend has no option for %s", b)
		}
	}
}

// newIssueURL is the start of a link that opens an issue form.
const newIssueURL = "https://github.com/itbm-labs/sandpit/issues/new?template="

// TestIssueFormLinks checks that each link to an issue form names a form
// that exists. GitHub shows the list of the forms for a wrong name, with no
// error.
func TestIssueFormLinks(t *testing.T) {
	n := 0
	walk(t, func(p string) {
		for _, l := range links(read(t, p)) {
			name, ok := strings.CutPrefix(l, newIssueURL)
			if !ok {
				continue
			}
			n++
			name, _, _ = strings.Cut(name, "&")
			if _, err := os.Stat(filepath.Join(root, filepath.FromSlash(issueForms), name)); err != nil {
				t.Errorf("%s: the link %s names no form in %s", p, l, issueForms)
			}
		}
	}, ".md", ".yml")
	if n == 0 {
		t.Error("found no link to an issue form")
	}
}

// TestPrivateReportWithoutTheForm checks the way for a person who cannot
// open the private report form of GitHub. The issue is public, so its form
// has only one box and no field for a text. Blank issues are off, so the
// pages must link this form.
func TestPrivateReportWithoutTheForm(t *testing.T) {
	const name = "private_report.yml"
	var inputs []string
	for _, b := range readForm(t, name).Body {
		if b.Type != "markdown" {
			inputs = append(inputs, b.Type)
		}
	}
	if !slices.Equal(inputs, []string{"checkboxes"}) {
		t.Errorf("%s has the fields %v, want only one checkboxes field", name, inputs)
	}
	for _, p := range []string{"SECURITY.md", "CODE_OF_CONDUCT.md"} {
		if !slices.Contains(links(read(t, p)), newIssueURL+name) {
			t.Errorf("%s has no link to the form %s", p, name)
		}
	}
}

// TestCodeowners checks that each pattern of CODEOWNERS matches a file or a
// folder, and that MAINTAINERS.md lists each owner. GitHub ignores a line
// that is wrong and shows no error in a pull request.
func TestCodeowners(t *testing.T) {
	maintainers := read(t, "MAINTAINERS.md")
	n := 0
	for line := range strings.SplitSeq(read(t, ".github/CODEOWNERS"), "\n") {
		line, _, _ = strings.Cut(line, "#")
		f := strings.Fields(line)
		if len(f) == 0 {
			continue
		}
		n++
		if len(f) < 2 {
			t.Errorf("the pattern %s has no owner", f[0])
		}
		for _, owner := range f[1:] {
			if !strings.Contains(maintainers, "["+owner+"](https://github.com/"+strings.TrimPrefix(owner, "@")+")") {
				t.Errorf("MAINTAINERS.md does not list the owner %s of %s", owner, f[0])
			}
		}
		if f[0] == "*" {
			continue
		}
		p := filepath.Join(root, filepath.FromSlash(strings.Trim(f[0], "/")))
		st, err := os.Stat(p)
		if err != nil {
			t.Errorf("the pattern %s matches no file", f[0])
		} else if strings.HasSuffix(f[0], "/") && !st.IsDir() {
			t.Errorf("the pattern %s ends with a slash, but it is not a folder", f[0])
		}
	}
	if n == 0 {
		t.Error("CODEOWNERS has no pattern")
	}
}
