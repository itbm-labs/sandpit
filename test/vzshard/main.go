// Vzshard runs the end-to-end tests of the vz backend in small groups on
// many Macs. The workflows e2e-vz.yml and e2e-vz-round.yml use it.
//
// The Intel Macs of GitHub are virtual machines, so the VMs of Sandpit run
// in a VM there. Such a Mac stops after some VM starts: the job then ends
// with no result and no log. A small program that uses only
// Virtualization.framework stops the Mac in the same way, after 22 to 35
// starts, so Sandpit cannot prevent this. For this reason, one Mac runs only
// a few tests, and the tests that got no result run again in the next round
// on another Mac. A test that failed does not run again.
//
// Usage:
//
//	vzshard plan -tests FILE -results DIR -vms N
//	vzshard run -bin FILE [-dir DIR] [-vms N] -out DIR TEST...
//	vzshard report -tests FILE -results DIR [-summary FILE]
//
// plan writes the line shards=JSON for GITHUB_OUTPUT: a list of strings, and
// each string has the names of the tests of one Mac. run runs each test in
// its own process and writes DIR/results.jsonl. report writes a summary, and
// it fails when a test failed or when too many tests have no result.
//
// The file vms.txt has the number of VMs that a test starts. plan uses it to
// give each Mac about the same number of VMs, and report tells which numbers
// are wrong.
package main

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/itbm-labs/sandpit/internal/realpath"
)

// The outcomes of a test.
const (
	pass = "pass"
	fail = "fail"
	skip = "skip"
)

// resultFile is the name of the file that run writes: one JSON object for
// each test and line.
const resultFile = "results.jsonl"

// maxOutput is the largest part of the end of the output of a failed test
// that its result keeps. The end often has only lines of the daemon log, so
// the result also keeps at most maxErrorLines lines that the test itself
// wrote. The log of the job has the complete output.
const (
	maxOutput     = 16 << 10
	maxErrorLines = 40
)

// vmsFile has a line with the name and the number of VMs of each known test.
//
//go:embed vms.txt
var vmsFile string

// unknownVMs is the number of VMs of a test that vms.txt does not have.
const unknownVMs = 3

// maxMissing is the part of the tests, in percent, that can have no result
// in a good report.
const maxMissing = 10

// result is the result of one test.
type result struct {
	Test    string `json:"test"`
	Outcome string `json:"outcome"`
	// Attempt is the number of the attempt of the workflow run.
	Attempt int `json:"attempt"`
	Seconds int `json:"seconds"`
	// VMs is the number of VMs that ran during the test.
	VMs int `json:"vms"`
	// Output is the error lines and the end of the output of a failed test.
	Output string `json:"output,omitempty"`
}

func main() {
	if err := run(os.Args[1:], os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, "vzshard:", err)
		os.Exit(1)
	}
}

func run(args []string, out io.Writer) error {
	if len(args) == 0 {
		return errors.New("usage: vzshard plan|run|report [options]")
	}
	f := flag.NewFlagSet("vzshard "+args[0], flag.ContinueOnError)
	tests := f.String("tests", "", "the `FILE` with the names of all tests, one on each line")
	results := f.String("results", "", "the `DIR` with the result files of the earlier rounds")
	switch args[0] {
	case "plan":
		vms := f.Int("vms", 0, "the largest number of VMs of the tests of one Mac; 0 gives one group with all tests")
		if err := f.Parse(args[1:]); err != nil {
			return err
		}
		return planCmd(*tests, *results, *vms, out)
	case "run":
		bin := f.String("bin", "", "the test program")
		dir := f.String("dir", ".", "the folder in which the tests run")
		vms := f.Int("vms", 0, "start no more tests after `N` VMs; 0 is no limit")
		outDir := f.String("out", "", "the folder of the result file")
		if err := f.Parse(args[1:]); err != nil {
			return err
		}
		return runCmd(*bin, *dir, *outDir, *vms, strings.Fields(strings.Join(f.Args(), " ")), out)
	case "report":
		summary := f.String("summary", os.Getenv("GITHUB_STEP_SUMMARY"), "the `FILE` that gets the summary in Markdown")
		if err := f.Parse(args[1:]); err != nil {
			return err
		}
		return reportCmd(*tests, *results, *summary, out)
	}
	return fmt.Errorf("unknown command %q", args[0])
}

