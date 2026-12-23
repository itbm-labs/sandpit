package vmm

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/itbm-labs/sandpit/internal/helperproto"
)

func TestParseCPUStat(t *testing.T) {
	stat := "usage_usec 1234567\nuser_usec 1000000\nsystem_usec 234567\nnr_periods 0\nnr_throttled 0\nthrottled_usec 0\n"
	for _, tc := range []struct {
		data string
		want int64
		ok   bool
	}{
		{stat, 1234567000, true},
		{"user_usec 5\nusage_usec 7\n", 7000, true},
		{"usage_usec 0\n", 0, true},
		{"usage_usec 42", 42000, true},
		{"usage_usec\t42\n", 42000, true},
		{"usage_usec 4611686018427387\n", 4611686018427387000, true},
		{"usage_usec 4611686018427388\n", 0, false},
		{"usage_usec 9223372036854775808\n", 0, false},
		{"usage_usec -1\n", 0, false},
		{"usage_usec +1\n", 0, false},
		{"usage_usec 1 2\n", 0, false},
		{"usage_usec\n", 0, false},
		{"usage_usec x\n", 0, false},
		{"usage_usecs 5\n", 0, false},
		{"user_usec 5\n", 0, false},
		{"", 0, false},
	} {
		got, ok := parseCPUStat([]byte(tc.data))
		if got != tc.want || ok != tc.ok {
			t.Errorf("parseCPUStat(%q) = %d, %v; want %d, %v", tc.data, got, ok, tc.want, tc.ok)
		}
	}
}

// procStat returns a /proc/<pid>/stat text with the command name comm and
// the four times in clock ticks.
func procStat(comm string, utime, stime, cutime, cstime int64) string {
	return fmt.Sprintf("4242 (%s) S 1 4242 4242 0 -1 4194560 1830 0 0 0 %d %d %d %d 20 0 9 0 1234 123456789 2000 "+
		"18446744073709551615 1 1 0 0 0 0 0 0 0 0 0 0 17 3 0 0 0 0 0\n", comm, utime, stime, cutime, cstime)
}

func TestParseProcStatTimes(t *testing.T) {
	const tick = 10_000_000 // nanoseconds
	for _, tc := range []struct {
		name, data string
		want       int64
		ok         bool
	}{
		{"times", procStat("runsc-sandbox", 300, 50, 7, 3), 360 * tick, true},
		{"zero", procStat("exe", 0, 0, 0, 0), 0, true},
		{"name with spaces and brackets", procStat("a) b (c) 99 99", 1, 2, 3, 4), 10 * tick, true},
		{"name with a new line", procStat("a\nb", 1, 1, 0, 0), 2 * tick, true},
		{"largest", procStat("x", 461168601842, 0, 0, 0), 461168601842 * tick, true},
		{"too large", procStat("x", 461168601843, 0, 0, 0), 0, false},
		{"sum overflows", procStat("x", 9223372036854775807, 1, 0, 0), 0, false},
		{"negative child time", procStat("x", 1, 1, -1, 0), 0, false},
		{"bad number", strings.Replace(procStat("x", 1, 2, 3, 4), " 1 2 3 4 ", " 1 z 3 4 ", 1), 0, false},
		{"short", "4242 (x) S 1 4242 4242 0 -1 4194560 1830 0 0 0 5 6 7\n", 0, false},
		{"no bracket", "4242 x S 1 2 3 4 5 6 7 8 9 10 11 12 13 14 15 16\n", 0, false},
		{"empty", "", 0, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := parseProcStatTimes([]byte(tc.data))
			if got != tc.want || ok != tc.ok {
				t.Fatalf("parseProcStatTimes(%q) = %d, %v; want %d, %v", tc.data, got, ok, tc.want, tc.ok)
			}
		})
	}
}

