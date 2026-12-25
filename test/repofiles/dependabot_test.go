package repofiles

import (
	"path"
	"regexp"
	"slices"
	"strings"
	"testing"

	"go.yaml.in/yaml/v3"
)

var (
	// goRequire is a require line or a require block of a go.mod file.
	goRequire = regexp.MustCompile(`(?m)^require\b`)
	// dockerFrom is the image of a FROM line of a Dockerfile.
	dockerFrom = regexp.MustCompile(`(?m)^FROM\s+(\S+)`)
)

// packageFolders returns the folders with packages that Dependabot can
// update. A key is the ecosystem and the folder, for example
// "gomod /desktop". The value is the file that needs the entry.
func packageFolders(t *testing.T) map[string]string {
	t.Helper()
	out := map[string]string{}
	add := func(ecosystem, file string) { out[ecosystem+" "+path.Join("/", path.Dir(file))] = file }
	walk(t, func(file string) {
		switch path.Base(file) {
		case "go.mod":
			// A go.mod file with no dependency has nothing to update.
			if goRequire.MatchString(read(t, file)) {
				add("gomod", file)
			}
		case "package-lock.json":
			add("npm", file)
		case "requirements-dev.txt", "requirements.txt":
			add("uv", file)
		case "Cargo.lock":
			add("cargo", file)
		case "Dockerfile":
			// An image that comes from a build argument has no version in the
			// file.
			for _, m := range dockerFrom.FindAllStringSubmatch(read(t, file), -1) {
				if !strings.HasPrefix(m[1], "$") {
					add("docker", file)
				}
			}
		}
	}, "go.mod", "package-lock.json", "requirements-dev.txt", "requirements.txt", "Cargo.lock", "Dockerfile")
	out["github-actions /"] = ".github/workflows"
	walk(t, func(file string) {
		if usesAction.MatchString(read(t, file)) {
			add("github-actions", file)
		}
	}, ".yml", ".yaml")
	// Dependabot reads .github/workflows for the folder "/".
	delete(out, "github-actions /.github/workflows")
	return out
}

// TestDependabotFolders checks that .github/dependabot.yml has one entry
// for each folder with packages, and no entry for another folder.
// Dependabot shows an error for a folder with no package file.
func TestDependabotFolders(t *testing.T) {
	var conf struct {
		Version int `yaml:"version"`
		Updates []struct {
			Ecosystem   string   `yaml:"package-ecosystem"`
			Directory   string   `yaml:"directory"`
			Directories []string `yaml:"directories"`
			Schedule    struct {
				Interval string `yaml:"interval"`
			} `yaml:"schedule"`
		} `yaml:"updates"`
	}
	const file = ".github/dependabot.yml"
	if err := yaml.Unmarshal([]byte(read(t, file)), &conf); err != nil {
		t.Fatalf("%s: %v", file, err)
	}
	if conf.Version != 2 {
		t.Errorf("%s: version %d, want 2", file, conf.Version)
	}
	folders := packageFolders(t)
	var have []string
	for _, u := range conf.Updates {
		dirs := u.Directories
		if u.Directory != "" {
			dirs = append(dirs, u.Directory)
		}
		if u.Schedule.Interval == "" || len(dirs) == 0 {
			t.Errorf("%s: an entry of %s has no schedule or no folder", file, u.Ecosystem)
		}
		for _, d := range dirs {
			key := u.Ecosystem + " " + d
			if slices.Contains(have, key) {
				t.Errorf("%s has two entries for %s", file, key)
			}
			have = append(have, key)
			if folders[key] == "" {
				t.Errorf("%s has an entry for %s, but the folder has no such packages", file, key)
			}
		}
	}
	for key, from := range folders {
		if !slices.Contains(have, key) {
			t.Errorf("%s has no entry for %s (%s)", file, key, from)
		}
	}
}

// usesAction is the action or the workflow of a "uses" line.
var usesAction = regexp.MustCompile(`(?m)^\s*(?:-\s+)?uses:\s*(\S+)([^\n]*)$`)

// TestActionsPinned checks that each workflow, also in examples, names the
// actions of other repositories by a full commit SHA, with the version in a
// comment. A tag can move to another commit.
func TestActionsPinned(t *testing.T) {
	pinned := regexp.MustCompile(`^[\w.-]+/[\w./-]+@[0-9a-f]{40}$`)
	version := regexp.MustCompile(`^ # v\d+\.\d+\.\d+$`)
	shas := map[string]string{}
	n := 0
	walk(t, func(file string) {
		for _, m := range usesAction.FindAllStringSubmatch(read(t, file), -1) {
			if strings.HasPrefix(m[1], "./") {
				continue
			}
			n++
			if !pinned.MatchString(m[1]) || !version.MatchString(m[2]) {
				t.Errorf("%s: %q is not pinned as OWNER/REPO@<40 hexadecimal digits> # vX.Y.Z", file, strings.TrimSpace(m[0]))
				continue
			}
			_, sha, _ := strings.Cut(m[1], "@")
			// One commit has one version in all workflows.
			if v, ok := shas[sha]; ok && v != m[2] {
				t.Errorf("%s: %s has the version%s here and%s in another place", file, m[1], m[2], v)
			}
			shas[sha] = m[2]
		}
	}, ".yml", ".yaml")
	if n == 0 {
		t.Error("no action found")
	}
}
