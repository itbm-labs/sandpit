package repofiles

import (
	"os"
	"os/exec"
	"path"
	"regexp"
	"strings"
	"testing"
)

// TestNoticeNamesEachModule checks that NOTICE names each Go module in the
// programs, for each operating system. Most licences ask for the copyright
// notice of a module with the binary. For some modules, NOTICE also gives the
// version and the address of its source code: the version must be correct.
func TestNoticeNamesEachModule(t *testing.T) {
	if testing.Short() {
		t.Skip("go list can download modules")
	}
	named := map[string]bool{}
	for _, m := range regexp.MustCompile(`[A-Za-z0-9.-]+\.[a-z]+(/[A-Za-z0-9._~-]+)+`).FindAllString(read(t, "NOTICE"), -1) {
		// NOTICE can also name a package of the module.
		for m = strings.TrimRight(m, "."); strings.Contains(m, "/"); m = path.Dir(m) {
			named[m] = true
		}
	}
	versions := map[string]string{}
	for _, m := range regexp.MustCompile(`(\S+/\S+) (v[0-9]+\.[0-9]+\.[0-9]+[0-9A-Za-z.-]*)`).FindAllStringSubmatch(read(t, "NOTICE"), -1) {
		versions[m[1]] = m[2]
	}
	missing := map[string]string{}
	for _, goos := range []string{"linux", "darwin", "windows"} {
		cmd := exec.Command("go", "list", "-deps", "-f", "{{with .Module}}{{if not .Main}}{{.Path}}@{{.Version}}{{end}}{{end}}", "./cmd/...")
		cmd.Dir = root
		// With cgo, go list also finds the modules with C code.
		cmd.Env = append(os.Environ(), "GOOS="+goos, "GOARCH=amd64", "CGO_ENABLED=1")
		var errOut strings.Builder
		cmd.Stderr = &errOut
		out, err := cmd.Output()
		if err != nil {
			t.Fatalf("go list for %s: %v\n%s", goos, err, errOut.String())
		}
		for _, f := range strings.Fields(string(out)) {
			m, v, _ := strings.Cut(f, "@")
			if !named[m] {
				missing[m] = goos
			}
			if n := versions[m]; n != "" && n != v {
				t.Errorf("NOTICE has the version %s of %s, but the program for %s contains %s; correct the version and the address of the source code", n, m, goos, v)
				delete(versions, m)
			}
		}
	}
	for m, goos := range missing {
		t.Errorf("NOTICE does not name the module %s, which a program for %s contains; add its licence and its copyright notice", m, goos)
	}
}
