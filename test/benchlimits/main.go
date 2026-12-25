// Command benchlimits checks the results of the end-to-end benchmarks (make
// bench) against hard limits. bench.yml runs it after the benchmarks.
//
// Usage:
//
//	benchlimits FILE...
//
// Each file has the output of the benchmarks. The limits are far above the
// results of a normal run, so that the noise of a shared runner does not fail
// the check. They find a change of the order of magnitude: a wait that
// became a timeout, or a connection that waits for a port. To find a small
// change, compare two results with benchstat.
//
// The check uses the median of the samples of a benchmark. For a unit that
// is already a largest value (max-ms), it uses the largest sample. A limit
// for a benchmark that is not in a file fails, so that a new name does not
// turn a limit off.
//
// The exit code is 0 when all results are in their limits, and 1 when one is
// not or a file cannot be read.
package main

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

// limit is the largest value of one benchmark in one unit.
type limit struct {
	name, unit string
	max        float64
	// largest checks the largest sample, not the median.
	largest bool
}

// limits are the limits of all backends. docs/design/benchmark.md has a table
// of them.
var limits = []limit{
	opTime("Start/create", 5*time.Second),
	opTime("Start/cold", 5*time.Second),
	opTime("Start/warm", 5*time.Second),
	// The largest sample: the first start of the base template counts.
	{name: "Start/base", unit: "ns/op", max: float64(15 * time.Second), largest: true},
	opTime("Stop/stop", 3*time.Second),
	opTime("Stop/rm", 3*time.Second),
	opTime("Stop/rmStopped", 3*time.Second),
	opTime("Exec", 500*time.Millisecond),
	opTime("Output/pipe", 30*time.Second),
	opTime("Output/tty", 30*time.Second),
	{name: "Connections", unit: "max-ms", max: 5000, largest: true},
	{name: "Connections", unit: "p50-ms", max: 500},
	opTime("Transfer/download", 20*time.Second),
	opTime("Transfer/downloadTLS", 20*time.Second),
	opTime("Transfer/downloadIntercepted", 20*time.Second),
	opTime("Transfer/upload", 20*time.Second),
	opTime("Import/base", 60*time.Second),
	opTime("Import/derived", 60*time.Second),
	opTime("Visibility", time.Second),
	opTime("Replay", time.Second),
}

func opTime(name string, d time.Duration) limit {
	return limit{name: name, unit: "ns/op", max: float64(d.Nanoseconds())}
}

func main() {
	if len(os.Args) < 2 {
		fmt.Fprintln(os.Stderr, "usage: benchlimits FILE...")
		os.Exit(1)
	}
	failed := false
	for _, file := range os.Args[1:] {
		if err := checkFile(os.Stdout, file); err != nil {
			fmt.Fprintf(os.Stderr, "error: %s: %v\n", file, err)
			failed = true
		}
	}
	if failed {
		os.Exit(1)
	}
}

func checkFile(w io.Writer, file string) error {
	f, err := os.Open(file)
	if err != nil {
		return err
	}
	defer f.Close()
	res, err := parse(f)
	if err != nil {
		return err
	}
	return check(w, res, limits)
}

// key is one benchmark and one unit.
type key struct{ name, unit string }

// procs is the end of a benchmark name: the number of CPUs. The go command
// leaves it out on a host with one CPU.
var procs = regexp.MustCompile(`-[0-9]+$`)

// parse reads the samples of the output of go test -bench. The format of a
// result line is: the name, the number of iterations, then pairs of a value
// and a unit.
func parse(r io.Reader) (map[key][]float64, error) {
	res := map[key][]float64{}
	sc := bufio.NewScanner(r)
	sc.Buffer(nil, 1<<20)
	for sc.Scan() {
		f := strings.Fields(sc.Text())
		if len(f) < 4 || !strings.HasPrefix(f[0], "Benchmark") {
			continue
		}
		if _, err := strconv.Atoi(f[1]); err != nil {
			continue // A log line.
		}
		name := procs.ReplaceAllString(strings.TrimPrefix(f[0], "Benchmark"), "")
		for i := 2; i+1 < len(f); i += 2 {
			v, err := strconv.ParseFloat(f[i], 64)
			if err != nil {
				return nil, fmt.Errorf("the value %q in the line %q is not a number", f[i], sc.Text())
			}
			k := key{name, f[i+1]}
			res[k] = append(res[k], v)
		}
	}
	if err := sc.Err(); err != nil {
		return nil, err
	}
	if len(res) == 0 {
		return nil, errors.New("the file has no benchmark results")
	}
	return res, nil
}

// check writes one line for each limit, and returns an error when a result
// is over its limit or not there.
func check(w io.Writer, res map[key][]float64, limits []limit) error {
	bad := 0
	for _, l := range limits {
		samples := slices.Sorted(slices.Values(res[key{l.name, l.unit}]))
		if len(samples) == 0 {
			bad++
			fmt.Fprintf(w, "MISSING %s: no result in %s\n", l.name, l.unit)
			continue
		}
		v, what := samples[len(samples)/2], "median"
		if l.largest {
			v, what = samples[len(samples)-1], "largest"
		}
		state := "ok     "
		if v > l.max {
			bad++
			state = "OVER   "
		}
		fmt.Fprintf(w, "%s %s: %s %s, limit %s\n", state, l.name, what, value(v, l.unit), value(l.max, l.unit))
	}
	if bad > 0 {
		return fmt.Errorf("%d of %d limits failed", bad, len(limits))
	}
	return nil
}

// value is a value for a person: a time for ns/op, else the number and the
// unit.
func value(v float64, unit string) string {
	if unit == "ns/op" {
		return time.Duration(v).Round(10 * time.Microsecond).String()
	}
	return strconv.FormatFloat(v, 'f', -1, 64) + " " + unit
}
