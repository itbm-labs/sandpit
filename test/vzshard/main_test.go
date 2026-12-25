package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
)

// write makes the file name in dir and returns its path.
func write(t *testing.T, dir, name, text string) string {
	t.Helper()
	p := filepath.Join(dir, name)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

// plan runs the command plan and returns the groups.
func plan(t *testing.T, args ...string) []string {
	t.Helper()
	var out bytes.Buffer
	if err := run(append([]string{"plan"}, args...), &out); err != nil {
		t.Fatal(err)
	}
	s, ok := strings.CutPrefix(out.String(), "shards=")
	if !ok || strings.Count(s, "\n") != 1 {
		t.Fatalf("the output is not one shards line: %q", out.String())
	}
	var groups []string
	if err := json.Unmarshal([]byte(s), &groups); err != nil {
		t.Fatal(err)
	}
	return groups
}

func TestPlanGivesEachTestOneTime(t *testing.T) {
	dir := t.TempDir()
	names := []string{"TestA", "TestB", "TestC", "TestD", "TestE", "TestF", "TestG"}
	list := write(t, dir, "tests.txt", strings.Join(names, "\n")+"\n")
	for _, size := range []string{"0", "1", "2", "3", "7", "100"} {
		groups := plan(t, "-tests", list, "-results", filepath.Join(dir, "no-folder"), "-size", size)
		var got []string
		for _, g := range groups {
			f := strings.Fields(g)
			if len(f) == 0 {
				t.Errorf("size %s: an empty group", size)
			}
			got = append(got, f...)
		}
		slices.Sort(got)
		if !slices.Equal(got, names) {
			t.Errorf("size %s: the groups have the tests %v", size, got)
		}
		if size == "3" && len(groups) != 3 {
			t.Errorf("size 3: got %d groups, want 3", len(groups))
		}
		if size == "0" && len(groups) != 1 {
			t.Errorf("size 0: got %d groups, want 1", len(groups))
		}
	}
}

func TestPlanLeavesOutTestsWithAResult(t *testing.T) {
	dir := t.TempDir()
	list := write(t, dir, "tests.txt", "TestA\nTestB\nTestC\nTestD\n")
	res := filepath.Join(dir, "results")
	write(t, res, "round-1-0/"+resultFile, `{"test":"TestA","outcome":"pass","attempt":1}`+"\n"+`{"test":"TestB","outcome":"fail","attempt":1}`+"\n"+`{"test":"TestC","outc`)
	write(t, res, "round-1-1/"+resultFile, `{"test":"TestD","outcome":"","attempt":1}`+"\n")
	if got := plan(t, "-tests", list, "-results", res, "-size", "5"); !slices.Equal(got, []string{"TestC TestD"}) {
		t.Errorf("got the groups %q", got)
	}
	// All tests have a result: the list is empty, and not null.
	write(t, res, "round-2-0/"+resultFile, `{"test":"TestC","outcome":"skip","attempt":1}`+"\n"+`{"test":"TestD","outcome":"pass","attempt":1}`+"\n")
	var out bytes.Buffer
	if err := run([]string{"plan", "-tests", list, "-results", res, "-size", "5"}, &out); err != nil || out.String() != "shards=[]\n" {
		t.Errorf("got %q, %v", out.String(), err)
	}
	// A second attempt of the workflow run starts again.
	write(t, res, "again/"+resultFile, `{"test":"TestA","outcome":"pass","attempt":2}`+"\n")
	if got := plan(t, "-tests", list, "-results", res, "-size", "1"); !slices.Equal(got, []string{"TestB", "TestC", "TestD"}) {
		t.Errorf("second attempt: got the groups %q", got)
	}
}

func TestPlanRefusesOtherNames(t *testing.T) {
	list := write(t, t.TempDir(), "tests.txt", "TestA\nTestB$(id)\n")
	if err := run([]string{"plan", "-tests", list, "-size", "5"}, &bytes.Buffer{}); err == nil {
		t.Error("plan accepts a name that is not the name of a test")
	}
}

func TestReport(t *testing.T) {
	many := make([]string, 20)
	for i := range many {
		many[i] = "Test" + string(rune('A'+i))
	}
	good := func(n int) string {
		var b strings.Builder
		for _, name := range many[:n] {
			b.WriteString(`{"test":"` + name + `","outcome":"pass","vms":2,"attempt":1}` + "\n")
		}
		return b.String()
	}
	for _, c := range []struct {
		name, results, wantErr string
		want                   []string
	}{
		{"all pass", good(20), "", []string{"| 20 | 0 | 0 | 0 | 40 |"}},
		{"few with no result", good(18), "", []string{"| 18 | 0 | 0 | 2 | 36 |", "`TestS`, `TestT`"}},
		{"many with no result", good(17), "3 of 20 tests have no result", []string{"| 17 | 0 | 0 | 3 | 34 |"}},
		{"no results", "", "20 of 20 tests have no result", nil},
		{"one failed", good(19) + `{"test":"TestT","outcome":"fail","output":"the reason","attempt":1}` + "\n", "1 tests failed", []string{"Failed: `TestT`"}},
		// A test that got two results keeps the failure.
		{"passed and failed", good(20) + `{"test":"TestT","outcome":"fail","attempt":1}` + "\n" + `{"test":"TestT","outcome":"pass","attempt":1}` + "\n", "1 tests failed", nil},
	} {
		t.Run(c.name, func(t *testing.T) {
			dir := t.TempDir()
			list := write(t, dir, "tests.txt", strings.Join(many, "\n"))
			write(t, dir, "results/a/"+resultFile, c.results)
			sum := filepath.Join(dir, "summary.md")
			var out bytes.Buffer
			err := run([]string{"report", "-tests", list, "-results", filepath.Join(dir, "results"), "-summary", sum}, &out)
			if c.wantErr == "" && err != nil || c.wantErr != "" && (err == nil || !strings.Contains(err.Error(), c.wantErr)) {
				t.Errorf("got the error %v, want %q", err, c.wantErr)
			}
			md, err := os.ReadFile(sum)
			if err != nil {
				t.Fatal(err)
			}
			for _, w := range c.want {
				if !strings.Contains(string(md), w) {
					t.Errorf("the summary has no %q:\n%s", w, md)
				}
			}
			if strings.Contains(c.results, "the reason") && !strings.Contains(out.String(), "the reason") {
				t.Errorf("the output of the failed test is missing:\n%s", out.String())
			}
		})
	}
}

// TestRun runs a stand-in for the test program.
func TestRun(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the stand-in is a shell script")
	}
	t.Setenv("SANDPIT_E2E_BIN", "")
	t.Setenv("GITHUB_RUN_ATTEMPT", "3")
	dir := t.TempDir()
	bin := write(t, dir, "e2e.test", `#!/bin/sh
for a; do case $a in -test.run=*) name=${a#-test.run=^}; name=${name%$} ;; esac; done
echo "=== RUN   $name"
case $name in
TestGood) echo "--- PASS: TestGood (0.00s)"; echo PASS ;;
TestSkip) echo "--- SKIP: TestSkip (0.00s)"; echo PASS ;;
TestBad) echo "why it failed"; echo "--- FAIL: TestBad (0.00s)"; exit 1 ;;
TestCrash) echo "--- PASS: TestCrash (0.00s)"; echo "panic: at the end"; exit 2 ;;
esac
`)
	if err := os.Chmod(bin, 0o755); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	res := filepath.Join(dir, "results")
	if err := run([]string{"run", "-bin", bin, "-out", res, "TestGood TestSkip", "TestBad", "TestCrash", "TestNothing"}, &out); err != nil {
		t.Fatal(err)
	}
	done, err := readResults(res)
	if err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string]string{"TestGood": pass, "TestSkip": skip, "TestBad": fail, "TestCrash": fail, "TestNothing": fail} {
		if r := done[name]; r.Outcome != want || r.Attempt != 3 {
			t.Errorf("%s: got %q in the attempt %d, want %q in 3", name, r.Outcome, r.Attempt, want)
		}
	}
	if !strings.Contains(done["TestBad"].Output, "why it failed") {
		t.Errorf("the result has no output: %+v", done["TestBad"])
	}
}

func TestTail(t *testing.T) {
	if got := tail("one\ntwo\n", 100); got != "one\ntwo\n" {
		t.Errorf("got %q", got)
	}
	if got := tail("one\ntwo\nthree\n", 8); got != "...\nthree\n" {
		t.Errorf("got %q", got)
	}
}

func TestErrorLines(t *testing.T) {
	const out = "=== RUN   TestX\n" +
		"    x_test.go:12: the first error\n" +
		"        {\"level\":\"DEBUG\",\"msg\":\"x_test.go:1: not a line of the test\"}\n" +
		"    daemon_test.go:115: log of daemon testx\n" +
		"--- FAIL: TestX (1.00s)\n"
	const want = "    x_test.go:12: the first error\n    daemon_test.go:115: log of daemon testx\n"
	if got := errorLines(out, 5); got != want {
		t.Errorf("errorLines: %q", got)
	}
	if got := errorLines(out, 1); got != "    x_test.go:12: the first error\n" {
		t.Errorf("errorLines with a limit of one line: %q", got)
	}
	if got := errorLines("a_test.go:1: "+strings.Repeat("x", 2000), 1); len(got) != 1001 {
		t.Errorf("a long line has %d bytes", len(got))
	}
}
