package main

import (
	"bytes"
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

// The files that report reads. The CI gives these names to run -results and
// shard -list.
const (
	resultsFile = "results.jsonl"
	listFile    = "tests.txt"
)

// slowest is the number of tests in the list of the slowest tests.
const slowest = 10

// allResults are the results of all parts.
type allResults struct {
	results []result
	// parts has the results of each folder with a result file.
	parts map[string][]result
	// want has the names of the tests that must have a result.
	want []string
	// files is the number of result files.
	files int
}

// readResults reads the result files and the test lists in dir.
func readResults(dir string) (*allResults, error) {
	all := &allResults{parts: map[string][]result{}}
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if p == dir && errors.Is(err, fs.ErrNotExist) {
			return nil // no part gave a file
		}
		if err != nil || d.IsDir() {
			return err
		}
		switch d.Name() {
		case listFile:
			names, err := readTests(p)
			if err != nil {
				return err
			}
			all.want = append(all.want, names...)
		case resultsFile:
			b, err := os.ReadFile(p)
			if err != nil {
				return err
			}
			all.files++
			part := filepath.Base(filepath.Dir(p))
			for line := range bytes.Lines(b) {
				var r result
				// A runner that stopped can leave a line that is not
				// complete. Its test then has no result.
				if json.Unmarshal(line, &r) != nil || !testName.MatchString(r.Test) ||
					!slices.Contains([]string{pass, fail, skip}, r.Outcome) {
					continue
				}
				all.results = append(all.results, r)
				all.parts[part] = append(all.parts[part], r)
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	slices.Sort(all.want)
	all.want = slices.Compact(all.want)
	return all, nil
}

// missing returns the tests of the lists with no result.
func (a *allResults) missing() []string {
	have := map[string]bool{}
	for _, r := range a.results {
		have[r.Test] = true
	}
	return slices.DeleteFunc(slices.Clone(a.want), func(t string) bool { return have[t] })
}

// reportCmd writes the summary of the results of all parts.
func reportCmd(title, dir, page string, out io.Writer) error {
	if dir == "" {
		return errors.New("report needs -results")
	}
	all, err := readResults(dir)
	if err != nil {
		return err
	}
	if all.files == 0 {
		return fmt.Errorf("%s has no result file: the jobs stopped before their tests", dir)
	}
	count := map[string]int{}
	var failed []result
	for _, r := range all.results {
		count[r.Outcome]++
		if r.Outcome == fail {
			failed = append(failed, r)
		}
	}
	slices.SortFunc(failed, func(a, b result) int { return cmp.Compare(a.name(), b.name()) })
	missing := all.missing()

	counts := fmt.Sprintf("%d passed, %d failed, %d skipped", count[pass], count[fail], count[skip])
	fmt.Fprintf(out, "=== %s: %s\n", title, counts)
	md := fmt.Sprintf("### %s\n\n%s\n", title, counts)
	md += "\n| Part | Tests | Time |\n| --- | --- | --- |\n"
	parts := make([]string, 0, len(all.parts))
	for name := range all.parts {
		parts = append(parts, name)
	}
	slices.Sort(parts)
	for _, name := range parts {
		sum := 0.0
		for _, r := range all.parts[name] {
			sum += r.Seconds
		}
		fmt.Fprintf(out, "    %s: %s, %.1f min\n", name, plural(len(all.parts[name]), "test"), sum/60)
		md += fmt.Sprintf("| `%s` | %d | %.1f min |\n", name, len(all.parts[name]), sum/60)
	}
	if len(all.results) > 0 {
		md += slowestMarkdown(all.results)
	}

	if len(missing) > 0 {
		text := fmt.Sprintf("%s with no result, because the job of the part stopped: %s", plural(len(missing), "test"), strings.Join(missing, ", "))
		fmt.Fprintf(out, "=== %s\n", text)
		md += "\n" + text + "\n"
	}
	writeFailures(out, failed)
	md += failuresMarkdown(failed)
	if err := addToPage(page, md); err != nil {
		return err
	}
	if len(failed) > 0 || len(missing) > 0 {
		return errFailed
	}
	return nil
}

// slowestMarkdown returns the slowest tests as a closed part of the page.
func slowestMarkdown(results []result) string {
	s := slices.Clone(results)
	slices.SortFunc(s, func(a, b result) int {
		return cmp.Or(cmp.Compare(b.Seconds, a.Seconds), cmp.Compare(a.Test, b.Test))
	})
	var b strings.Builder
	b.WriteString("\n<details><summary>Slowest tests</summary>\n\n| Test | Time |\n| --- | --- |\n")
	for _, r := range s[:min(slowest, len(s))] {
		fmt.Fprintf(&b, "| `%s` | %.0f s |\n", r.Test, r.Seconds)
	}
	b.WriteString("\n</details>\n")
	return b.String()
}