// newFakeCPU is a fake proc and cgroup file system for openCPUStat. kind
// is "v2" for a cgroup v2 file system in the cgroup folder, "v1" for a
// cgroup v1 file system in its cpuacct folder (the cgroup folder is then
// a tmpfs), or "".
func newFakeCPU(t *testing.T, kind string) *fakeMem {
	f := newFakeMem(t, kind)
	f.paths.fsType = func(d string) string {
		switch {
		case f.kind == "v2" && d == f.paths.cgroup:
			return "v2"
		case f.kind == "v1" && d == filepath.Join(f.paths.cgroup, "cpuacct"):
			return "v1"
		}
		return ""
	}
	return f
}

func TestOpenCPUStatCgroupV2(t *testing.T) {
	const id = "0123456789ab"
	f := newFakeCPU(t, "v2")
	scope := "/user.slice/user-1000.slice/user@1000.service/sandpit-" + id + "-99.scope"
	f.proc(10, "cgroup", "0::"+scope+"\n")
	f.proc(10, "stat", procStat("x", 1, 1, 0, 0))
	f.write(f.paths.cgroup, scope+"/cpu.stat", "usage_usec 2500\nuser_usec 2000\nsystem_usec 500\n")
	c := openCPUStat(f.paths, id, 10, 11)
	defer c.close()
	if c.source != helperproto.CPUSourceCgroup || c.where != scope {
		t.Fatalf("source %q of %q, want the cgroup %s", c.source, c.where, scope)
	}
	if n, ok := c.read(); !ok || n != 2500000 {
		t.Fatalf("read = %d, %v", n, ok)
	}
	// Each read gives the current value of the open file.
	f.write(f.paths.cgroup, scope+"/cpu.stat", "usage_usec 9000\n")
	if n, ok := c.read(); !ok || n != 9000000 {
		t.Fatalf("read after a change = %d, %v", n, ok)
	}
	f.write(f.paths.cgroup, scope+"/cpu.stat", "usage_usec bad\n")
	if n, ok := c.read(); ok {
		t.Fatalf("read of a bad value = %d, %v", n, ok)
	}
}

func TestOpenCPUStatCgroupV1(t *testing.T) {
	const id = "0123456789ab"
	for _, line := range []string{"2:cpuacct:", "3:cpu,cpuacct:"} {
		f := newFakeCPU(t, "v1")
		f.proc(10, "cgroup", "9:name=systemd:/sandpit/"+id+"\n4:memory:/sandpit/"+id+"\n"+line+"/sandpit/"+id+"\n0::/\n")
		f.write(f.paths.cgroup, "cpuacct/sandpit/"+id+"/cpuacct.usage", "376344576\n")
		c := openCPUStat(f.paths, id, 10, 11)
		if c.source != helperproto.CPUSourceCgroup || c.where != "/sandpit/"+id {
			t.Fatalf("%s: source %q of %q", line, c.source, c.where)
		}
		if n, ok := c.read(); !ok || n != 376344576 {
			t.Fatalf("%s: read = %d, %v", line, n, ok)
		}
		c.close()
	}
}

func TestOpenCPUStatProc(t *testing.T) {
	const id = "0123456789ab"
	for _, tc := range []struct {
		name, kind, cgroup string
	}{
		{"no cgroup file system", "", "0::/sandpit/" + id + "\n"},
		{"cgroup of another sandbox", "v2", "0::/sandpit/0123456789ac\n"},
		{"cgroup of the daemon", "v2", "0::/system.slice/sandpitd.service\n"},
		{"root cgroup", "v2", "0::/\n"},
		{"no CPU counter", "v2", "0::/sandpit/" + id + "\n"},
		{"v1 with no cpuacct hierarchy", "v1", "4:memory:/sandpit/" + id + "\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFakeCPU(t, tc.kind)
			f.proc(10, "cgroup", tc.cgroup)
			f.proc(10, "stat", procStat("runsc-sandbox", 100, 20, 0, 0))
			f.proc(11, "stat", procStat("runsc-gofer", 3, 2, 0, 0))
			c := openCPUStat(f.paths, id, 10, 11)
			defer c.close()
			if c.source != helperproto.CPUSourceProc || c.where != "processes 10 11" {
				t.Fatalf("source %q of %q", c.source, c.where)
			}
			if n, ok := c.read(); !ok || n != 125*10_000_000 {
				t.Fatalf("read = %d, %v; want %d", n, ok, 125*10_000_000)
			}
		})
	}
}

