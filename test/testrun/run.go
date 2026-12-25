package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime/debug"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/itbm-labs/sandpit/internal/termtext"
)

// The outcomes of a test.
const (
	pass = "pass"
	fail = "fail"
	skip = "skip"
)

// The limits of the summary. The log of the job has the complete output.
const (
	// maxErrorLines and maxLineLength limit the error lines of one test.
	maxErrorLines = 20
	maxLineLength = 400
	// maxPageErrors is the number of failed tests on the page of the job
	// with their error lines. GitHub refuses a page of more than 1 MiB.
	maxPageErrors = 50
	// maxAnnotations is the number of errors that GitHub shows for a step.
	maxAnnotations = 10
	// maxTestOutput is the most output that the log gets of one failed test
	// when go test runs with no -v.
	maxTestOutput = 4 << 20
)

// event is a line of the output of go test -json. See "go doc test2json" and
// "go help buildjson".
type event struct {
	Action      string
	Package     string
	Test        string
	Output      string
	OutputType  string
	Elapsed     float64
	ImportPath  string
	FailedBuild string
}

// result is the result of a test, or of a package when Test is empty. The
// result file has the top-level tests.
type result struct {
	Package string  `json:"package"`
	Test    string  `json:"test,omitempty"`
	Outcome string  `json:"outcome"`
	Seconds float64 `json:"seconds"`
	// Errors are the first lines of the errors of a failed test.
	Errors []string `json:"errors,omitempty"`
	// stopped tells that the test stopped its test program: it did not end,
	// or it ended with a panic. The later tests of the package did not run.
	stopped bool
	// panicked tells that the test wrote the start of a panic.
	panicked bool
}

// name returns the package and the test, with no name of the module.
func (r result) name() string {
	p := shortPackage(r.Package)
	if r.Test == "" {
		return p
	}
	return p + " " + r.Test
}

// module is the path of the main module with a slash at its end.
var module = func() string {
	if bi, ok := debug.ReadBuildInfo(); ok && bi.Main.Path != "" {
		return bi.Main.Path + "/"
	}
	return ""
}()

// shortPackage returns the path of a package in the module.
func shortPackage(p string) string { return strings.TrimPrefix(p, module) }

// runOptions are the options of run.
type runOptions struct {
	title, results, known, page string
	// annotate writes the errors also as annotations of GitHub.
	annotate bool
	args     []string
}

