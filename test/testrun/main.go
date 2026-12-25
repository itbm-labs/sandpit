// Testrun runs the Go tests in the CI (.github/workflows/ci.yml). It gives
// "go test" the parts that the CI needs: a list of the failed tests at the
// end of the log and on the page of the job, shards of the end-to-end tests,
// and one report of all shards. It never runs a failed test again.
//
// Usage:
//
//	testrun run [-title TEXT] [-results FILE] [-known FILE] [--] GO_TEST_ARGS...
//	testrun shard -tests FILE [-skip PATTERN] [-times FILE -column NAME] [-list FILE] N/M
//	testrun report [-title TEXT] -results DIR
//	testrun times -times FILE -column NAME -results DIR
//	testrun cover FILE
//
// run runs "go test -json GO_TEST_ARGS" and writes the usual output of go
// test. With -v in the arguments, that is all output. Without -v, it is the
// output of the failed tests. At the end, it writes the failed tests with
// their first error lines. The file of -results gets one JSON object for each
// top-level test. The file of -known names packages that fail for a known
// reason: run shows their failures, but they do not fail the run.
//
// shard writes a -run pattern with the tests of part N of M. The file of
// -tests is the output of "go test -list .". Each part gets nearly the same
// time, from the column NAME of the times file. The file of -list gets the
// names of the tests of all parts, for report.
//
// report reads all result files and test lists in DIR. It fails when a test
// failed, and when a test of a list has no result.
//
// times writes the times of the results in DIR to a column of the times file.
//
// cover writes the coverage of each package from a coverage profile.
//
// In a GitHub job, run, report and cover also write their summary to the page
// of the job (GITHUB_STEP_SUMMARY). The variable GO is the go command.
package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"
)

// errFailed says that the tests failed. The output already tells why.
var errFailed = errors.New("tests failed")

func main() {
	err := run(os.Args[1:], os.Stdout)
	switch {
	case err == nil:
	case errors.Is(err, flag.ErrHelp):
		os.Exit(2)
	case errors.Is(err, errFailed):
		os.Exit(1)
	default:
		fmt.Fprintln(os.Stderr, "testrun:", err)
		os.Exit(1)
	}
}

func run(args []string, out io.Writer) error {
	if len(args) == 0 {
		return errors.New("usage: testrun run|shard|report|times|cover [options]")
	}
	f := flag.NewFlagSet("testrun "+args[0], flag.ContinueOnError)
	page := f.String("summary", os.Getenv("GITHUB_STEP_SUMMARY"), "the `FILE` that gets the summary in Markdown")
	switch args[0] {
	case "run":
		var o runOptions
		f.StringVar(&o.title, "title", "Tests", "the title of the summary")
		f.StringVar(&o.results, "results", "", "the `FILE` that gets the result of each top-level test")
		f.StringVar(&o.known, "known", "", "a `FILE` with the packages that fail for a known reason")
		if err := f.Parse(args[1:]); err != nil {
			return err
		}
		o.page, o.args = *page, f.Args()
		o.annotate = os.Getenv("GITHUB_ACTIONS") == "true"
		return runCmd(o, out)
	case "shard":
		tests := f.String("tests", "", "the `FILE` with the output of go test -list")
		skip := f.String("skip", "", "leave out the tests that match this `PATTERN`")
		times := f.String("times", "", "the `FILE` with the times of the tests")
		column := f.String("column", "", "the column of the times file")
		list := f.String("list", "", "the `FILE` that gets the names of the tests of all parts")
		if err := f.Parse(args[1:]); err != nil {
			return err
		}
		if f.NArg() != 1 {
			return errors.New("shard needs one part, for example 2/3")
		}
		return shardCmd(*tests, *skip, *times, *column, *list, f.Arg(0), out)
	case "report":
		title := f.String("title", "Tests", "the title of the summary")
		results := f.String("results", "", "the `DIR` with the result files")
		if err := f.Parse(args[1:]); err != nil {
			return err
		}
		return reportCmd(*title, *results, *page, out)
	case "times":
		times := f.String("times", "", "the `FILE` with the times of the tests")
		column := f.String("column", "", "the column of the times file")
		results := f.String("results", "", "the `DIR` with the result files")
		if err := f.Parse(args[1:]); err != nil {
			return err
		}
		return timesCmd(*times, *column, *results, out)
	case "cover":
		if err := f.Parse(args[1:]); err != nil {
			return err
		}
		if f.NArg() != 1 {
			return errors.New("cover needs one coverage profile")
		}
		return coverCmd(f.Arg(0), *page, out)
	}
	return fmt.Errorf("unknown command %q", args[0])
}

// addToPage adds the Markdown text md to the page of the job. An empty name
// is no page.
func addToPage(name, md string) error {
	if name == "" {
		return nil
	}
	f, err := os.OpenFile(name, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	_, err = f.WriteString(md + "\n")
	return errors.Join(err, f.Close())
}

// codeBlock returns text as a code block of Markdown. The fence is longer
// than each row of backticks in text, so text cannot end the block.
func codeBlock(text string) string {
	longest, n := 0, 0
	for _, r := range text {
		if r == '`' {
			n++
			longest = max(longest, n)
		} else {
			n = 0
		}
	}
	fence := strings.Repeat("`", max(3, longest+1))
	return fence + "text\n" + strings.TrimRight(text, "\n") + "\n" + fence + "\n"
}

// plural returns "1 test" or "3 tests".
func plural(n int, what string) string {
	if n == 1 {
		return "1 " + what
	}
	return fmt.Sprintf("%d %ss", n, what)
}
