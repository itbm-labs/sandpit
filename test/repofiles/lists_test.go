package repofiles

import (
	"path"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// testingPage has the lists of the tests and of the fuzz targets.
const testingPage = "docs/dev/testing.md"

// testFuncs returns the names of the functions of all test files with the
// prefix Test or Fuzz, for each package folder.
func testFuncs(t *testing.T, prefix string) map[string][]string {
	t.Helper()
	re := regexp.MustCompile(`(?m)^func (` + prefix + `[A-Za-z0-9_]*)\(`)
	out := map[string][]string{}
	walk(t, func(p string) {
		for _, m := range re.FindAllStringSubmatch(read(t, p), -1) {
			out[path.Dir(p)] = append(out[path.Dir(p)], m[1])
		}
	}, "_test.go")
	return out
}

// TestFuzzTargetsAreListed checks that the tables of testing.md have each
// fuzz target of the code, and no other target.
func TestFuzzTargetsAreListed(t *testing.T) {
	listed := map[string][]string{}
	row := regexp.MustCompile("^\\| `([^`]+)` \\| (`Fuzz.*`) \\|$")
	name := regexp.MustCompile("`(Fuzz[A-Za-z0-9_]+)`")
	for line := range strings.SplitSeq(section(t, testingPage, "## Fuzz targets"), "\n") {
		if m := row.FindStringSubmatch(line); m != nil {
			for _, f := range name.FindAllStringSubmatch(m[2], -1) {
				listed[m[1]] = append(listed[m[1]], f[1])
			}
		}
	}
	code := testFuncs(t, "Fuzz")
	if len(code) == 0 {
		t.Fatal("found no fuzz target in the code")
	}
	for pkg, targets := range code {
		for _, f := range targets {
			if !slices.Contains(listed[pkg], f) {
				t.Errorf("%s does not list %s of %s", testingPage, f, pkg)
			}
		}
	}
	for pkg, targets := range listed {
		for _, f := range targets {
			if !slices.Contains(code[pkg], f) {
				t.Errorf("%s lists %s of %s, but the code does not have it", testingPage, f, pkg)
			}
		}
	}
}

// contributorPages returns the pages that name tests and make targets.
func contributorPages(t *testing.T) []string {
	t.Helper()
	pages := []string{"CONTRIBUTING.md", "AGENTS.md"}
	walk(t, func(p string) {
		if strings.HasPrefix(p, "docs/dev/") {
			pages = append(pages, p)
		}
	}, ".md")
	return pages
}

// TestNamedTestsExist checks that each test that the contributor pages name
// is in the code. A page can also give the start of a name, for example
// TestMove for all the tests of the move.
func TestNamedTestsExist(t *testing.T) {
	var all []string
	for _, fs := range testFuncs(t, "Test") {
		all = append(all, fs...)
	}
	name := regexp.MustCompile(`\bTest[A-Z][A-Za-z0-9_]*`)
	for _, p := range contributorPages(t) {
		for _, n := range name.FindAllString(read(t, p), -1) {
			if !slices.ContainsFunc(all, func(f string) bool { return strings.HasPrefix(f, n) }) {
				t.Errorf("%s names %s, but the code has no such test", p, n)
			}
		}
	}
}

// TestNamedMakeTargetsExist checks that the Makefile has each target that
// the contributor pages name.
func TestNamedMakeTargetsExist(t *testing.T) {
	targets := map[string]bool{}
	for _, m := range regexp.MustCompile(`(?m)^([a-z][a-z0-9-]*):`).FindAllStringSubmatch(read(t, "Makefile"), -1) {
		targets[m[1]] = true
	}
	// A target in a code span, or in a line of a console block.
	use := regexp.MustCompile("(?m)(?:`|^\\s*\\$ (?:sudo )?)make ([a-z][a-z0-9-]*)")
	for _, p := range contributorPages(t) {
		for _, m := range use.FindAllStringSubmatch(read(t, p), -1) {
			if !targets[m[1]] {
				t.Errorf("%s names the target %q, but the Makefile does not have it", p, m[1])
			}
		}
	}
}

// TestNoPlanPhases checks that no page, API definition, preset or workflow
// names a phase of the plan that the project once had. Such a number tells
// a reader nothing. The phases of a kit have names (install and runtime),
// so they pass.
func TestNoPlanPhases(t *testing.T) {
	re := regexp.MustCompile(`(?i)\bphases? [0-9]|\bphase of the sandpit plan\b`)
	walk(t, func(p string) {
		for i, line := range strings.Split(read(t, p), "\n") {
			if re.MatchString(line) {
				t.Errorf("%s:%d names a phase of the old plan: %s", p, i+1, strings.TrimSpace(line))
			}
		}
	}, ".md", ".yaml", ".yml")
}
