package main

import (
	"cmp"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// testName is the form of the name of a test in the output of go test
// -list. A benchmark has no result in a run of the tests.
var testName = regexp.MustCompile(`^(Test|Fuzz|Example)[A-Za-z0-9_]*$`)

// shardCmd writes the -run pattern of the part part, for example 2/3.
func shardCmd(tests, skip, times, column, list, part string, out io.Writer) error {
	n, m, err := parsePart(part)
	if err != nil {
		return err
	}
	names, err := readTests(tests)
	if err != nil {
		return err
	}
	if skip != "" {
		re, err := regexp.Compile(skip)
		if err != nil {
			return fmt.Errorf("-skip: %w", err)
		}
		names = slices.DeleteFunc(names, re.MatchString)
	}
	if len(names) < m {
		return fmt.Errorf("%s has %s for %d parts", tests, plural(len(names), "test"), m)
	}
	var known map[string]float64
	if times != "" {
		t, err := readTimes(times)
		if err != nil {
			return err
		}
		if known, err = t.column(column); err != nil {
			return err
		}
	}
	if list != "" {
		if err := os.MkdirAll(filepath.Dir(list), 0o755); err != nil {
			return err
		}
		if err := os.WriteFile(list, []byte(strings.Join(names, "\n")+"\n"), 0o644); err != nil {
			return err
		}
	}
	parts, load := split(names, known, m)
	fmt.Fprintf(os.Stderr, "part %s: %d of %d tests, about %.0f s\n", part, len(parts[n-1]), len(names), load[n-1])
	_, err = fmt.Fprintf(out, "^(%s)$\n", strings.Join(parts[n-1], "|"))
	return err
}

// parsePart parses N/M: part N of M, from 1.
func parsePart(s string) (n, m int, err error) {
	a, b, ok := strings.Cut(s, "/")
	n, err1 := strconv.Atoi(a)
	m, err2 := strconv.Atoi(b)
	if !ok || err1 != nil || err2 != nil || n < 1 || n > m {
		return 0, 0, fmt.Errorf("the part %q is not N/M, for example 2/3", s)
	}
	return n, m, nil
}

// readTests reads the names of the tests in the output of go test -list. It
// skips the other lines of that output.
func readTests(name string) ([]string, error) {
	b, err := os.ReadFile(name)
	if err != nil {
		return nil, err
	}
	var names []string
	for line := range strings.Lines(string(b)) {
		if line = strings.TrimSpace(line); testName.MatchString(line) {
			names = append(names, line)
		}
	}
	if len(names) == 0 {
		return nil, fmt.Errorf("%s has no test", name)
	}
	slices.Sort(names)
	return slices.Compact(names), nil
}

// split divides the tests into parts with nearly the same time. It gives the
// longest test first, always to the part with the least time. Each job runs
// split itself, so the result depends only on the arguments. A test with no
// known time counts as the median of the known times.
func split(names []string, times map[string]float64, parts int) (tests [][]string, load []float64) {
	usual := median(times)
	cost := func(name string) float64 {
		if t, ok := times[name]; ok {
			return t
		}
		return usual
	}
	order := slices.Clone(names)
	slices.SortFunc(order, func(a, b string) int {
		return cmp.Or(cmp.Compare(cost(b), cost(a)), cmp.Compare(a, b))
	})
	tests, load = make([][]string, parts), make([]float64, parts)
	for _, name := range order {
		best := 0
		for i := range parts {
			// Tests with no time go to the part with the fewest tests.
			if cmp.Or(cmp.Compare(load[i], load[best]), cmp.Compare(len(tests[i]), len(tests[best]))) < 0 {
				best = i
			}
		}
		tests[best] = append(tests[best], name)
		load[best] += cost(name)
	}
	for _, t := range tests {
		slices.Sort(t)
	}
	return tests, load
}

// median returns the median of the times, or 1 when there is none.
func median(times map[string]float64) float64 {
	if len(times) == 0 {
		return 1
	}
	v := make([]float64, 0, len(times))
	for _, t := range times {
		v = append(v, t)
	}
	slices.Sort(v)
	return v[len(v)/2]
}

// timesFile is a file with the times of the tests in seconds. It has a
// column for each kind of run, for example for each backend. The first line
// with no number sign has the names of the columns.
type timesFile struct {
	// comment has the comment lines at the start of the file.
	comment string
	columns []string
	// rows has the times of each test. A negative time is no time.
	rows map[string][]float64
}

// readTimes reads a times file.
func readTimes(name string) (*timesFile, error) {
	b, err := os.ReadFile(name)
	if err != nil {
		return nil, err
	}
	t := &timesFile{rows: map[string][]float64{}}
	for i, line := range strings.Split(string(b), "\n") {
		if strings.HasPrefix(line, "#") {
			if t.columns == nil {
				t.comment += line + "\n"
			}
			continue
		}
		f := strings.Fields(line)
		switch {
		case len(f) == 0:
			continue
		case t.columns == nil:
			if f[0] != "test" || len(f) < 2 {
				return nil, fmt.Errorf(`%s:%d: the first line must be "test" and the names of the columns`, name, i+1)
			}
			t.columns = f[1:]
			continue
		case len(f) != len(t.columns)+1 || !testName.MatchString(f[0]):
			return nil, fmt.Errorf("%s:%d: not a test and %s", name, i+1, plural(len(t.columns), "time"))
		case t.rows[f[0]] != nil:
			return nil, fmt.Errorf("%s:%d: %s is there two times", name, i+1, f[0])
		}
		row := make([]float64, 0, len(t.columns))
		for _, s := range f[1:] {
			v := -1.0
			if s != "-" {
				if v, err = strconv.ParseFloat(s, 64); err != nil || !(v >= 0 && v < 1e6) {
					return nil, fmt.Errorf("%s:%d: %q is not a time in seconds", name, i+1, s)
				}
			}
			row = append(row, v)
		}
		t.rows[f[0]] = row
	}
	if t.columns == nil {
		return nil, fmt.Errorf("%s has no columns", name)
	}
	return t, nil
}

// column returns the times of the column name.
func (t *timesFile) column(name string) (map[string]float64, error) {
	i := slices.Index(t.columns, name)
	if i < 0 {
		return nil, fmt.Errorf("the times file has the columns %s, and not %q (-column)", strings.Join(t.columns, " and "), name)
	}
	out := map[string]float64{}
	for test, row := range t.rows {
		if row[i] >= 0 {
			out[test] = row[i]
		}
	}
	return out, nil
}

// set replaces the times of the column name.
func (t *timesFile) set(name string, times map[string]float64) error {
	i := slices.Index(t.columns, name)
	if i < 0 {
		return fmt.Errorf("the times file has no column %q (-column)", name)
	}
	for _, row := range t.rows {
		row[i] = -1
	}
	for test, v := range times {
		row := t.rows[test]
		if row == nil {
			row = slices.Repeat([]float64{-1}, len(t.columns))
			t.rows[test] = row
		}
		row[i] = v
	}
	// A test with no time is not in the code any more.
	for test, row := range t.rows {
		if !slices.ContainsFunc(row, func(v float64) bool { return v >= 0 }) {
			delete(t.rows, test)
		}
	}
	return nil
}

// String returns the text of the file, with the tests in the order of their
// names.
func (t *timesFile) String() string {
	var b strings.Builder
	b.WriteString(t.comment)
	b.WriteString("test " + strings.Join(t.columns, " ") + "\n")
	names := make([]string, 0, len(t.rows))
	for name := range t.rows {
		names = append(names, name)
	}
	slices.Sort(names)
	for _, name := range names {
		b.WriteString(name)
		for _, v := range t.rows[name] {
			if v < 0 {
				b.WriteString(" -")
			} else {
				b.WriteString(" " + strconv.FormatFloat(v, 'f', 0, 64))
			}
		}
		b.WriteByte('\n')
	}
	return b.String()
}

// timesCmd writes the times of the results in dir to a column of the times
// file name.
func timesCmd(name, column, dir string, out io.Writer) error {
	if name == "" || column == "" || dir == "" {
		return errors.New("times needs -times, -column and -results")
	}
	t, err := readTimes(name)
	if err != nil {
		return err
	}
	all, err := readResults(dir)
	if err != nil {
		return err
	}
	times := map[string]float64{}
	for _, r := range all.results {
		if r.Outcome != fail {
			// A test can run two times, for example also as root.
			times[r.Test] = max(times[r.Test], r.Seconds)
		}
	}
	if len(times) == 0 {
		return fmt.Errorf("%s has no result of a test that passed", dir)
	}
	if err := t.set(column, times); err != nil {
		return err
	}
	if err := os.WriteFile(name, []byte(t.String()), 0o644); err != nil {
		return err
	}
	_, err = fmt.Fprintf(out, "%s: %s in the column %s\n", name, plural(len(times), "time"), column)
	return err
}