// planCmd writes the groups of the tests that have no result.
func planCmd(tests, results string, vms int, out io.Writer) error {
	all, err := readTests(tests)
	if err != nil {
		return err
	}
	done, err := readResults(results)
	if err != nil {
		return err
	}
	known, err := readVMs(vmsFile)
	if err != nil {
		return err
	}
	groups := split(missing(all, done), known, vms)
	b, err := json.Marshal(groups)
	if err != nil {
		return err
	}
	_, err = fmt.Fprintf(out, "shards=%s\n", b)
	return err
}

// split divides tests into groups that start at most vms VMs each. A test
// that starts more VMs gets a group of its own. A test with no VM counts as
// half a VM, because it needs time too.
func split(tests []string, known map[string]int, vms int) []string {
	groups := []string{}
	if len(tests) == 0 {
		return groups
	}
	if vms <= 0 {
		return append(groups, strings.Join(tests, " "))
	}
	// The cost is the number of VMs times two.
	cost := func(t string) int {
		n, ok := known[t]
		if !ok {
			n = unknownVMs
		}
		return max(1, 2*n)
	}
	// The large tests come first, and each test goes to the first group with
	// enough room.
	sorted := slices.Clone(tests)
	slices.SortStableFunc(sorted, func(a, b string) int { return cmp.Compare(cost(b), cost(a)) })
	var sums []int
	for _, t := range sorted {
		i := slices.IndexFunc(sums, func(sum int) bool { return sum+cost(t) <= 2*vms })
		if i < 0 {
			sums = append(sums, cost(t))
			groups = append(groups, t)
			continue
		}
		sums[i] += cost(t)
		groups[i] += " " + t
	}
	return groups
}

// readVMs reads the lines of vms.txt. A line that starts with # is a
// comment.
func readVMs(text string) (map[string]int, error) {
	known := map[string]int{}
	for l := range strings.Lines(text) {
		l = strings.TrimSpace(l)
		if l == "" || strings.HasPrefix(l, "#") {
			continue
		}
		name, num, _ := strings.Cut(l, " ")
		n, err := strconv.Atoi(num)
		if err != nil || n < 0 || !testName.MatchString(name) {
			return nil, fmt.Errorf("vms.txt: %q is not the name of a test and its number of VMs", l)
		}
		if _, ok := known[name]; ok {
			return nil, fmt.Errorf("vms.txt: %s has two lines", name)
		}
		known[name] = n
	}
	return known, nil
}

// wrongVMs returns the lines that vms.txt needs for the tests that passed
// with another number of VMs, and for the tests that it does not have.
func wrongVMs(all []string, done map[string]result, known map[string]int) []string {
	var lines []string
	for _, t := range all {
		r, ok := done[t]
		if !ok || r.Outcome != pass {
			continue
		}
		if n, ok := known[t]; !ok || n != r.VMs {
			lines = append(lines, fmt.Sprintf("%s %d", t, r.VMs))
		}
	}
	return lines
}

// missing returns the tests that have no result, in the order of all.
func missing(all []string, done map[string]result) []string {
	var m []string
	for _, t := range all {
		if _, ok := done[t]; !ok {
			m = append(m, t)
		}
	}
	return m
}

// testName is the form of the name of a test. The names go into a regular
// expression and into a list with spaces.
var testName = regexp.MustCompile(`^Test[A-Za-z0-9_]*$`)

// readTests reads the names of the tests in the file name.
func readTests(name string) ([]string, error) {
	b, err := os.ReadFile(name)
	if err != nil {
		return nil, err
	}
	var tests []string
	for _, t := range strings.Fields(string(b)) {
		if !testName.MatchString(t) {
			return nil, fmt.Errorf("%s: %q is not the name of a test", name, t)
		}
		if !slices.Contains(tests, t) {
			tests = append(tests, t)
		}
	}
	return tests, nil
}

// readResults reads all result files in dir. When the workflow ran again,
// only the results of the last attempt count. A test that has more than one
// result keeps the first failure.
func readResults(dir string) (map[string]result, error) {
	var all []result
	last := 0
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			// The first round has no result folder.
			if p == dir && errors.Is(err, fs.ErrNotExist) {
				return nil
			}
			return err
		}
		if d.Name() != resultFile {
			return nil
		}
		b, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		for line := range bytes.Lines(b) {
			var r result
			// A Mac that stopped can leave a line that is not complete.
			if json.Unmarshal(line, &r) != nil || !testName.MatchString(r.Test) {
				continue
			}
			if r.Outcome != pass && r.Outcome != fail && r.Outcome != skip {
				continue
			}
			all = append(all, r)
			last = max(last, r.Attempt)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	done := map[string]result{}
	for _, r := range all {
		if r.Attempt != last {
			continue
		}
		if old, ok := done[r.Test]; ok && (old.Outcome == fail || r.Outcome != fail) {
			continue
		}
		done[r.Test] = r
	}
	return done, nil
}

