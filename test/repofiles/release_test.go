package repofiles

import (
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"testing"

	"go.yaml.in/yaml/v3"
)

// script runs a shell script of the folder scripts in the folder dir. It
// returns the exit code, the standard output and the error output.
func script(t *testing.T, dir, name string, args ...string) (code int, stdout, stderr string) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("the scripts need a POSIX shell")
	}
	file, err := filepath.Abs(filepath.Join(root, "scripts", name))
	if err != nil {
		t.Fatal(err)
	}
	var out, errOut strings.Builder
	cmd := exec.Command("sh", append([]string{file}, args...)...)
	cmd.Dir, cmd.Stdout, cmd.Stderr = dir, &out, &errOut
	if err := cmd.Run(); err != nil && cmd.ProcessState == nil {
		t.Fatal(err)
	}
	return cmd.ProcessState.ExitCode(), out.String(), errOut.String()
}

// releasedChangelog is a changelog with a new and an old release.
const releasedChangelog = `# Changelog

## [Unreleased]

### Added

- A thing for later.

## [0.2.0] - 2026-02-03

### Fixed

- A bug. See [Install](docs/install.md#macos) and
  [the site](https://example.com/a.md).

## [0.1.0] - 2026-01-31

- The start.

[Unreleased]: https://example.com/compare/v0.2.0...main
[0.2.0]: https://example.com/compare/v0.1.0...v0.2.0
`