func TestOpenCPUStatNone(t *testing.T) {
	const id = "0123456789ab"
	f := newFakeCPU(t, "v2")
	// No sandbox process.
	if c := openCPUStat(f.paths, id, 0, 11); c.source != "" {
		t.Fatalf("source %q with no sandbox PID", c.source)
	}
	// No files of the sandbox process; the gofer alone does not count.
	f.proc(11, "stat", procStat("x", 1, 1, 0, 0))
	if c := openCPUStat(f.paths, id, 10, 11); c.source != "" {
		t.Fatalf("source %q with no files of the sandbox process", c.source)
	}
	// A stat file that is not valid.
	f.proc(10, "stat", "4242 (x) S 1\n")
	if c := openCPUStat(f.paths, id, 10, 0); c.source != "" {
		t.Fatalf("source %q with a bad stat file", c.source)
	}
	// A gofer file that is not valid makes the whole value bad.
	f.proc(10, "stat", procStat("x", 1, 1, 0, 0))
	f.proc(11, "stat", "bad\n")
	if c := openCPUStat(f.paths, id, 10, 11); c.source != "" {
		t.Fatalf("source %q with a bad gofer stat file", c.source)
	}
	// A nil cpuStat measures nothing.
	var c *cpuStat
	if _, ok := c.read(); ok {
		t.Fatal("a nil cpuStat measured")
	}
	c.close()
	// A closed cpuStat measures nothing.
	c = openCPUStat(f.paths, id, 10, 0)
	if c.source != helperproto.CPUSourceProc {
		t.Fatalf("source %q, want proc", c.source)
	}
	c.close()
	if _, ok := c.read(); ok {
		t.Fatal("a closed cpuStat measured")
	}
}

// TestOpenCPUStatSum checks that a sum of the processes above the largest
// real value counts as bad.
func TestOpenCPUStatSum(t *testing.T) {
	const id = "0123456789ab"
	f := newFakeCPU(t, "")
	half := int64(maxCPUNanos/10_000_000/2 + 1)
	f.proc(10, "stat", procStat("x", half, 0, 0, 0))
	f.proc(11, "stat", procStat("y", half, 0, 0, 0))
	if c := openCPUStat(f.paths, id, 10, 11); c.source != "" {
		t.Fatalf("source %q for a sum above %d", c.source, int64(maxCPUNanos))
	}
}

