package repofiles

import (
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"testing"

	"go.yaml.in/yaml/v3"
)

// releaseJob is a job of a workflow that builds the release.
type releaseJob struct {
	Container struct{ Image string }
	Steps     []struct {
		Uses, Run string
		With      map[string]string
	}
}

// readJob returns the job of a workflow.
func readJob(t *testing.T, file, job string) releaseJob {
	t.Helper()
	var wf struct{ Jobs map[string]releaseJob }
	if err := yaml.Unmarshal([]byte(read(t, file)), &wf); err != nil {
		t.Fatalf("%s: %v", file, err)
	}
	j, ok := wf.Jobs[job]
	if !ok {
		t.Fatalf("%s has no job %s", file, job)
	}
	return j
}

// TestDryRunIsLikeTheRelease checks that the dry run uses the container, the
// actions and the versions of the release job. Without this, the dry run can
// pass with tools that the release does not use.
func TestDryRunIsLikeTheRelease(t *testing.T) {
	const releaseFile, dryFile = ".github/workflows/release.yml", ".github/workflows/release-dry-run.yml"
	release, dry := readJob(t, releaseFile, "release"), readJob(t, dryFile, "build")
	if release.Container.Image == "" || release.Container.Image != dry.Container.Image {
		t.Errorf("%s uses the container %q, and %s uses %q", releaseFile, release.Container.Image, dryFile, dry.Container.Image)
	}
	for _, name := range []string{"actions/setup-go", "anchore/sbom-action/download-syft", "goreleaser/goreleaser-action"} {
		// find returns the action with its commit, and its inputs.
		find := func(j releaseJob) (uses string, with map[string]string) {
			for _, s := range j.Steps {
				if strings.HasPrefix(s.Uses, name+"@") {
					return s.Uses, s.With
				}
			}
			return "", nil
		}
		uses, with := find(release)
		dryUses, dryWith := find(dry)
		if uses == "" || uses != dryUses {
			t.Errorf("%s uses %q, and %s uses %q", releaseFile, uses, dryFile, dryUses)
		}
		for _, key := range []string{"go-version-file", "cache", "syft-version", "version", "distribution"} {
			if with[key] != dryWith[key] {
				t.Errorf("%s: %s is %q in %s and %q in %s", name, key, with[key], releaseFile, dryWith[key], dryFile)
			}
		}
	}
	runs := func(j releaseJob, text string) bool {
		return slices.ContainsFunc(j.Steps, func(s struct {
			Uses, Run string
			With      map[string]string
		}) bool {
			return strings.Contains(s.Run, text)
		})
	}
	for _, text := range []string{"scripts/release-tools.sh", "packaging/guest/build-source.sh"} {
		if !runs(release, text) || !runs(dry, text) {
			t.Errorf("%s and %s must both run %s", releaseFile, dryFile, text)
		}
	}
	// With more than one task at a time, the order of the programs in the
	// archives is not always the same.
	const oneTask = "release --clean --parallelism=1"
	releaseText := read(t, releaseFile)
	if (!strings.Contains(releaseText, "args: "+oneTask+"\n") && !strings.Contains(releaseText, "args: "+oneTask+" ")) ||
		!strings.Contains(read(t, "scripts/release-dry-run.sh"), "set -- "+oneTask+"\n") {
		t.Errorf("%s and scripts/release-dry-run.sh must both start GoReleaser with %q", releaseFile, oneTask)
	}
	// The dry run must never publish.
	text := read(t, dryFile)
	for _, bad := range []string{"secrets.", ": write", "GITHUB_TOKEN", "goreleaser release"} {
		if strings.Contains(text, bad) {
			t.Errorf("%s has %q, but it must not be able to publish", dryFile, bad)
		}
	}
}

// TestReleaseHasNoSharedCache checks that the jobs of the release do not use a
// cache that a job of another workflow can write.
func TestReleaseHasNoSharedCache(t *testing.T) {
	const file = ".github/workflows/release.yml"
	var wf struct{ Jobs map[string]releaseJob }
	if err := yaml.Unmarshal([]byte(read(t, file)), &wf); err != nil {
		t.Fatalf("%s: %v", file, err)
	}
	for name, j := range wf.Jobs {
		for _, s := range j.Steps {
			action, _, _ := strings.Cut(s.Uses, "@")
			switch {
			case action == "actions/setup-go" && s.With["cache"] != "false":
				t.Errorf("%s: the job %s uses setup-go without \"cache: false\"", file, name)
			case strings.HasPrefix(action, "actions/cache"):
				t.Errorf("%s: the job %s uses %s", file, name, action)
			}
		}
	}
}

// TestPackageMaintainer checks that the packages of the daemon and of the
// desktop app name the same maintainer, and that the address belongs to the
// account of the project.
func TestPackageMaintainer(t *testing.T) {
	re := regexp.MustCompile(`(?m)^\s*maintainer: (.*)$`)
	const want = "The Sandpit Authors <itbm-labs@users.noreply.github.com>"
	for _, file := range []string{".goreleaser.yaml", "packaging/desktop/nfpm.yaml"} {
		m := re.FindAllStringSubmatch(read(t, file), -1)
		if len(m) != 1 || m[0][1] != want {
			t.Errorf("%s has the maintainer %q, want one line with %q", file, m, want)
		}
	}
}

// TestReleaseCompare compares two builds of a release.
func TestReleaseCompare(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("the script needs the GNU tools")
	}
	build := func(files map[string]string) string {
		dir := t.TempDir()
		for name, text := range files {
			if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		return dir
	}
	const (
		// The SHA-256 of "a\n" and of "b\n".
		sumA = "87428fc522803d31065e7bce3cf03fe475096631e5e07bbd7a0fde60c4cf25c7"
		sumB = "0263829989b6fd954f72baaf2fc64bc2e2f01d692d4de72986ea808f6e99813f"
	)
	published := build(map[string]string{"checksums.txt": sumA + "  a.deb\n" + sumB + "  b.dmg\n", "a.deb": "a\n"})
	tests := []struct {
		name  string
		files map[string]string
		code  int
		want  string
	}{
		{"same", map[string]string{"checksums.txt": sumA + "  a.deb\n", "a.deb": "a\n"}, 0, "not built  b.dmg"},
		{"only the list", map[string]string{"checksums.txt": sumA + "  a.deb\n"}, 0, "same       a.deb"},
		{"different", map[string]string{"checksums.txt": sumB + "  a.deb\n"}, 1, "DIFFERENT  a.deb"},
		{"new file", map[string]string{"checksums.txt": sumA + "  c.deb\n"}, 1, "NEW        c.deb"},
		{"changed after the build", map[string]string{"checksums.txt": sumA + "  a.deb\n", "a.deb": "b\n"}, 1, "do not agree"},
		{"empty list", map[string]string{"checksums.txt": ""}, 1, "is empty"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			code, out, errOut := script(t, t.TempDir(), "release-compare.sh", published, build(tt.files))
			if code != tt.code || !strings.Contains(out+errOut, tt.want) {
				t.Errorf("exit %d, want %d and the text %q\n%s%s", code, tt.code, tt.want, out, errOut)
			}
		})
	}
	if code, _, _ := script(t, t.TempDir(), "release-compare.sh", published, t.TempDir()); code != 2 {
		t.Errorf("a folder with no checksums.txt: exit %d, want 2", code)
	}
}