// runCmd runs the tests one after the other and adds each result to the
// result file. It returns no error for a failed test: the report does.
func runCmd(bin, dir, outDir string, limit int, tests []string, out io.Writer) error {
	if bin == "" || outDir == "" || len(tests) == 0 {
		return errors.New("run needs -bin, -out and the names of the tests")
	}
	for _, t := range tests {
		if !testName.MatchString(t) {
			return fmt.Errorf("%q is not the name of a test", t)
		}
	}
	if err := os.MkdirAll(outDir, 0o755); err != nil {
		return err
	}
	f, err := os.OpenFile(filepath.Join(outDir, resultFile), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	defer f.Close()
	attempt, _ := strconv.Atoi(os.Getenv("GITHUB_RUN_ATTEMPT"))
	total := 0
	for i, t := range tests {
		if limit > 0 && total >= limit {
			fmt.Fprintf(out, "%d VMs ran on this Mac. The other %d tests run in the next round.\n", total, len(tests)-i)
			break
		}
		r := runTest(bin, dir, t, out)
		r.Attempt = attempt
		total += r.VMs
		fmt.Fprintf(out, "%s %s: %d s, %d VMs\n", strings.ToUpper(r.Outcome), t, r.Seconds, r.VMs)
		b, err := json.Marshal(r)
		if err != nil {
			return err
		}
		if _, err := f.Write(append(b, '\n')); err != nil {
			return err
		}
		if err := f.Sync(); err != nil {
			return err
		}
	}
	return f.Close()
}

// runTest runs one test in its own process.
func runTest(bin, dir, test string, out io.Writer) result {
	const limit = 15 * time.Minute
	// The test program ends itself at its own limit and prints the stacks.
	// The context is for a program that hangs.
	ctx, cancel := context.WithTimeout(context.Background(), limit+time.Minute)
	defer cancel()
	count := countVMs(ctx)
	var buf bytes.Buffer
	cmd := exec.CommandContext(ctx, bin, "-test.v", "-test.count=1", "-test.timeout="+limit.String(), "-test.run=^"+test+"$")
	cmd.Dir = dir
	cmd.Stdout, cmd.Stderr = &buf, &buf
	cmd.WaitDelay = 10 * time.Second
	start := time.Now()
	err := cmd.Run()
	r := result{Test: test, Outcome: outcome(test, buf.String(), err), Seconds: int(time.Since(start).Seconds()), VMs: count()}
	fmt.Fprintf(out, "::group::%s\n", test)
	_, _ = out.Write(buf.Bytes())
	if err != nil {
		fmt.Fprintf(out, "%v\n", err)
	}
	fmt.Fprintln(out, "::endgroup::")
	if r.Outcome == fail {
		r.Output = errorLines(buf.String(), maxErrorLines) + tail(buf.String(), maxOutput)
		if err != nil {
			r.Output += "\n" + err.Error()
		}
	}
	stopPrograms()
	return r
}

// outcome reads the result of test in the output of the test program. A
// test with no result line failed: the program ended too early.
func outcome(test, output string, err error) string {
	switch {
	case strings.Contains(output, "\n--- PASS: "+test+" ") && err == nil:
		return pass
	case strings.Contains(output, "\n--- SKIP: "+test+" ") && err == nil:
		return skip
	}
	return fail
}

// testLine finds a line that a test wrote with t.Error, t.Fatal or t.Log.
var testLine = regexp.MustCompile(`^\s*\w+_test\.go:\d+: `)

// errorLines returns the first n lines of s that a test wrote itself. It
// cuts each line at 1,000 bytes.
func errorLines(s string, n int) string {
	var b strings.Builder
	for l := range strings.Lines(s) {
		if n == 0 {
			break
		}
		if testLine.MatchString(l) {
			l = strings.TrimRight(l, "\r\n")
			b.WriteString(l[:min(len(l), 1000)] + "\n")
			n--
		}
	}
	return b.String()
}

// tail returns the end of s: at most n bytes, from the start of a line.
func tail(s string, n int) string {
	if len(s) <= n {
		return s
	}
	s = s[len(s)-n:]
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		s = s[i+1:]
	}
	return "...\n" + s
}

