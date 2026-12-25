// Package packaging has the tests of the files that make the packages of a
// release.
package packaging

import (
	"encoding/xml"
	"errors"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"testing"

	"go.yaml.in/yaml/v3"
)

// The programs that are not a folder of cmd/.
const (
	// gitRemote is a link to sandpit, or a copy of it on Windows.
	gitRemote = "git-remote-sandpit"
	// guestAgent is a Linux program. The packages for Windows and macOS have
	// it next to the guest kernel, or in the folder of the daemon.
	guestAgent = "sandpit-init"
)

// read returns the text of a file of the repository.
func read(t *testing.T, name string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("..", filepath.FromSlash(name)))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// programs returns the names of the programs in cmd/, in the order of their
// names.
func programs(t *testing.T) []string {
	t.Helper()
	dirs, err := filepath.Glob("../cmd/sandpit*")
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, d := range dirs {
		names = append(names, filepath.Base(d))
	}
	if !slices.Contains(names, "sandpitd") {
		t.Fatalf("cmd has the programs %q and not sandpitd", names)
	}
	return names
}

// check compares the programs of a file with want. Both can have any order.
func check(t *testing.T, file string, got, want []string) {
	t.Helper()
	got, want = slices.Clone(got), slices.Clone(want)
	slices.Sort(got)
	slices.Sort(want)
	for _, p := range want {
		if !slices.Contains(got, p) {
			t.Errorf("%s does not have the program %s", file, p)
		}
	}
	for i, p := range got {
		if !slices.Contains(want, p) {
			t.Errorf("%s has the program %s, which is not in cmd/", file, p)
		}
		if i > 0 && got[i-1] == p {
			t.Errorf("%s has the program %s two times", file, p)
		}
	}
}

// TestProgramLists checks that each package of a release and each build for
// a test has all programs of cmd/. A program that is missing from a package
// gives no error in the build: the daemon tells only later that it cannot
// find, for example, a credential helper.
func TestProgramLists(t *testing.T) {
	all := programs(t)
	host := slices.DeleteFunc(slices.Clone(all), func(p string) bool { return p == guestAgent })

	t.Run("goreleaser", func(t *testing.T) { testGoreleaser(t, all) })
	t.Run("make build", func(t *testing.T) { testMake(t, all) })
	t.Run("Windows installer", func(t *testing.T) {
		check(t, "sandpit.wxs", installerPrograms(t), append(host, gitRemote, "openvmm", "sandpit-desktop"))
	})
	for _, f := range []string{"ci.yml", "desktop.yml", "e2e-openvmm.yml", "release.yml"} {
		t.Run("Windows build of "+f, func(t *testing.T) {
			lines := windowsBuilds(t, ".github/workflows/"+f)
			if len(lines) == 0 {
				t.Fatalf("%s has no go build line with ./cmd/sandpitd in a Windows job", f)
			}
			for _, l := range lines {
				check(t, f+": "+strings.TrimSpace(l), buildPrograms(l, all), host)
			}
		})
	}
	t.Run("macOS tarball", func(t *testing.T) {
		const file = "packaging/macos/common.sh"
		if _, err := os.Stat("macos/common.sh"); errors.Is(err, fs.ErrNotExist) {
			testMacOSBuilds(t, all)
			return
		}
		text := read(t, file)
		var got []string
		for _, v := range []string{"STATIC_PROGRAMS", "CGO_PROGRAMS", "GUEST_AGENT", "GIT_REMOTE_LINK"} {
			m := regexp.MustCompile(`(?m)^` + v + `="?([^"$\n]*)"?$`).FindStringSubmatch(text)
			if m == nil {
				t.Fatalf("%s has no list %s", file, v)
			}
			got = append(got, strings.Fields(m[1])...)
		}
		check(t, file, got, append(slices.Clone(all), gitRemote))
	})
}

// testMacOSBuilds checks the macOS programs that release.yml builds without
// packaging/macos/common.sh. The macOS files are not in a release yet (see
// SANDPIT_RELEASE_DARWIN in release.yml), and they do not have the
// credential helpers. The test skips for this known gap only.
func testMacOSBuilds(t *testing.T, all []string) {
	isHelper := func(p string) bool { return strings.HasPrefix(p, "sandpit-credential-") }
	jobs := map[string][]string{}
	gap := true
	for name, j := range workflowJobs(t, ".github/workflows/release.yml") {
		var got []string
		darwin := false
		for _, s := range j.Steps {
			for l := range strings.Lines(s.Run) {
				if strings.Contains(l, "go build ") {
					got = append(got, buildPrograms(l, all)...)
					darwin = darwin || strings.Contains(l, "GOOS=darwin")
				}
			}
		}
		if darwin {
			jobs[name] = got
			gap = gap && !slices.ContainsFunc(got, isHelper)
		}
	}
	if len(jobs) == 0 {
		t.Fatal("release.yml has no job that builds the macOS programs")
	}
	want := slices.Clone(all)
	if gap {
		want = slices.DeleteFunc(want, isHelper)
	}
	for name, got := range jobs {
		check(t, "release.yml (job "+name+")", got, want)
	}
	if gap && !t.Failed() {
		t.Skip("known gap: the macOS builds of release.yml have no credential helpers; add them before a release has macOS files")
	}
}