// releaseRepo makes a Git repository with the files, and returns its folder.
func releaseRepo(t *testing.T, files map[string]string) string {
	t.Helper()
	r := newDCORepo(t)
	for name, text := range files {
		p := filepath.Join(r.dir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	r.git("add", ".")
	return r.dir
}

// TestReleaseCheck checks that scripts/release-check.sh validates the
// version and checks documentation texts without requiring CHANGELOG.md
// entries.
func TestReleaseCheck(t *testing.T) {
	const (
		install = "# Install\n\nThere is no release yet. Build it.\n"
		wrapped = "# Security\n\n> Text. There is no\n> release yet, sorry.\n"
		until   = "# Support\n\nUntil the first release, use main.\n"
		final   = "# Changelog\n\nThere is no final release yet.\n"
		npm     = "# SDK\n\nThis package is not on npm yet.\n"
	)
	tests := []struct {
		name  string
		files map[string]string
		args  []string
		code  int
		want  []string
	}{
		{name: "ready without changelog section", args: []string{"--sdk", "v0.3.0"}, want: []string{"0.3.0"}},
		{
			name:  "ready with no changelog file",
			files: map[string]string{"ok.md": "The latest release.\n"},
			args:  []string{"v0.3.0"},
			want:  []string{"0.3.0"},
		},
		{
			name:  "notes that no release exists",
			files: map[string]string{"docs/install.md": install, "SECURITY.md": wrapped, "SUPPORT.md": until, "NEWS.md": final, "ok.md": "The latest release.\n"},
			args:  []string{"v0.2.0"}, code: 1,
			want: []string{"docs/install.md:3", "SECURITY.md:4", "SUPPORT.md:3", "NEWS.md:3"},
		},
		{
			name:  "workflow",
			files: map[string]string{"examples/agent.yml": "# Sandpit has no release yet, so\n"},
			args:  []string{"v0.2.0"}, code: 1, want: []string{"examples/agent.yml:1"},
		},
		{
			name:  "a pre-release is not the first release",
			files: map[string]string{"docs/install.md": install}, args: []string{"v0.3.0-rc.1"},
		},
		{name: "SDK jobs off", files: map[string]string{"sdk/typescript/README.md": npm}, args: []string{"v0.2.0"}},
		{
			name:  "SDK jobs on",
			files: map[string]string{"sdk/typescript/README.md": npm}, args: []string{"--sdk", "v0.2.0"},
			code: 1, want: []string{"sdk/typescript/README.md:3"},
		},
		{
			// A pre-release also puts the README on npm and PyPI.
			name:  "SDK jobs on, pre-release",
			files: map[string]string{"sdk/typescript/README.md": npm}, args: []string{"--sdk", "v0.3.0-rc.1"},
			code: 1, want: []string{"sdk/typescript/README.md:3"},
		},
		{name: "no version", code: 2, want: []string{"usage"}},
		{name: "bad version", args: []string{"next"}, code: 2, want: []string{"next"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			files := map[string]string{}
			if tt.name != "ready with no changelog file" {
				files["CHANGELOG.md"] = releasedChangelog
			}
			for name, text := range tt.files {
				files[name] = text
			}
			code, out, errOut := script(t, releaseRepo(t, files), "release-check.sh", tt.args...)
			if code != tt.code {
				t.Errorf("exit %d, want %d\n%s%s", code, tt.code, out, errOut)
			}
			for _, w := range tt.want {
				if !strings.Contains(out+errOut, w) {
					t.Errorf("the output does not have %q:\n%s%s", w, out, errOut)
				}
			}
			if strings.Contains(out+errOut, "ok.md") {
				t.Errorf("the output names a page with no such note:\n%s%s", out, errOut)
			}
		})
	}
}

// TestReleaseWorkflowChecksFirst checks the trigger, job graph and release
// notes wiring of the release workflow: it runs when a GitHub release is
// published for a v* tag, each job waits for the job check, GoReleaser does
// not require CHANGELOG.md notes, and desktop-update-manifest passes the
// GitHub release body safely via an environment variable into --notes-file.
func TestReleaseWorkflowChecksFirst(t *testing.T) {
	const file = ".github/workflows/release.yml"
	text := read(t, file)
	var wf struct {
		On struct {
			Push    *yaml.Node `yaml:"push"`
			Release struct {
				Types []string `yaml:"types"`
			} `yaml:"release"`
		} `yaml:"on"`
		Jobs map[string]struct {
			If    string    `yaml:"if"`
			Needs yaml.Node `yaml:"needs"`
			Steps []struct {
				Env  map[string]string `yaml:"env"`
				Run  string            `yaml:"run"`
				With map[string]string `yaml:"with"`
			} `yaml:"steps"`
		} `yaml:"jobs"`
	}
	if err := yaml.Unmarshal([]byte(text), &wf); err != nil {
		t.Fatalf("%s: %v", file, err)
	}
	if wf.On.Push != nil {
		t.Errorf("%s: must trigger on release events, not push", file)
	}
	if !slices.Equal(wf.On.Release.Types, []string{"published"}) {
		t.Errorf("%s: on.release.types = %v, want [published]", file, wf.On.Release.Types)
	}
	if !strings.Contains(wf.Jobs["check"].If, "startsWith(github.event.release.tag_name, 'v')") {
		t.Errorf("%s: the job check must filter to v* release tags, got if=%q", file, wf.Jobs["check"].If)
	}
	needs := func(job string) []string {
		n := wf.Jobs[job].Needs
		if n.Kind == yaml.ScalarNode {
			return []string{n.Value}
		}
		var out []string
		for _, c := range n.Content {
			out = append(out, c.Value)
		}
		return out
	}
	var waits func(job string) bool
	waits = func(job string) bool {
		return job == "check" || slices.ContainsFunc(needs(job), waits)
	}
	for job := range wf.Jobs {
		if !waits(job) {
			t.Errorf("%s: the job %s does not wait for the job check", file, job)
		}
	}
	runs := func(job, substr string) bool {
		for _, s := range wf.Jobs[job].Steps {
			if strings.Contains(s.Run, substr) || strings.Contains(s.With["args"], substr) {
				return true
			}
		}
		return false
	}
	if !runs("check", "scripts/release-check.sh") {
		t.Errorf("%s: the job check does not run scripts/release-check.sh", file)
	}
	if runs("release", "release-notes.sh") || runs("release", "--release-notes=") {
		t.Errorf("%s: the job release must not overwrite release notes from CHANGELOG.md", file)
	}
	hasNotesEnv, hasNotesFlag := false, false
	for _, s := range wf.Jobs["desktop-update-manifest"].Steps {
		if strings.Contains(s.Run, "github.event.release.body") {
			t.Errorf("%s: desktop-update-manifest interpolates github.event.release.body directly in run", file)
		}
		if s.Env["RELEASE_NOTES"] == "${{ github.event.release.body }}" {
			hasNotesEnv = true
		}
		if strings.Contains(s.Run, "--notes-file") {
			hasNotesFlag = true
		}
	}
	if !hasNotesEnv || !hasNotesFlag {
		t.Errorf("%s: desktop-update-manifest must pass github.event.release.body via env RELEASE_NOTES into --notes-file", file)
	}
}

// TestNoCurrentRelease checks that no page names a current release while the
// changelog has no version.
func TestNoCurrentRelease(t *testing.T) {
	if regexp.MustCompile(`(?m)^## \[[0-9]`).MatchString(read(t, "CHANGELOG.md")) {
		return
	}
	re := regexp.MustCompile(`(?i)\bcurrent\s+release\b`)
	walk(t, func(p string) {
		text := read(t, p)
		for _, m := range re.FindAllStringIndex(text, -1) {
			t.Errorf("%s:%d names a current release, but there is no release yet", p, 1+strings.Count(text[:m[0]], "\n"))
		}
	}, ".md")
}
