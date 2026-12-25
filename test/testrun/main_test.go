package main

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// write makes the file name in dir and returns its path.
func write(t *testing.T, dir, name, text string) string {
	t.Helper()
	p := filepath.Join(dir, filepath.FromSlash(name))
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

// read returns the text of a file.
func read(t *testing.T, name string) string {
	t.Helper()
	b, err := os.ReadFile(name)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// contains checks that text has each part, in this order.
func contains(t *testing.T, what, text string, parts ...string) {
	t.Helper()
	rest := text
	for _, p := range parts {
		_, after, ok := strings.Cut(rest, p)
		if !ok {
			t.Errorf("%s: no %q at its place in:\n%s", what, p, text)
			return
		}
		rest = after
	}
}

// module1 is a module with each kind of failure.
var module1 = map[string]string{
	"go.mod": "module example.com/m\n\ngo 1.24\n",
	"a/a_test.go": `package a

import "testing"

func TestOK(t *testing.T)   { t.Log("quiet") }
func TestSkip(t *testing.T) { t.Skip("not here") }
func TestBad(t *testing.T) {
	t.Run("one", func(t *testing.T) { t.Error("line one\nline two") })
	t.Run("two", func(t *testing.T) { t.Log("not in the log") })
}
`,
	"build/b_test.go": `package build

import "testing"

func TestX(t *testing.T) { missing() }
`,
	"exit/e_test.go": `package exit

import (
	"os"
	"testing"
)

func TestMain(m *testing.M) { m.Run(); os.Exit(3) }
func TestFine(t *testing.T) {}
`,
	"hang/h_test.go": `package hang

import "testing"

func TestHang(t *testing.T) { select {} }
`,
	"panic/p_test.go": `package panic

import "testing"

func TestPanic(t *testing.T) { var m map[string]int; m["a"] = 1 }
`,
}

// module2 is a module whose test programs do not end in the usual way. Each
// package has the failed test TestKnown.
var module2 = map[string]string{
	"go.mod": "module example.com/m\n\ngo 1.24\n",
	// The later test never runs.
	"panic/p_test.go": `package panic

import "testing"

func TestKnown(t *testing.T) {
	t.Run("sub", func(t *testing.T) { var m map[string]int; m["a"] = 1 })
}
func TestReal(t *testing.T)  { t.Error("real") }
`,
	// The panic comes after more error lines than testrun keeps.
	"errors/e_test.go": `package errors

import "testing"

func TestKnown(t *testing.T) {
	for range 100 {
		t.Error("one more")
	}
	panic("late")
}
func TestReal(t *testing.T) { t.Error("real") }
`,
	"other/o_test.go": `package other

import (
	"testing"
	"time"
)

func TestKnown(t *testing.T) { t.Error("known") }
func TestReal(t *testing.T) {
	go func() { panic("in a goroutine") }()
	time.Sleep(time.Minute)
}
`,
	"exit/e_test.go": `package exit

import (
	"os"
	"testing"
)

func TestKnown(t *testing.T) { os.Exit(1) }
func TestReal(t *testing.T)  { t.Error("real") }
`,
	"main/m_test.go": `package main

import "testing"

func TestMain(m *testing.M)  { m.Run(); panic("after the tests") }
func TestKnown(t *testing.T) { t.Error("known") }
`,
	// The panic of another program does not stop the tests.
	"child/c_test.go": `package child

import (
	"fmt"
	"testing"
)

func TestKnown(t *testing.T) {
	fmt.Println("panic: in a program that the test runs")
	t.Error("known")
}
func TestFine(t *testing.T) {}
`,
}

// TestKnownStops checks that a list of known failures does not hide the end
// of a test program: the later tests of the package did not run.
func TestKnownStops(t *testing.T) {
	dir := t.TempDir()
	var known strings.Builder
	for name, text := range module2 {
		write(t, dir, name, text)
		if pkg, _, ok := strings.Cut(name, "/"); ok {
			known.WriteString("example.com/m/" + pkg + " TestKnown # why\n")
		}
	}
	list := write(t, dir, "known.txt", known.String())
	t.Chdir(dir)
	for _, k := range []string{"GOFLAGS", "GOWORK", "GO", "GITHUB_ACTIONS", "GITHUB_STEP_SUMMARY"} {
		t.Setenv(k, "")
	}
	for pkg, want := range map[string][]string{
		"panic":  {"=== Failed (1):\nFAIL example.com/m/panic TestKnown (", "panic: assignment to entry in nil map"},
		"errors": {"=== Failed (1):\nFAIL example.com/m/errors TestKnown (", "one more"},
		"other":  {"    example.com/m/other TestKnown (why)\n", "=== Failed (1):\nFAIL example.com/m/other TestReal (", "the test did not end", "panic: in a goroutine"},
		"exit":   {"=== Failed (1):\nFAIL example.com/m/exit TestKnown (", "the test did not end"},
		"main":   {"    example.com/m/main TestKnown (why)\n", "=== Failed (1):\nFAIL example.com/m/main (", "a panic outside of its tests", "panic: after the tests"},
		"child":  nil,
	} {
		for _, v := range []string{"", "-v"} {
			var out bytes.Buffer
			args := []string{"run", "-known", list, "--", "-count=1", "./" + pkg}
			if v != "" {
				args = append(args, v)
			}
			err := run(args, &out)
			if want == nil {
				if err != nil {
					t.Errorf("%s %s: %v, output:\n%s", pkg, v, err, out.String())
				}
				contains(t, pkg, out.String(), "1 passed, 1 failed", "    example.com/m/"+pkg+" TestKnown (why)\n")
				continue
			}
			if !errors.Is(err, errFailed) {
				t.Errorf("%s %s: %v, want a failure", pkg, v, err)
			}
			contains(t, pkg, out.String(), want...)
		}
	}
}

// A known test that stops the program with no text is a failure too.
func TestEndBeforeLast(t *testing.T) {
	in := `{"Action":"run","Package":"p","Test":"TestA"}
{"Action":"output","Package":"p","Test":"TestA","Output":"    a_test.go:1: x\n","OutputType":"error"}
{"Action":"fail","Package":"p","Test":"TestA"}
{"Action":"output","Package":"p","Output":"FAIL\tp\t0.1s\n","OutputType":"frame"}
{"Action":"fail","Package":"p"}
`
	c := &collector{out: &bytes.Buffer{}, results: &bytes.Buffer{}}
	if err := c.read(strings.NewReader(in)); err != nil {
		t.Fatal(err)
	}
	s := c.summary(map[string]string{"p TestA": "why"}, 0)
	if len(s.known) != 1 || len(s.failed) != 1 || s.failed[0].Test != "" || !strings.Contains(s.failed[0].Errors[0], "before all of its tests ran") {
		t.Errorf("known %+v, failed %+v", s.known, s.failed)
	}
}

// TestRun runs the real go test on a module with each kind of failure.
func TestRun(t *testing.T) {
	dir := t.TempDir()
	for name, text := range module1 {
		write(t, dir, name, text)
	}
	t.Chdir(dir)
	for _, k := range []string{"GOFLAGS", "GOWORK", "GO"} {
		t.Setenv(k, "")
	}
	t.Setenv("GITHUB_ACTIONS", "true")
	page := filepath.Join(dir, "page.md")
	t.Setenv("GITHUB_STEP_SUMMARY", page)
	results := filepath.Join(dir, "results", "1", resultsFile)

	var out bytes.Buffer
	err := run([]string{"run", "-title", "Unit tests", "-results", results, "--", "-count=1", "-timeout", "5s", "./..."}, &out)
	if !errors.Is(err, errFailed) {
		t.Fatalf("run gave %v; output:\n%s", err, out.String())
	}
	log, end, ok := strings.Cut(out.String(), "\n=== Unit tests: ")
	if !ok {
		t.Fatalf("no summary in the output:\n%s", out.String())
	}
	contains(t, "log", log, "undefined: missing")
	contains(t, "log", log, "a_test.go:8: line one\n        line two\n", "--- FAIL: TestBad", "FAIL\texample.com/m/a")
	contains(t, "log", log, "panic: test timed out after 5s")
	if strings.Contains(log, "not in the log") || strings.Contains(log, "=== RUN") {
		t.Errorf("the log has the output of a test that passed:\n%s", log)
	}
	contains(t, "summary", end, "5 packages: 2 passed, 3 failed, 1 skipped, in ")
	contains(t, "summary", end, "=== Failed (5):\n")
	contains(t, "summary", end, "FAIL example.com/m/a TestBad/one (", ")\n     a_test.go:8: line one\n         line two\n")
	contains(t, "summary", end, "FAIL example.com/m/build (", ")\n     the build failed\n", "undefined: missing")
	contains(t, "summary", end, "FAIL example.com/m/exit (", ")\n     no test failed, but the test program ended with an error")
	contains(t, "summary", end, "FAIL example.com/m/hang TestHang (", ")\n     the test did not end\n     panic: test timed out after 5s\n")
	contains(t, "summary", end, "FAIL example.com/m/panic TestPanic (", ")\n     panic: assignment to entry in nil map")
	contains(t, "annotations", end, "::error file=example.com/m/a/a_test.go,line=8,title=example.com/m/a TestBad/one::line one\n")
	contains(t, "annotations", end, "line=5,title=example.com/m/build::undefined: missing\n")
	contains(t, "page", read(t, page), "### Unit tests\n", "**FAIL** `example.com/m/a TestBad/one`\n\n```text\na_test.go:8: line one\n    line two\n```\n")

	got := map[string]string{}
	all, err := readResults(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range all.results {
		got[r.Test] = r.Outcome
	}
	for test, want := range map[string]string{"TestOK": pass, "TestSkip": skip, "TestBad": fail, "TestHang": fail, "TestPanic": fail, "TestFine": pass} {
		if got[test] != want {
			t.Errorf("the result of %s is %q, want %q", test, got[test], want)
		}
	}
	if len(got) != 6 {
		t.Errorf("the result file has %v", got)
	}

	// Failures with a known reason. Only the tests of the list are known: the
	// other failures fail the run.
	known := write(t, dir, "known.txt", "# A comment.\n\nexample.com/m/a TestOK TestBad TestSkip # Unix paths\nexample.com/m/panic TestGone # why\n")
	out.Reset()
	if err := run([]string{"run", "-known", known, "--", "-count=1", "./a"}, &out); err != nil {
		t.Errorf("run with -known gave %v; output:\n%s", err, out.String())
	}
	contains(t, "known failures", out.String(), "a_test.go:8: line one", "=== Known failures, which do not fail the run",
		"    example.com/m/a TestBad (Unix paths)\n", "::notice::these tests of ", ": example.com/m/a TestOK, example.com/m/a TestSkip\n")
	if strings.Contains(out.String(), "::error") || strings.Contains(out.String(), "=== Failed") {
		t.Errorf("a known failure is an error:\n%s", out.String())
	}
	out.Reset()
	if err := run([]string{"run", "-known", known, "--", "-count=1", "./a", "./exit"}, &out); !errors.Is(err, errFailed) {
		t.Errorf("run with another failure gave %v", err)
	}
	contains(t, "another failure", out.String(), "    example.com/m/a TestBad (Unix paths)\n", "=== Failed (1):\nFAIL example.com/m/exit (")
	// The rest of the package did not run after a test that did not end.
	known = write(t, dir, "known.txt", "example.com/m/panic TestPanic # why\nexample.com/m/hang TestHang # why\n")
	out.Reset()
	if err := run([]string{"run", "-known", known, "--", "-count=1", "-timeout", "5s", "./hang"}, &out); !errors.Is(err, errFailed) {
		t.Errorf("run with a known test that does not end gave %v", err)
	}

	// All output with -v.
	out.Reset()
	if err := run([]string{"run", "--", "-v", "-count=1", "-run", "TestOK", "./a"}, &out); err != nil {
		t.Errorf("run -v gave %v", err)
	}
	contains(t, "output with -v", out.String(), "=== RUN   TestOK\n", "a_test.go:5: quiet\n", "--- PASS: TestOK", "\nPASS\n", "1 passed, 0 failed, 0 skipped")

	out.Reset()
	if err := run([]string{"run", "--", "-v", "-count=1", "-run", "TestBad", "./a"}, &out); !errors.Is(err, errFailed) {
		t.Errorf("run -v gave %v", err)
	}
	contains(t, "an error with -v", out.String(), "    a_test.go:9: not in the log\n", "=== Failed (1):\nFAIL example.com/m/a TestBad/one (", ")\n     a_test.go:8: line one\n         line two\n")

	// An error of the command itself.
	out.Reset()
	if err := run([]string{"run", "--", "-count=x", "./a"}, &out); err == nil || errors.Is(err, errFailed) {
		t.Errorf("run with a bad flag gave %v", err)
	}
}

// TestEndTooEarly checks the output of a go test that somebody stopped, and
// lines that are no events.
func TestEndTooEarly(t *testing.T) {
	var out, results bytes.Buffer
	c := &collector{out: &out, results: &results}
	in := `{"Action":"start","Package":"p"}
not an event
{"Action":"run","Package":"p","Test":"TestA"}
{"Action":"output","Package":"p","Test":"TestA","Output":"=== RUN   TestA\n","OutputType":"frame"}
{"Action":"run","Package":"p","Test":"TestA/x"}
{"Action":"output","Package":"p","Test":"TestA/x","Output":"    a_test.go:1: \u001b[31mred\n","OutputType":"error"}
{"Action":"output","Package":"p","Tes`
	if err := c.read(strings.NewReader(in)); err != nil {
		t.Fatal(err)
	}
	s := c.summary(nil, 0)
	s.write(runOptions{title: "T"}, &out)
	contains(t, "output", out.String(), "not an event\n", "=== T: 1 package: 0 passed, 1 failed, 0 skipped",
		"FAIL p TestA/x (0.00s)\n     the test did not end\n     a_test.go:1: \\x1b[31mred\n")
	contains(t, "results", results.String(), `"test":"TestA","outcome":"fail"`)
}

// TestLongErrors checks that one test cannot fill the summary.
func TestLongErrors(t *testing.T) {
	var in strings.Builder
	in.WriteString(`{"Action":"run","Package":"p","Test":"TestA"}` + "\n")
	for range maxErrorLines + 5 {
		in.WriteString(`{"Action":"output","Package":"p","Test":"TestA","OutputType":"error","Output":"    a_test.go:1: ` + strings.Repeat("x", 2*maxLineLength) + `\n"}` + "\n")
	}
	in.WriteString(`{"Action":"fail","Package":"p","Test":"TestA","Elapsed":1.5}` + "\n" +
		`{"Action":"output","Package":"p","Output":"FAIL\n","OutputType":"frame"}` + "\n" + `{"Action":"fail","Package":"p"}` + "\n")
	c := &collector{out: &bytes.Buffer{}, results: &bytes.Buffer{}}
	if err := c.read(strings.NewReader(in.String())); err != nil {
		t.Fatal(err)
	}
	s := c.summary(nil, 0)
	if len(s.failed) != 1 || s.failed[0].Seconds != 1.5 {
		t.Fatalf("failed: %+v", s.failed)
	}
	e := s.failed[0].Errors
	if len(e) != maxErrorLines+1 || e[maxErrorLines] != "(more lines are in the log)" || len([]rune(e[0])) != maxLineLength {
		t.Errorf("got %d lines, the first with %d characters, the last %q", len(e), len([]rune(e[0])), e[len(e)-1])
	}
}

func TestReadKnownErrors(t *testing.T) {
	for text, want := range map[string]string{
		"internal/cli TestA\n":             "no reason",
		"internal/cli TestA #\n":           "no reason",
		"internal/cli # x\n":               "no test",
		"TestA # x\n":                      "not a package",
		"a TestA # x\na TestB TestA # y\n": "two times",
		`internal\cli TestA # x` + "\n":    "not a package",
		"a testA # x\n":                    "not the name",
		"a TestA/b # x\n":                  "not the name",
		"# a comment\n\n  # more\n":        "",
	} {
		_, err := readKnown(write(t, t.TempDir(), "known.txt", text))
		if (want == "") != (err == nil) || err != nil && !strings.Contains(err.Error(), want) {
			t.Errorf("%q gave %v, want %q", text, err, want)
		}
	}
}

func TestAnnotation(t *testing.T) {
	for _, tc := range []struct {
		r    result
		want string
	}{
		{result{Package: "p/q", Test: "TestA", Errors: []string{"a_test.go:7: 5% off, a: b"}}, "::error file=p/q/a_test.go,line=7,title=p/q TestA::5%25 off, a: b"},
		{result{Package: "p", Errors: []string{"the build failed", "p/x.go:3:9: undefined: y"}}, "::error file=p/x.go,line=3,title=p::undefined: y"},
		{result{Package: "p", Test: "TestA/b:c,d"}, "::error title=p TestA/b%3Ac%2Cd::failed"},
		{result{Package: "p", Test: "TestA", Errors: []string{"panic: no file: 3"}}, "::error title=p TestA::panic: no file: 3"},
	} {
		if got := annotation(tc.r); got != tc.want {
			t.Errorf("got  %s\nwant %s", got, tc.want)
		}
	}
}

func TestCodeBlock(t *testing.T) {
	if got := codeBlock("a ``` b\n````\n"); got != "`````text\na ``` b\n````\n`````\n" {
		t.Errorf("got %q", got)
	}
}

// shardPattern runs shard and returns the tests of the pattern.
func shardPattern(t *testing.T, args ...string) []string {
	t.Helper()
	var out bytes.Buffer
	if err := run(append([]string{"shard"}, args...), &out); err != nil {
		t.Fatal(err)
	}
	s, ok := strings.CutPrefix(strings.TrimSuffix(out.String(), "\n"), "^(")
	if s, ok2 := strings.CutSuffix(s, ")$"); ok && ok2 {
		return strings.Split(s, "|")
	}
	t.Fatalf("the output is not a pattern: %q", out.String())
	return nil
}

func TestShard(t *testing.T) {
	dir := t.TempDir()
	tests := write(t, dir, "list", "TestA\nTestB\nTestC\nTestD\nTestSkipMe\nBenchmarkX\nFuzzE\nok  \texample.com/m\t0.1s\n")
	times := write(t, dir, "times", "# How to make it.\ntest gvisor libkrun\nTestA 100 1\nTestB 60 1\nTestC 50 1\nTestGone 9 9\n")
	list := filepath.Join(dir, "new", listFile)
	for _, parts := range []string{"1", "2", "3", "5"} {
		var all []string
		for n := byte('1'); n <= parts[0]; n++ {
			all = append(all, shardPattern(t, "-tests", tests, "-skip", "^TestSkip|^Other", "-times", times, "-column", "gvisor", "-list", list, string(n)+"/"+parts)...)
		}
		slices.Sort(all)
		if want := []string{"FuzzE", "TestA", "TestB", "TestC", "TestD"}; !slices.Equal(all, want) {
			t.Errorf("%s parts have the tests %v, want %v", parts, all, want)
		}
	}
	if got := read(t, list); got != "FuzzE\nTestA\nTestB\nTestC\nTestD\n" {
		t.Errorf("the list is %q", got)
	}
	// 100+50 and 60+60+60: TestD and FuzzE count as the median time.
	if got := shardPattern(t, "-tests", tests, "-skip", "^TestSkip", "-times", times, "-column", "gvisor", "1/2"); !slices.Contains(got, "TestA") || slices.Contains(got, "TestB") {
		t.Errorf("the first part has %v", got)
	}
	// With no times, each part gets the same number of tests.
	if a, b := shardPattern(t, "-tests", tests, "1/2"), shardPattern(t, "-tests", tests, "2/2"); len(a) != 3 || len(b) != 3 {
		t.Errorf("the parts with no times are %v and %v", a, b)
	}

	for _, args := range [][]string{
		{"-tests", tests, "0/2"}, {"-tests", tests, "3/2"}, {"-tests", tests, "2"}, {"-tests", tests, "a/b"}, {"-tests", tests},
		{"-tests", tests, "1/9"}, {"-tests", filepath.Join(dir, "none"), "1/1"}, {"-tests", times, "1/1"},
		{"-tests", tests, "-skip", "(", "1/1"}, {"-tests", tests, "-times", times, "-column", "vz", "1/1"},
	} {
		if err := run(append([]string{"shard"}, args...), &bytes.Buffer{}); err == nil {
			t.Errorf("shard %q gave no error", args)
		}
	}
}

// TestTimes checks the times file, and that times keeps the other column.
func TestTimes(t *testing.T) {
	dir := t.TempDir()
	times := write(t, dir, "times.txt", "# How to make it.\ntest gvisor libkrun\nTestB 60 -\nTestA 100 7\nTestOld 5 -\n")
	write(t, dir, "res/part-1/"+resultsFile, `{"package":"p","test":"TestA","outcome":"pass","seconds":12.6}`+"\n"+`{"package":"p","test":"TestBroken","outcome":"fail","seconds":900}`+"\n")
	write(t, dir, "res/part-1/root/"+resultsFile, `{"package":"p","test":"TestA","outcome":"pass","seconds":2}`+"\n")
	write(t, dir, "res/part-2/"+resultsFile, `{"package":"p","test":"TestC","outcome":"skip","seconds":0}`+"\n"+`{"package":"p","test":"TestB","outc`)
	if err := run([]string{"times", "-times", times, "-column", "gvisor", "-results", filepath.Join(dir, "res")}, &bytes.Buffer{}); err != nil {
		t.Fatal(err)
	}
	if got, want := read(t, times), "# How to make it.\ntest gvisor libkrun\nTestA 13 7\nTestC 0 -\n"; got != want {
		t.Errorf("got:\n%s\nwant:\n%s", got, want)
	}
	for _, text := range []string{"", "TestA 1\n", "test\n", "test a\nTestA\n", "test a\nTestA x\n", "test a\nTestA -1\n", "test a\nTestA NaN\n", "test a\nTestA 1\nTestA 2\n", "test a\nfoo 1\n"} {
		if _, err := readTimes(write(t, dir, "bad", text)); err == nil {
			t.Errorf("no error for the times file %q", text)
		}
	}
}

func TestReport(t *testing.T) {
	dir := t.TempDir()
	res := filepath.Join(dir, "res")
	page := filepath.Join(dir, "page.md")
	report := func() (string, error) {
		var out bytes.Buffer
		err := run([]string{"report", "-title", "E2E", "-summary", page, "-results", res}, &out)
		return out.String(), err
	}
	if _, err := report(); err == nil || !strings.Contains(err.Error(), "no result file") {
		t.Errorf("a report of a missing folder gave %v", err)
	}
	list := "TestA\nTestB\nTestC\n"
	write(t, res, "part-1/"+listFile, list)
	write(t, res, "part-2/"+listFile, list)
	if _, err := report(); err == nil || errors.Is(err, errFailed) {
		t.Errorf("a report with no results gave %v", err)
	}
	// A manual run with a pattern has no test list, and the pattern can match
	// no test.
	empty := filepath.Join(dir, "empty")
	write(t, empty, "part-1/"+resultsFile, "")
	if err := run([]string{"report", "-summary", page, "-results", empty}, &bytes.Buffer{}); err != nil {
		t.Errorf("a report of a run with no test gave %v", err)
	}
	write(t, res, "part-1/"+resultsFile, `{"package":"p","test":"TestA","outcome":"pass","seconds":90}`+"\n"+`{"package":"p","test":"TestB","outcome":"skip","seconds":0}`+"\n")
	out, err := report()
	if !errors.Is(err, errFailed) {
		t.Errorf("a report with a missing test gave %v", err)
	}
	contains(t, "missing test", out, "1 passed, 0 failed, 1 skipped", "part-1: 2 tests, 1.5 min", "1 test with no result", "TestC")

	write(t, res, "part-2/"+resultsFile, `{"package":"p","test":"TestC","outcome":"pass","seconds":30}`+"\n")
	if out, err = report(); err != nil {
		t.Errorf("a good report gave %v:\n%s", err, out)
	}
	contains(t, "page", read(t, page), "### E2E\n", "2 passed, 0 failed, 1 skipped", "| `part-2` | 1 | 0.5 min |", "| `TestA` | 90 s |")

	write(t, res, "part-2/"+resultsFile, `{"package":"p","test":"TestC","outcome":"fail","seconds":30,"errors":["c_test.go:1: no"]}`+"\n")
	if out, err = report(); !errors.Is(err, errFailed) {
		t.Errorf("a report with a failure gave %v", err)
	}
	contains(t, "failure", out, "=== Failed (1):\nFAIL p TestC (30.00s)\n     c_test.go:1: no\n")
}

func TestCover(t *testing.T) {
	dir := t.TempDir()
	profile := write(t, dir, "c.out", "mode: atomic\nm/a/x.go:1.1,2.2 3 1\nm/a/y.go:1.1,2.2 1 0\nm/a/y.go:1.1,2.2 1 0\nm/b/z.go:1.1,2.2 4 0\nm/b/z.go:1.1,2.2 4 7\nm/c/z.go:1.1,2.2 2 0\n")
	page := filepath.Join(dir, "page.md")
	var out bytes.Buffer
	if err := run([]string{"cover", "-summary", page, profile}, &out); err != nil {
		t.Fatal(err)
	}
	if got, want := out.String(), "  75.0 %  m/a\n 100.0 %  m/b\n   0.0 %  m/c\n  70.0 %  all packages\n"; got != want {
		t.Errorf("got:\n%s\nwant:\n%s", got, want)
	}
	contains(t, "page", read(t, page), "### Coverage of the unit tests: 70.0 %", "| `m/a` | 4 | 75.0 % |")
	for _, text := range []string{"", "m/a/x.go:1.1,2.2 3 1\n", "mode: set\nfoo\n", "mode: set\nm/a/x.go:1.1,2.2 x 1\n"} {
		if err := run([]string{"cover", write(t, dir, "bad.out", text)}, &out); err == nil {
			t.Errorf("no error for the profile %q", text)
		}
	}
}

// TestWindowsFailures checks the list of the known failures on Windows: each
// test of the list is in the code.
func TestWindowsFailures(t *testing.T) {
	const file = "windows-failures.txt"
	known, err := readKnown(file)
	if err != nil {
		t.Fatal(err)
	}
	code := map[string]map[string]bool{}
	for key := range known {
		pkg, test, _ := strings.Cut(key, " ")
		if code[pkg] == nil {
			code[pkg] = testNames(t, filepath.Join("..", "..", filepath.FromSlash(pkg)))
		}
		if !code[pkg][test] {
			t.Errorf("%s has the test %s, which is not in the code: remove it from the file", file, key)
		}
	}
}

// testNames returns the names of the tests in the files of a package.
func testNames(t *testing.T, dir string) map[string]bool {
	t.Helper()
	files, err := filepath.Glob(filepath.Join(dir, "*_test.go"))
	if err != nil {
		t.Fatal(err)
	}
	names := map[string]bool{}
	for _, f := range files {
		for _, m := range regexp.MustCompile(`(?m)^func ((?:Test|Fuzz)\w*)\(`).FindAllStringSubmatch(read(t, f), -1) {
			names[m[1]] = true
		}
	}
	return names
}

// TestE2ETimes checks the times file of the repository: each test of the
// file is in the code. A test that is not in the file counts as a usual
// test, so a new test needs no line.
func TestE2ETimes(t *testing.T) {
	const dir = "../e2e"
	times, err := readTimes(filepath.Join(dir, "times.txt"))
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []string{"gvisor", "libkrun"} {
		if m, err := times.column(c); err != nil || len(m) < 100 {
			t.Errorf("the column %s has %d times: %v", c, len(m), err)
		}
	}
	code := testNames(t, dir)
	for name := range times.rows {
		if !code[name] {
			t.Errorf("times.txt has %s, but test/e2e does not: remove the line", name)
		}
	}
}