// countVMs counts the VMs that start from now on. Each VM of
// Virtualization.framework has its own process. The function that it
// returns ends the count and gives the number of VMs.
func countVMs(ctx context.Context) func() int {
	ctx, cancel := context.WithCancel(ctx)
	n := make(chan int, 1)
	go func() {
		seen := map[string]bool{}
		for {
			b, _ := exec.CommandContext(ctx, "pgrep", "-f", "com.apple.Virtualization.VirtualMachine").Output()
			for pid := range strings.FieldsSeq(string(b)) {
				seen[pid] = true
			}
			select {
			case <-ctx.Done():
				n <- len(seen)
				return
			case <-time.After(500 * time.Millisecond):
			}
		}
	}()
	return func() int {
		cancel()
		return <-n
	}
}

// stopPrograms stops the Sandpit programs that a test left. The helper of a
// sandbox keeps running when its daemon stops, and its VM costs one of the
// VMs that a Mac survives.
func stopPrograms() {
	dir := os.Getenv("SANDPIT_E2E_BIN")
	if dir == "" {
		return
	}
	dirs := []string{dir}
	if real, err := realpath.Eval(dir); err == nil && real != dir {
		dirs = append(dirs, real)
	}
	for _, d := range dirs {
		_ = exec.Command("pkill", "-9", "-f", "--", "^"+regexp.QuoteMeta(d)+"/").Run()
	}
}

// reportCmd writes the summary of all results.
func reportCmd(tests, results, summary string, out io.Writer) error {
	all, err := readTests(tests)
	if err != nil {
		return err
	}
	if len(all) == 0 {
		return errors.New("the list of the tests is empty")
	}
	done, err := readResults(results)
	if err != nil {
		return err
	}
	md, repErr := report(all, done, out)
	if summary != "" {
		f, err := os.OpenFile(summary, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
		if err != nil {
			return err
		}
		w := bufio.NewWriter(f)
		_, _ = w.WriteString(md)
		if err := errors.Join(w.Flush(), f.Close()); err != nil {
			return err
		}
	}
	return repErr
}

// report writes the output of the failed tests to out. It returns the
// summary in Markdown, and an error when the result is not good.
func report(all []string, done map[string]result, out io.Writer) (string, error) {
	count := map[string]int{}
	vms := 0
	var failed []string
	for _, t := range all {
		r, ok := done[t]
		if !ok {
			continue
		}
		count[r.Outcome]++
		vms += r.VMs
		if r.Outcome == fail {
			failed = append(failed, t)
			fmt.Fprintf(out, "::group::FAIL %s\n%s\n::endgroup::\n", t, r.Output)
		}
	}
	lost := missing(all, done)
	var md strings.Builder
	fmt.Fprintf(&md, "### End-to-end tests of the vz backend\n\n")
	fmt.Fprintf(&md, "| Passed | Failed | Skipped | No result | VMs |\n| --- | --- | --- | --- | --- |\n| %d | %d | %d | %d | %d |\n",
		count[pass], count[fail], count[skip], len(lost), vms)
	fmt.Fprintf(out, "%d passed, %d failed, %d skipped, %d with no result, of %d tests. %d VMs ran.\n",
		count[pass], count[fail], count[skip], len(lost), len(all), vms)
	if len(failed) > 0 {
		fmt.Fprintf(&md, "\nFailed: `%s`\n", strings.Join(failed, "`, `"))
		fmt.Fprintf(out, "::error::failed: %s\n", strings.Join(failed, ", "))
	}
	if len(lost) > 0 {
		fmt.Fprintf(&md, "\nNo result, because each Mac that ran them stopped: `%s`\n", strings.Join(lost, "`, `"))
		fmt.Fprintf(out, "::warning::no result, because each Mac that ran them stopped: %s\n", strings.Join(lost, ", "))
	}
	if known, err := readVMs(vmsFile); err != nil {
		return md.String(), err
	} else if wrong := wrongVMs(all, done, known); len(wrong) > 0 {
		fmt.Fprintf(out, "::group::New lines for test/vzshard/vms.txt\n%s\n::endgroup::\n", strings.Join(wrong, "\n"))
	}
	switch {
	case len(failed) > 0:
		return md.String(), fmt.Errorf("%d tests failed", len(failed))
	case len(lost)*100 > len(all)*maxMissing:
		return md.String(), fmt.Errorf("%d of %d tests have no result; at most %d %% are permitted", len(lost), len(all), maxMissing)
	}
	return md.String(), nil
}