// runCmd runs go test and writes its output and the summary.
func runCmd(o runOptions, out io.Writer) error {
	known := map[string]string{}
	if o.known != "" {
		var err error
		if known, err = readKnown(o.known); err != nil {
			return err
		}
	}
	var results io.Writer = io.Discard
	if o.results != "" {
		if err := os.MkdirAll(filepath.Dir(o.results), 0o755); err != nil {
			return err
		}
		f, err := os.OpenFile(o.results, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
		if err != nil {
			return err
		}
		defer f.Close()
		results = f
	}
	goTool := os.Getenv("GO")
	if goTool == "" {
		goTool = "go"
	}
	verbose, args := cutVerbose(o.args)
	cmd := exec.Command(goTool, append([]string{"test", "-json"}, args...)...)
	cmd.Stderr = os.Stderr
	pipe, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	start := time.Now()
	if err := cmd.Start(); err != nil {
		return err
	}
	c := &collector{out: out, results: results, verbose: verbose}
	readErr := c.read(pipe)
	if readErr != nil {
		// Let go test end also when nobody reads its output.
		_, _ = io.Copy(io.Discard, pipe)
	}
	waitErr := cmd.Wait()
	s := c.summary(known, time.Since(start))
	s.write(o, out)
	if err := addToPage(o.page, s.markdown(o.title)); err != nil {
		return err
	}
	if readErr != nil {
		return fmt.Errorf("read the output of go test: %w", readErr)
	}
	var ee *exec.ExitError
	switch {
	case len(s.failed) > 0:
		return errFailed
	case waitErr == nil:
		return nil
	case !errors.As(waitErr, &ee) || ee.ExitCode() != 1 || len(s.known) == 0:
		// For example an argument that go test does not know.
		return fmt.Errorf("go test: %w", waitErr)
	}
	return nil
}

// cutVerbose tells if the arguments of go test have -v, and returns the
// arguments with no -v. The output of -json always has all lines, and only
// with no -v does go test mark the lines that are errors.
func cutVerbose(args []string) (verbose bool, rest []string) {
	for i, a := range args {
		if a == "-args" || a == "--args" {
			return verbose, append(rest, args[i:]...)
		}
		if slices.Contains([]string{"-v", "--v", "-v=true", "-test.v"}, a) {
			verbose = true
			continue
		}
		rest = append(rest, a)
	}
	return verbose, rest
}

// readKnown reads the file with the tests that fail for a known reason. It
// returns the reason for each key "PACKAGE TEST". Each line has the folder of
// a package, its tests, and the reason after a number sign.
func readKnown(name string) (map[string]string, error) {
	b, err := os.ReadFile(name)
	if err != nil {
		return nil, err
	}
	known := map[string]string{}
	for i, l := range strings.Split(string(b), "\n") {
		if l = strings.TrimSpace(l); l == "" || l[0] == '#' {
			continue
		}
		list, reason, _ := strings.Cut(l, "#")
		f, reason := strings.Fields(list), strings.TrimSpace(reason)
		switch {
		case strings.Contains(f[0], `\`) || testName.MatchString(f[0]):
			return nil, fmt.Errorf("%s:%d: %q is not a package folder", name, i+1, f[0])
		case len(f) == 1:
			return nil, fmt.Errorf("%s:%d: the package %s has no test", name, i+1, f[0])
		case reason == "":
			return nil, fmt.Errorf("%s:%d: the tests of %s have no reason", name, i+1, f[0])
		}
		for _, test := range f[1:] {
			key := f[0] + " " + test
			if !testName.MatchString(test) {
				return nil, fmt.Errorf("%s:%d: %q is not the name of a test", name, i+1, test)
			}
			if known[key] != "" {
				return nil, fmt.Errorf("%s:%d: the test %s is there two times", name, i+1, key)
			}
			known[key] = reason
		}
	}
	return known, nil
}

// testRun is a test or subtest that started.
type testRun struct {
	outcome string
	errors  []string
	// more tells that errors does not have all lines.
	more bool
	// panicked tells that the output has the start of a panic.
	panicked bool
}

// line is a line of output of a test.
type line struct {
	test, text string
}

// topRun is a top-level test that runs, with its subtests.
type topRun struct {
	tests map[string]*testRun
	// order has the names of tests in the order of their start.
	order []string
	// lines is the output for the log when go test runs with no -v.
	lines []line
	size  int
}

// programEnd is what a test program wrote after its tests.
type programEnd struct {
	// complete tells that the program wrote PASS or FAIL: all of its tests
	// ended.
	complete bool
	// panic has the lines of a panic outside of the tests.
	panic []string
}

// collector reads the events of go test.
type collector struct {
	out     io.Writer
	results io.Writer
	verbose bool

	// running has the top-level tests that run, for each package.
	running map[string]map[string]*topRun
	// builds has the output of each build that failed.
	builds map[string][]string
	// ends has the end of each test program.
	ends map[string]*programEnd
	// failed has the failed tests and packages.
	failed []result
	// packages has the outcome of each package, and tests has the outcome of
	// each top-level test, as "PACKAGE TEST".
	packages map[string]string
	tests    map[string]string
	count    map[string]int
	writeErr error
}

// read reads the events in r until its end.
func (c *collector) read(r io.Reader) error {
	c.running = map[string]map[string]*topRun{}
	c.builds = map[string][]string{}
	c.ends = map[string]*programEnd{}
	c.packages = map[string]string{}
	c.tests = map[string]string{}
	c.count = map[string]int{}
	br := bufio.NewReader(r)
	for {
		b, err := br.ReadBytes('\n')
		if len(bytes.TrimSpace(b)) > 0 {
			var e event
			if b[0] != '{' || json.Unmarshal(b, &e) != nil || e.Action == "" {
				// Not an event: a line of a program that writes to the
				// standard output of go test itself.
				_, _ = c.out.Write(b)
			} else {
				c.event(e)
			}
		}
		if errors.Is(err, io.EOF) {
			return c.writeErr
		}
		if err != nil {
			return err
		}
	}
}

// event handles one event.
func (c *collector) event(e event) {
	switch {
	case e.Action == "build-output":
		_, _ = io.WriteString(c.out, e.Output)
		if !strings.HasPrefix(e.Output, "# ") {
			c.builds[e.ImportPath] = append(c.builds[e.ImportPath], e.Output)
		}
	case e.Package == "":
		// build-fail and other events with no package.
	case e.Test == "":
		c.packageEvent(e)
	default:
		c.testEvent(e)
	}
}

// packageEvent handles an event of a package with no test.
func (c *collector) packageEvent(e event) {
	switch e.Action {
	case "output":
		c.end(e.Package).output(e.Output)
		// go test shows these lines of a package that passed only with -v.
		if c.verbose || e.Output != "PASS\n" && !strings.HasPrefix(e.Output, "coverage: ") {
			_, _ = io.WriteString(c.out, e.Output)
		}
	case pass, fail, skip:
		c.endPackage(e)
	}
}

// end returns the end of the test program of a package.
func (c *collector) end(pkg string) *programEnd {
	p := c.ends[pkg]
	if p == nil {
		p = &programEnd{}
		c.ends[pkg] = p
	}
	return p
}

// output handles a line of output that belongs to no test.
func (p *programEnd) output(l string) {
	switch {
	case l == "PASS\n" || l == "FAIL\n":
		p.complete = true
	case isPanic(l) || len(p.panic) > 0 && !strings.HasPrefix(l, "FAIL\t"):
		p.panic = append(p.panic, cleanLine(l))
	}
}

// isPanic tells if a line of output is the start of a panic.
func isPanic(l string) bool {
	return strings.HasPrefix(l, "panic: ") || strings.HasPrefix(l, "fatal error: ")
}

// endPackage records the end of a package. A test that still runs at that
// time did not end: the program panicked, stopped or reached its time limit.
// A program that stopped also makes a failure of its package when no test
// shows it. Else a list of known failures could hide the tests that did not
// run. go test does not tell the exit code of the program: an exit after the
// tests with no output looks the same as a failed test.
func (c *collector) endPackage(e event) {
	var left []string
	for name := range c.running[e.Package] {
		left = append(left, name)
	}
	slices.Sort(left)
	for _, name := range left {
		c.endTest(e.Package, name, "", 0)
	}
	delete(c.running, e.Package)
	if len(left) > 0 {
		e.Action = fail
	}
	c.packages[e.Package] = e.Action
	if e.Action != fail {
		return
	}
	end := c.end(e.Package)
	failed, stopped := false, false
	for i := range c.failed {
		r := &c.failed[i]
		if r.Package != e.Package {
			continue
		}
		// A test can also write the panic of another program. Then its own
		// program goes on to the end.
		r.stopped = r.stopped || r.panicked && !end.complete
		failed, stopped = true, stopped || r.stopped
	}
	if stopped || failed && end.complete && len(end.panic) == 0 {
		return
	}
	r := result{Package: e.Package, Outcome: fail, Seconds: e.Elapsed}
	if len(end.panic) > 0 {
		r.Errors = cutLines(append([]string{"the test program ended with a panic outside of its tests"}, end.panic...))
	} else if failed {
		r.Errors = []string{"the test program ended before all of its tests ran; see the log"}
	} else if out, ok := c.builds[e.FailedBuild]; ok && e.FailedBuild != "" {
		r.Errors = append(r.Errors, "the build failed")
		for _, l := range out {
			r.Errors = append(r.Errors, cleanLine(l))
		}
		r.Errors = cutLines(r.Errors)
	} else {
		r.Errors = []string{"no test failed, but the test program ended with an error; see the log"}
	}
	c.failed = append(c.failed, r)
}

// testEvent handles an event of a test.
func (c *collector) testEvent(e event) {
	top, _, sub := strings.Cut(e.Test, "/")
	tops := c.running[e.Package]
	if tops == nil {
		tops = map[string]*topRun{}
		c.running[e.Package] = tops
	}
	tr := tops[top]
	if tr == nil {
		tr = &topRun{tests: map[string]*testRun{}}
		tops[top] = tr
	}
	t := tr.tests[e.Test]
	if t == nil {
		t = &testRun{}
		tr.tests[e.Test] = t
		tr.order = append(tr.order, e.Test)
	}
	switch e.Action {
	case "output":
		c.testOutput(tr, t, e)
	case pass, fail, skip:
		t.outcome = e.Action
		if !sub {
			c.endTest(e.Package, top, e.Action, e.Elapsed)
		}
	}
}

// testOutput handles a line of output of a test.
func (c *collector) testOutput(tr *topRun, t *testRun, e event) {
	t.panicked = t.panicked || isPanic(e.Output)
	if isError(t, e) {
		if len(t.errors) < maxErrorLines {
			// go test indents the lines of a test by four spaces.
			t.errors = append(t.errors, cleanLine(strings.TrimPrefix(e.Output, "    ")))
		} else {
			t.more = true
		}
	}
	if c.verbose {
		_, _ = io.WriteString(c.out, e.Output)
		return
	}
	if strings.HasPrefix(e.Output, "=== ") {
		return
	}
	if tr.size += len(e.Output); tr.size <= maxTestOutput {
		tr.lines = append(tr.lines, line{e.Test, e.Output})
	}
}

// isError tells if the output of e is a part of an error of the test t: a
// line of t.Error or t.Fatal, or the start of a panic.
func isError(t *testRun, e event) bool {
	if strings.HasPrefix(e.OutputType, "error") {
		return true
	}
	if e.OutputType != "" {
		return false
	}
	if isPanic(e.Output) || strings.HasPrefix(e.Output, "WARNING: DATA RACE") {
		return true
	}
	// The names of the tests that run at the time limit of the program.
	n := len(t.errors)
	return n > 0 && (e.Output == "\trunning tests:\n" || strings.HasPrefix(e.Output, "\t\tTest"))
}

// endTest records the end of the top-level test name. An empty outcome
// means that the test did not end.
func (c *collector) endTest(pkg, name, outcome string, seconds float64) {
	tr := c.running[pkg][name]
	if tr != nil {
		delete(c.running[pkg], name)
	}
	ended := outcome != ""
	if !ended {
		outcome = fail
	}
	c.count[outcome]++
	r := result{Package: pkg, Test: name, Outcome: outcome, Seconds: seconds}
	c.tests[r.name()] = outcome
	if outcome == fail && tr != nil {
		for _, l := range tr.lines {
			if o := tr.tests[l.test].outcome; o != pass && o != skip {
				_, _ = io.WriteString(c.out, l.text)
			}
		}
		if tr.size > maxTestOutput {
			fmt.Fprintf(c.out, "(testrun: %s wrote more output, which is not here)\n", name)
		}
		fails := tr.failures(pkg, seconds, ended)
		c.failed = append(c.failed, fails...)
		for _, f := range fails {
			for _, l := range f.Errors {
				if f.Test != name {
					l = f.Test + ": " + l
				}
				r.Errors = append(r.Errors, l)
			}
		}
		r.Errors = cutLines(r.Errors)
	}
	b, err := json.Marshal(r)
	if err == nil {
		_, err = c.results.Write(append(b, '\n'))
	}
	if err != nil && c.writeErr == nil {
		c.writeErr = fmt.Errorf("write the results: %w", err)
	}
}

// failures returns the failed tests of a top-level test: each test that has
// an error of its own, and each test that failed or did not end with no
// failed subtest.
func (tr *topRun) failures(pkg string, seconds float64, ended bool) []result {
	bad := func(name string) bool {
		o := tr.tests[name].outcome
		return o != pass && o != skip
	}
	var out []result
	for _, name := range tr.order {
		t := tr.tests[name]
		if !bad(name) {
			continue
		}
		child := slices.ContainsFunc(tr.order, func(s string) bool {
			return strings.HasPrefix(s, name+"/") && bad(s)
		})
		if child && len(t.errors) == 0 {
			continue
		}
		r := result{Package: pkg, Test: name, Outcome: fail, Errors: t.errors, panicked: t.panicked}
		if !strings.Contains(name, "/") {
			r.Seconds = seconds
		}
		if t.more {
			r.Errors = append(slices.Clip(r.Errors), "(more lines are in the log)")
		}
		if t.outcome == "" && !ended {
			r.stopped = true
			r.Errors = append([]string{"the test did not end"}, r.Errors...)
		}
		out = append(out, r)
	}
	return out
}

// cleanLine returns a line of output with no control characters and no new
// line at its end. It cuts a long line.
func cleanLine(s string) string {
	s = strings.TrimRight(s, "\r\n")
	s = strings.ReplaceAll(s, "\t", "    ")
	return termtext.OneLine(s, maxLineLength)
}

// cutLines returns the first lines of a list.
func cutLines(l []string) []string {
	if len(l) <= maxErrorLines {
		return l
	}
	return append(slices.Clip(l[:maxErrorLines]), "(more lines are in the log)")
}

// summary is the end of the output of run.
type summary struct {
	// failed fails the run. known has the failures with a known reason, and
	// reasons has the reason of each such test.
	failed, known []result
	reasons       map[string]string
	// good has the tests with a known reason that did not fail.
	good     []string
	packages int
	count    map[string]int
	time     time.Duration
}

// topName returns the package and the top-level test of a result.
func (r result) topName() string {
	r.Test, _, _ = strings.Cut(r.Test, "/")
	return r.name()
}

// summary returns the summary after the end of go test.
func (c *collector) summary(known map[string]string, d time.Duration) summary {
	// go test stopped with tests that still run.
	for pkg := range c.running {
		if len(c.running[pkg]) > 0 {
			c.endPackage(event{Package: pkg, Action: fail})
		}
	}
	s := summary{reasons: known, count: c.count, time: d.Round(time.Second)}
	for _, r := range c.failed {
		// A test that stopped its program also stopped the other tests of
		// its package, so it always fails the run.
		if known[r.topName()] != "" && !r.stopped {
			s.known = append(s.known, r)
		} else {
			s.failed = append(s.failed, r)
		}
	}
	for test := range known {
		if o, ok := c.tests[test]; ok && o != fail {
			s.good = append(s.good, test)
		}
	}
	slices.Sort(s.good)
	for _, outcome := range c.packages {
		// A package with no test files has the outcome skip.
		if outcome != skip {
			s.packages++
		}
	}
	return s
}

// counts returns the numbers of the summary in one line.
func (s summary) counts() string {
	return fmt.Sprintf("%s: %d passed, %d failed, %d skipped, in %v",
		plural(s.packages, "package"), s.count[pass], s.count[fail], s.count[skip], s.time)
}

// write writes the summary to the log.
func (s summary) write(o runOptions, out io.Writer) {
	fmt.Fprintf(out, "\n=== %s: %s\n", o.title, s.counts())
	if len(s.known) > 0 {
		fmt.Fprintf(out, "=== Known failures, which do not fail the run (%s):\n", o.known)
		last := ""
		for _, r := range s.known {
			if name := r.topName(); name != last {
				fmt.Fprintf(out, "    %s (%s)\n", name, s.reasons[name])
				last = name
			}
		}
	}
	if len(s.good) > 0 {
		text := fmt.Sprintf("these tests of %s did not fail; remove them from the file when they never fail: %s", o.known, strings.Join(s.good, ", "))
		if o.annotate {
			fmt.Fprintf(out, "::notice::%s\n", escapeData(text))
		} else {
			fmt.Fprintf(out, "=== Note: %s\n", text)
		}
	}
	writeFailures(out, s.failed)
	if o.annotate {
		for i, r := range s.failed {
			if i == maxAnnotations {
				break
			}
			fmt.Fprintln(out, annotation(r))
		}
	}
}

// writeFailures writes the failed tests to the log.
func writeFailures(out io.Writer, failed []result) {
	if len(failed) == 0 {
		return
	}
	fmt.Fprintf(out, "=== Failed (%d):\n", len(failed))
	for _, r := range failed {
		fmt.Fprintf(out, "FAIL %s (%s)\n", r.name(), seconds(r.Seconds))
		for _, l := range r.Errors {
			fmt.Fprintf(out, "     %s\n", l)
		}
	}
}

// markdown returns the summary for the page of the job.
func (s summary) markdown(title string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "### %s\n\n%s\n", title, s.counts())
	if len(s.known) > 0 {
		fmt.Fprintf(&b, "\n%s failed for a known reason, which does not fail the run.\n", plural(len(s.known), "test"))
	}
	if len(s.good) > 0 {
		fmt.Fprintf(&b, "\nThese tests are in the list of the known failures, but they did not fail: `%s`\n", strings.Join(s.good, "`, `"))
	}
	b.WriteString(failuresMarkdown(s.failed))
	return b.String()
}

// failuresMarkdown returns the failed tests for the page of the job.
func failuresMarkdown(failed []result) string {
	var b strings.Builder
	for i, r := range failed {
		if i == maxPageErrors {
			fmt.Fprintf(&b, "\nThe log has %d more failed tests.\n", len(failed)-i)
			break
		}
		fmt.Fprintf(&b, "\n**FAIL** `%s`\n", r.name())
		if len(r.Errors) > 0 {
			b.WriteString("\n" + codeBlock(strings.Join(r.Errors, "\n")))
		}
	}
	return b.String()
}

// seconds formats a time of go test.
func seconds(s float64) string { return strconv.FormatFloat(s, 'f', 2, 64) + "s" }

// annotation returns a failed test as an error annotation of GitHub, with
// the file and the line of its first error when the error names them.
func annotation(r result) string {
	msg, props := "failed", "title="+escapeProperty(r.name())
	if len(r.Errors) > 0 {
		msg = strings.TrimSpace(r.Errors[0])
	}
	for _, l := range r.Errors {
		file, rest, ok := strings.Cut(strings.TrimSpace(l), ":")
		if !ok || !strings.HasSuffix(file, ".go") || strings.ContainsAny(file, " \t") {
			continue
		}
		num, text, _ := strings.Cut(rest, ":")
		if !isNumber(num) {
			continue
		}
		// The compiler also gives the column.
		if col, more, ok := strings.Cut(text, ":"); ok && isNumber(col) {
			text = more
		}
		msg = strings.TrimSpace(text)
		// A test gives the name of the file only, and a build the path in
		// the module.
		if !strings.Contains(file, "/") {
			file = shortPackage(r.Package) + "/" + file
		}
		props = "file=" + escapeProperty(file) + ",line=" + num + "," + props
		break
	}
	return "::error " + props + "::" + escapeData(msg)
}

// isNumber tells if s is a decimal number.
func isNumber(s string) bool {
	_, err := strconv.ParseUint(s, 10, 32)
	return err == nil
}

// escapeData escapes the message of a workflow command of GitHub.
func escapeData(s string) string {
	return strings.NewReplacer("%", "%25", "\r", "%0D", "\n", "%0A").Replace(s)
}

// escapeProperty escapes a property of a workflow command of GitHub.
func escapeProperty(s string) string {
	return strings.NewReplacer("%", "%25", "\r", "%0D", "\n", "%0A", ":", "%3A", ",", "%2C").Replace(s)
}
