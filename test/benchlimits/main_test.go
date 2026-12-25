package main

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

const sample = `sandpit-backend: gvisor
goos: linux
BenchmarkStop/stop-4         	       3	 400000000 ns/op
BenchmarkStop/stop-4         	       3	9000000000 ns/op
BenchmarkStop/stop-4         	       3	 500000000 ns/op
BenchmarkConnections-4       	       1	3700000000 ns/op	       425.5 max-ms	       113.0 p50-ms
BenchmarkConnections-4       	       1	3700000000 ns/op	     63000 max-ms	       120.0 p50-ms
BenchmarkOne 	       1	 5 ns/op
BenchmarkMemory/idle-4: the helper measures the memory
    bench_test.go:12: BenchmarkMemory 12 is not a result
PASS
`

func TestCheck(t *testing.T) {
	res, err := parse(strings.NewReader(sample))
	if err != nil {
		t.Fatal(err)
	}
	if n := len(res[key{"Stop/stop", "ns/op"}]); n != 3 {
		t.Errorf("%d samples of Stop/stop, want 3", n)
	}
	for _, tc := range []struct {
		name string
		l    limit
		want string // the start of the line
	}{
		{"one slow sample does not count", limit{"Stop/stop", "ns/op", 1e9, false}, "ok      Stop/stop: median 500ms, limit 1s"},
		{"a slow median", limit{"Stop/stop", "ns/op", 1e8, false}, "OVER    Stop/stop: median 500ms, limit 100ms"},
		{"one slow connection counts", limit{"Connections", "max-ms", 5000, true}, "OVER    Connections: largest 63000 max-ms, limit 5000 max-ms"},
		{"one CPU", limit{"One", "ns/op", 5, false}, "ok      One: median"},
		{"no such benchmark", limit{"Stop", "ns/op", 1e9, false}, "MISSING Stop: no result in ns/op"},
		{"no such unit", limit{"One", "MB/s", 1e9, false}, "MISSING One: no result in MB/s"},
	} {
		var out strings.Builder
		err := check(&out, res, []limit{tc.l})
		if !strings.HasPrefix(out.String(), tc.want) || (err == nil) != strings.HasPrefix(tc.want, "ok") {
			t.Errorf("%s: %q, %v; want %q", tc.name, out.String(), err, tc.want)
		}
	}
	for _, bad := range []string{"", "PASS\n", "BenchmarkOne 1 x ns/op\n"} {
		if _, err := parse(strings.NewReader(bad)); err == nil {
			t.Errorf("parse(%q) gave no error", bad)
		}
	}
}

func TestCheckFile(t *testing.T) {
	file := filepath.Join(t.TempDir(), "gvisor.txt")
	if err := os.WriteFile(file, []byte(sample), 0o600); err != nil {
		t.Fatal(err)
	}
	var out strings.Builder
	if err := checkFile(&out, file); err == nil || !strings.Contains(out.String(), "OVER    Connections") || !strings.Contains(out.String(), "MISSING Import/base") {
		t.Errorf("%v\n%s", err, out.String())
	}
	if err := checkFile(&out, file+".none"); err == nil {
		t.Error("a file that does not exist gave no error")
	}
}

// TestLimitsNameBenchmarks checks that each limit names a benchmark of the
// e2e suite: a function, and the name of a sub-benchmark in quotes.
func TestLimitsNameBenchmarks(t *testing.T) {
	src, err := os.ReadFile(filepath.Join("..", "e2e", "bench_test.go"))
	if err != nil {
		t.Fatal(err)
	}
	for _, l := range limits {
		fn, sub, _ := strings.Cut(l.name, "/")
		if !regexp.MustCompile(`(?m)^func Benchmark` + fn + `\(b \*testing\.B\)`).Match(src) {
			t.Errorf("no function Benchmark%s", fn)
		}
		if sub != "" && !strings.Contains(string(src), `"`+sub+`"`) {
			t.Errorf("no sub-benchmark %q", l.name)
		}
		if l.max <= 0 {
			t.Errorf("%s has no limit", l.name)
		}
	}
}