// TestOpenCPUStatNoEscape checks that a link in the cgroup file system does
// not lead the open out of it.
func TestOpenCPUStatNoEscape(t *testing.T) {
	const id = "0123456789ab"
	f := newFakeCPU(t, "v2")
	outside := t.TempDir()
	f.write(outside, "cpu.stat", "usage_usec 1\n")
	if err := os.MkdirAll(filepath.Join(f.paths.cgroup, "sandpit"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(f.paths.cgroup, "sandpit", id)); err != nil {
		t.Fatal(err)
	}
	f.proc(10, "cgroup", "0::/sandpit/"+id+"\n")
	if c := openCPUStat(f.paths, id, 10, 0); c.source != "" {
		c.close()
		t.Fatalf("source %q through a link out of the cgroup file system", c.source)
	}
}

// TestOpenCPUStatLargeFile checks that a kernel file that fills the buffer
// counts as bad.
func TestOpenCPUStatLargeFile(t *testing.T) {
	const id = "0123456789ab"
	f := newFakeCPU(t, "v2")
	f.proc(10, "cgroup", "0::/sandpit/"+id+"\n")
	f.write(f.paths.cgroup, "sandpit/"+id+"/cpu.stat", "usage_usec 7\n"+strings.Repeat("x", maxMemFile))
	f.proc(10, "stat", procStat("x", 1, 0, 0, 0)+strings.Repeat(" ", maxMemFile))
	if c := openCPUStat(f.paths, id, 10, 0); c.source != "" {
		t.Fatalf("source %q for files of more than %d bytes", c.source, maxMemFile)
	}
}

// spinUntil uses the CPU of one thread until done returns true, for at
// most 30 seconds of wall time. It returns the result of the last call of
// done. The callers wait for an amount of CPU time, not of wall time,
// because other programs can use the CPUs of the host at the same time.
func spinUntil(done func() bool) bool {
	end := time.Now().Add(30 * time.Second)
	x := 0
	for time.Now().Before(end) {
		for i := range 100000 {
			x += i
		}
		if done() {
			return true
		}
	}
	_ = x
	return done()
}

// TestCPUStatRealProcess measures the test process with the files of the
// host: the value grows when the process uses the CPU. It also reads in
// parallel.
func TestCPUStatRealProcess(t *testing.T) {
	// The test process is not in a cgroup of a sandbox, so the
	// measurement is the times of the process.
	c := openCPUStat(hostMemPaths, "0123456789ab", os.Getpid(), 0)
	defer c.close()
	if c.source != helperproto.CPUSourceProc {
		t.Fatalf("source %q, want proc", c.source)
	}
	before, ok := c.read()
	if !ok {
		t.Fatal("no CPU time")
	}
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			for range 20 {
				if n, ok := c.read(); !ok || n < before {
					t.Errorf("read = %d, %v; want at least %d", n, ok, before)
					return
				}
			}
		})
	}
	wg.Wait()
	// The kernel counts in clock ticks of 10 ms.
	var after int64
	if !spinUntil(func() bool { after, ok = c.read(); return ok && after >= before+100_000_000 }) {
		t.Errorf("CPU time %d (%v) after 30 s of work, %d before", after, ok, before)
	}
}

func TestRusageNanos(t *testing.T) {
	before, ok := rusageNanos()
	if !ok || before <= 0 {
		t.Fatalf("rusageNanos = %d, %v", before, ok)
	}
	var after int64
	if !spinUntil(func() bool { after, ok = rusageNanos(); return ok && after >= before+50_000_000 }) {
		t.Errorf("CPU time %d (%v) after 30 s of work, %d before", after, ok, before)
	}
}

func FuzzParseCPUStat(f *testing.F) {
	f.Add([]byte("usage_usec 1234567\nuser_usec 1000000\nsystem_usec 234567\n"))
	f.Add([]byte("usage_usec 9223372036854775807\n"))
	f.Add([]byte("usage_usec\n"))
	f.Fuzz(func(t *testing.T, data []byte) {
		v, ok := parseCPUStat(data)
		if v < 0 || v > maxCPUNanos || !ok && v != 0 || v%1000 != 0 {
			t.Fatalf("parseCPUStat(%q) = %d, %v", data, v, ok)
		}
		if ok && !bytes.Contains(data, []byte("usage_usec")) {
			t.Fatalf("parseCPUStat(%q) is ok with no usage_usec", data)
		}
	})
}

func FuzzParseProcStatTimes(f *testing.F) {
	f.Add([]byte(procStat("runsc-sandbox", 300, 50, 7, 3)))
	f.Add([]byte(procStat("a) b (c", 1, 2, 3, 4)))
	f.Add([]byte("1 (x) S 1 2 3 4 5 6 7 8 9 10 11 12 13 14 15\n"))
	f.Fuzz(func(t *testing.T, data []byte) {
		v, ok := parseProcStatTimes(data)
		if v < 0 || v > maxCPUNanos || !ok && v != 0 || v%10_000_000 != 0 {
			t.Fatalf("parseProcStatTimes(%q) = %d, %v", data, v, ok)
		}
		if ok && !bytes.Contains(data, []byte(")")) {
			t.Fatalf("parseProcStatTimes(%q) is ok with no ')'", data)
		}
	})
}