// testGoreleaser checks the builds, the tarball and the Linux packages of
// .goreleaser.yaml.
func testGoreleaser(t *testing.T, all []string) {
	var c struct {
		Builds []struct {
			ID, Main, Binary string
		}
		Archives []struct {
			ID    string
			IDs   []string
			Files []struct{ Src string }
		}
		NFPMs []struct {
			ID       string
			IDs      []string
			Contents []struct{ Src, Dst string }
		}
	}
	if err := yaml.Unmarshal([]byte(read(t, ".goreleaser.yaml")), &c); err != nil {
		t.Fatal(err)
	}
	var builds []string
	binary := map[string]string{}
	for _, b := range c.Builds {
		if b.Main != "./cmd/"+b.Binary {
			t.Errorf("the build %s makes the program %s from %s", b.ID, b.Binary, b.Main)
		}
		builds = append(builds, b.Binary)
		binary[b.ID] = b.Binary
	}
	check(t, ".goreleaser.yaml (builds)", builds, all)

	if len(c.Archives) == 0 || len(c.NFPMs) == 0 {
		t.Fatalf(".goreleaser.yaml has %d archives and %d nfpm packages", len(c.Archives), len(c.NFPMs))
	}
	for _, a := range c.Archives {
		var got []string
		for _, id := range a.IDs {
			got = append(got, binary[id])
		}
		for _, f := range a.Files {
			if path.Base(f.Src) == gitRemote {
				got = append(got, gitRemote)
			}
		}
		check(t, ".goreleaser.yaml (archive "+a.ID+")", got, append(slices.Clone(all), gitRemote))
	}
	for _, p := range c.NFPMs {
		// A package gets a program as a build (ids), or as a file.
		var got []string
		for _, id := range p.IDs {
			got = append(got, binary[id])
		}
		for _, f := range p.Contents {
			switch b := path.Base(f.Src); {
			case path.Base(f.Dst) == gitRemote:
				got = append(got, gitRemote)
			case slices.Contains(all, b):
				got = append(got, b)
			}
		}
		slices.Sort(got)
		check(t, ".goreleaser.yaml (package "+p.ID+")", slices.Compact(got), append(slices.Clone(all), gitRemote))
	}
}

// testMake checks the programs that make build builds.
func testMake(t *testing.T, all []string) {
	if runtime.GOOS == "windows" {
		t.Skip("the Makefile needs a Unix host")
	}
	cmd := exec.Command("make", "-n", "build")
	cmd.Dir = ".."
	// The make of a run of this test under make has its own flags.
	cmd.Env = slices.DeleteFunc(os.Environ(), func(kv string) bool {
		return strings.HasPrefix(kv, "MAKE") || strings.HasPrefix(kv, "MFLAGS=")
	})
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("make -n build: %v", err)
	}
	var got []string
	for line := range strings.Lines(string(out)) {
		if strings.Contains(line, "go build ") {
			got = append(got, buildPrograms(line, all)...)
		}
	}
	check(t, "make build", got, all)
	if !regexp.MustCompile(`(?m)^ln -sf sandpit \S*/` + gitRemote + `$`).Match(out) {
		t.Errorf("make build does not make the link %s", gitRemote)
	}
}

// packagePattern is a package argument of go build.
var packagePattern = regexp.MustCompile(`\./cmd/([A-Za-z0-9_.-]+)`)

// buildPrograms returns the programs of all that a go build command makes.
// The pattern ./cmd/sandpit-credential-... stands for each program that
// starts with sandpit-credential-.
func buildPrograms(line string, all []string) []string {
	var got []string
	for _, m := range packagePattern.FindAllStringSubmatch(line, -1) {
		prefix, wild := strings.CutSuffix(m[1], "...")
		if !wild {
			got = append(got, m[1])
			continue
		}
		for _, p := range all {
			if strings.HasPrefix(p, prefix) {
				got = append(got, p)
			}
		}
	}
	return got
}

// workflowJob is a job of a GitHub workflow.
type workflowJob struct {
	Defaults struct{ Run struct{ Shell string } }
	Steps    []struct{ Shell, Run string }
}

// workflowJobs returns the jobs of a workflow by their IDs.
func workflowJobs(t *testing.T, file string) map[string]workflowJob {
	t.Helper()
	var w struct{ Jobs map[string]workflowJob }
	if err := yaml.Unmarshal([]byte(read(t, file)), &w); err != nil {
		t.Fatal(err)
	}
	return w.Jobs
}

// windowsBuilds returns the go build lines with the daemon in the Windows
// jobs of a workflow.
func windowsBuilds(t *testing.T, file string) []string {
	t.Helper()
	var lines []string
	for _, j := range workflowJobs(t, file) {
		for _, s := range j.Steps {
			if s.Shell != "pwsh" && (s.Shell != "" || j.Defaults.Run.Shell != "pwsh") {
				continue
			}
			for l := range strings.Lines(s.Run) {
				if strings.Contains(l, "go build ") && strings.Contains(l, "./cmd/sandpitd") {
					lines = append(lines, l)
				}
			}
		}
	}
	return lines
}

// installerPrograms returns the programs that the Windows installer puts
// into its folder bin, with no suffix.
func installerPrograms(t *testing.T) []string {
	t.Helper()
	d := xml.NewDecoder(strings.NewReader(read(t, "packaging/windows/sandpit.wxs")))
	var got []string
	for {
		tok, err := d.Token()
		if errors.Is(err, io.EOF) {
			return got
		}
		if err != nil {
			t.Fatal(err)
		}
		e, ok := tok.(xml.StartElement)
		if !ok || e.Name.Local != "File" {
			continue
		}
		for _, a := range e.Attr {
			if a.Name.Local != "Source" {
				continue
			}
			if f, ok := strings.CutPrefix(a.Value, `$(var.SourceDir)\bin\`); ok {
				p, exe := strings.CutSuffix(f, ".exe")
				if !exe {
					t.Errorf("the installer puts %s into bin", f)
				}
				got = append(got, p)
			}
		}
	}
}
