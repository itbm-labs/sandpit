package vmm

import (
	"os"
	"path"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/itbm-labs/sandpit/internal/helperproto"
)

func TestParseProcCgroup(t *testing.T) {
	v1 := "12:pids:/sandpit/0123456789ab\n4:memory:/sandpit/0123456789ab\n0::/\n"
	for _, tc := range []struct {
		name, data, controller, want string
		ok                           bool
	}{
		{"v2", "0::/user.slice/sandpit-0123456789ab-42.scope\n", "", "/user.slice/sandpit-0123456789ab-42.scope", true},
		{"v2 with no new line", "0::/sandpit/0123456789ab", "", "/sandpit/0123456789ab", true},
		{"v1 memory", v1, "memory", "/sandpit/0123456789ab", true},
		{"v1 shared hierarchy", "3:cpu,memory:/a/b\n", "memory", "/a/b", true},
		{"v2 line of a hybrid host", v1, "", "/", true},
		{"no memory controller", "3:cpu,cpuacct:/a\n", "memory", "", false},
		{"no v2 line", "3:cpu:/a\n", "", "", false},
		{"v1 named hierarchy is not v2", "1:name=systemd:/a\n", "", "", false},
		{"relative path", "0::sandpit/x\n", "", "", false},
		{"path with dot dot", "0::/a/../b\n", "", "", false},
		{"path with a slash at the end", "0::/a/\n", "", "", false},
		{"empty path", "0::\n", "", "", false},
		{"empty", "", "", "", false},
		{"path with a colon", "0::/a:b\n", "", "/a:b", true},
		{"too long", "0::/" + strings.Repeat("a", maxCgroupPath) + "\n", "", "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := parseProcCgroup([]byte(tc.data), tc.controller)
			if got != tc.want || ok != tc.ok {
				t.Fatalf("parseProcCgroup(%q, %q) = %q, %v; want %q, %v", tc.data, tc.controller, got, ok, tc.want, tc.ok)
			}
		})
	}
}

func TestOwnCgroup(t *testing.T) {
	const id = "0123456789ab"
	for _, tc := range []struct {
		cg   string
		want bool
	}{
		{"/sandpit/0123456789ab", true},
		{"/a/b/sandpit/0123456789ab", true},
		{"/user.slice/user-1000.slice/user@1000.service/sandpit-0123456789ab-4242.scope", true},
		{"/", false},
		{"/sandpit", false},
		{"/sandpit/0123456789ac", false},
		{"/sandpit/0123456789ab/child", false},
		{"/user.slice/sandpit-0123456789ab-.scope", false},
		{"/user.slice/sandpit-0123456789ab-42x.scope", false},
		{"/user.slice/sandpit-0123456789ab-42.service", false},
		{"/user.slice/sandpit-0123456789ac-42.scope", false},
		{"/user.slice/user@1000.service", false},
	} {
		if got := ownCgroup(tc.cg, id); got != tc.want {
			t.Errorf("ownCgroup(%q) = %v, want %v", tc.cg, got, tc.want)
		}
	}
	if ownCgroup("/sandpit/x", "") {
		t.Error("an empty sandbox ID owns a cgroup")
	}
}

func TestParseMemoryValues(t *testing.T) {
	for _, tc := range []struct {
		data string
		want int64
		ok   bool
	}{
		{"123456\n", 123456, true},
		{"0\n", 0, true},
		{"9223372036854775807\n", 9223372036854775807, true},
		{"9223372036854775808\n", 0, false},
		{"-1\n", 0, false},
		{"+1\n", 0, false},
		{"max\n", 0, false},
		{"\n", 0, false},
		{"1 2\n", 0, false},
	} {
		got, ok := parseCgroupBytes([]byte(tc.data))
		if got != tc.want || ok != tc.ok {
			t.Errorf("parseCgroupBytes(%q) = %d, %v; want %d, %v", tc.data, got, ok, tc.want, tc.ok)
		}
	}
	rollup := "55a0e7d7c000-7ffd2e9f1000 ---p 00000000 00:00 0                          [rollup]\n" +
		"Rss:              305576 kB\nPss:              303058 kB\nPss_Dirty:        290000 kB\n" +
		"Pss_Anon:          11821 kB\nPss_File:          26385 kB\nPss_Shmem:        264852 kB\n"
	for _, tc := range []struct {
		data string
		want int64
		ok   bool
	}{
		{rollup, 303058 << 10, true},
		{"Pss_Anon: 5 kB\nPss: 7 kB\n", 7 << 10, true},
		{"Pss: 0 kB\n", 0, true},
		{"Rss: 7 kB\n", 0, false},
		{"Pss_Anon: 5 kB\n", 0, false},
		{"Pss: 7 MB\n", 0, false},
		{"Pss: -7 kB\n", 0, false},
		{"Pss: 9007199254740992 kB\n", 0, false},
		{"Pss: 7\n", 0, false},
		{"", 0, false},
	} {
		got, ok := parsePss([]byte(tc.data))
		if got != tc.want || ok != tc.ok {
			t.Errorf("parsePss(%q) = %d, %v; want %d, %v", tc.data, got, ok, tc.want, tc.ok)
		}
	}
}

// fakeMem is a fake proc and cgroup file system for openMemStat.
type fakeMem struct {
	t     *testing.T
	paths memPaths
	// kind is the cgroup version: "v2" for a cgroup v2 file system in the
	// cgroup folder, "v1" for a cgroup v1 file system in its memory folder
	// (the cgroup folder is then a tmpfs), or "".
	kind string
}

func newFakeMem(t *testing.T, kind string) *fakeMem {
	dir := t.TempDir()
	f := &fakeMem{t: t, kind: kind}
	f.paths = memPaths{
		proc:   filepath.Join(dir, "proc"),
		cgroup: filepath.Join(dir, "cgroup"),
		fsType: func(d string) string {
			switch {
			case f.kind == "v2" && d == f.paths.cgroup:
				return "v2"
			case f.kind == "v1" && d == filepath.Join(f.paths.cgroup, "memory"):
				return "v1"
			}
			return ""
		},
	}
	return f
}

// write writes data to the file at the slash path rel below base.
func (f *fakeMem) write(base, rel, data string) {
	f.t.Helper()
	p := filepath.Join(base, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		f.t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(data), 0o644); err != nil {
		f.t.Fatal(err)
	}
}

func (f *fakeMem) proc(pid int, name, data string) {
	f.write(f.paths.proc, path.Join(strconv.Itoa(pid), name), data)
}

func TestOpenMemStatCgroupV2(t *testing.T) {
	const id = "0123456789ab"
	f := newFakeMem(t, "v2")
	scope := "/user.slice/user-1000.slice/user@1000.service/sandpit-" + id + "-99.scope"
	f.proc(10, "cgroup", "0::"+scope+"\n")
	f.proc(10, "smaps_rollup", "Pss: 1 kB\n")
	f.write(f.paths.cgroup, scope+"/memory.current", "4096000\n")
	m := openMemStat(f.paths, id, 10, 11)
	defer m.close()
	if m.source != helperproto.MemorySourceCgroup || m.where != scope {
		t.Fatalf("source %q of %q, want the cgroup %s", m.source, m.where, scope)
	}
	if n, ok := m.read(); !ok || n != 4096000 {
		t.Fatalf("read = %d, %v", n, ok)
	}
	// Each read gives the current value of the open file.
	f.write(f.paths.cgroup, scope+"/memory.current", "8192\n")
	if n, ok := m.read(); !ok || n != 8192 {
		t.Fatalf("read after a change = %d, %v", n, ok)
	}
	f.write(f.paths.cgroup, scope+"/memory.current", "bad\n")
	if n, ok := m.read(); ok {
		t.Fatalf("read of a bad value = %d, %v", n, ok)
	}
}

// TestMemStatWorkingSet checks the memory without the inactive file cache:
// each cgroup version has its own name for it.
func TestMemStatWorkingSet(t *testing.T) {
	const id = "0123456789ab"
	const stat = "anon 100\ninactive_file 3000\nactive_file 7\ntotal_inactive_file 5000\n"
	for _, tc := range []struct {
		kind, dir, current string
		want               int64
	}{
		{"v2", "sandpit/" + id + "/", "memory.current", 7000},
		{"v1", "memory/sandpit/" + id + "/", "memory.usage_in_bytes", 5000},
	} {
		t.Run(tc.kind, func(t *testing.T) {
			f := newFakeMem(t, tc.kind)
			f.proc(10, "cgroup", "4:memory:/sandpit/"+id+"\n0::/sandpit/"+id+"\n")
			f.write(f.paths.cgroup, tc.dir+tc.current, "10000\n")
			f.write(f.paths.cgroup, tc.dir+"memory.stat", stat)
			m := openMemStat(f.paths, id, 10, 11)
			defer m.close()
			if got := m.workingSet(10000); got != tc.want {
				t.Errorf("workingSet = %d, want %d", got, tc.want)
			}
			// More cache than memory: the values are of two times.
			if got := m.workingSet(10); got != 0 {
				t.Errorf("workingSet with a small counter = %d", got)
			}
			f.write(f.paths.cgroup, tc.dir+"memory.stat", "anon 100\n")
			if got := m.workingSet(10000); got != 0 {
				t.Errorf("workingSet with no cache value = %d", got)
			}
		})
	}
	// A kernel with no memory.stat still gives the memory.
	f := newFakeMem(t, "v2")
	f.proc(10, "cgroup", "0::/sandpit/"+id+"\n")
	f.write(f.paths.cgroup, "sandpit/"+id+"/memory.current", "10000\n")
	m := openMemStat(f.paths, id, 10, 11)
	defer m.close()
	if n, ok := m.read(); !ok || n != 10000 || m.workingSet(n) != 0 {
		t.Errorf("read = %d, %v; workingSet = %d", n, ok, m.workingSet(n))
	}
	if (*memStat)(nil).workingSet(5) != 0 {
		t.Error("a nil memStat measured")
	}
}

func TestOpenMemStatCgroupV1(t *testing.T) {
	const id = "0123456789ab"
	f := newFakeMem(t, "v1")
	f.proc(10, "cgroup", "9:name=systemd:/sandpit/"+id+"\n4:memory:/sandpit/"+id+"\n0::/\n")
	f.write(f.paths.cgroup, "memory/sandpit/"+id+"/memory.usage_in_bytes", "376344576\n")
	m := openMemStat(f.paths, id, 10, 11)
	defer m.close()
	if m.source != helperproto.MemorySourceCgroup {
		t.Fatalf("source %q", m.source)
	}
	if n, ok := m.read(); !ok || n != 376344576 {
		t.Fatalf("read = %d, %v", n, ok)
	}
}

func TestOpenMemStatPSS(t *testing.T) {
	const id = "0123456789ab"
	for _, tc := range []struct {
		name, kind, cgroup string
	}{
		{"no cgroup file system", "", "0::/sandpit/" + id + "\n"},
		{"cgroup of another sandbox", "v2", "0::/sandpit/0123456789ac\n"},
		{"cgroup of the daemon", "v2", "0::/system.slice/sandpitd.service\n"},
		{"root cgroup", "v2", "0::/\n"},
		{"no memory counter", "v2", "0::/sandpit/" + id + "\n"},
		{"v1 with no memory hierarchy", "v1", "3:cpu:/sandpit/" + id + "\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFakeMem(t, tc.kind)
			f.proc(10, "cgroup", tc.cgroup)
			f.proc(10, "smaps_rollup", "Rss: 900 kB\nPss: 700 kB\n")
			f.proc(11, "smaps_rollup", "Pss: 50 kB\n")
			m := openMemStat(f.paths, id, 10, 11)
			defer m.close()
			if m.source != helperproto.MemorySourcePSS || m.where != "processes 10 11" {
				t.Fatalf("source %q of %q", m.source, m.where)
			}
			if n, ok := m.read(); !ok || n != 750<<10 {
				t.Fatalf("read = %d, %v; want %d", n, ok, 750<<10)
			}
		})
	}
}

func TestOpenMemStatNone(t *testing.T) {
	const id = "0123456789ab"
	f := newFakeMem(t, "v2")
	// No sandbox process.
	if m := openMemStat(f.paths, id, 0, 11); m.source != "" {
		t.Fatalf("source %q with no sandbox PID", m.source)
	}
	// No files of the sandbox process; the gofer alone does not count.
	f.proc(11, "smaps_rollup", "Pss: 50 kB\n")
	if m := openMemStat(f.paths, id, 10, 11); m.source != "" {
		t.Fatalf("source %q with no files of the sandbox process", m.source)
	}
	// A smaps_rollup with no Pss line.
	f.proc(10, "smaps_rollup", "Rss: 50 kB\n")
	if m := openMemStat(f.paths, id, 10, 0); m.source != "" {
		t.Fatalf("source %q with no Pss line", m.source)
	}
	// A nil memStat measures nothing.
	var m *memStat
	if _, ok := m.read(); ok {
		t.Fatal("a nil memStat measured")
	}
	m.close()
	// A closed memStat measures nothing.
	f.proc(10, "smaps_rollup", "Pss: 50 kB\n")
	m = openMemStat(f.paths, id, 10, 0)
	m.close()
	if _, ok := m.read(); ok {
		t.Fatal("a closed memStat measured")
	}
}

// TestOpenMemStatNoEscape checks that a link in the cgroup file system does
// not lead the open out of it.
func TestOpenMemStatNoEscape(t *testing.T) {
	const id = "0123456789ab"
	f := newFakeMem(t, "v2")
	outside := t.TempDir()
	f.write(outside, "memory.current", "1\n")
	if err := os.MkdirAll(filepath.Join(f.paths.cgroup, "sandpit"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(f.paths.cgroup, "sandpit", id)); err != nil {
		t.Fatal(err)
	}
	f.proc(10, "cgroup", "0::/sandpit/"+id+"\n")
	if m := openMemStat(f.paths, id, 10, 0); m.source != "" {
		m.close()
		t.Fatalf("source %q through a link out of the cgroup file system", m.source)
	}
}

// TestOpenMemStatLargeFile checks that a kernel file that fills the buffer
// counts as bad.
func TestOpenMemStatLargeFile(t *testing.T) {
	const id = "0123456789ab"
	f := newFakeMem(t, "")
	f.proc(10, "cgroup", "0::/sandpit/"+id+"\n")
	f.proc(10, "smaps_rollup", "Pss: 7 kB\n"+strings.Repeat("x", maxMemFile))
	if m := openMemStat(f.paths, id, 10, 0); m.source != "" {
		t.Fatalf("source %q for a file of more than %d bytes", m.source, maxMemFile)
	}
	f = newFakeMem(t, "v2")
	f.proc(10, "cgroup", strings.Repeat("1:cpu:/a\n", maxMemFile))
	f.proc(10, "smaps_rollup", "Pss: 7 kB\n")
	if m := openMemStat(f.paths, id, 10, 0); m.source != helperproto.MemorySourcePSS {
		t.Fatalf("source %q for a large cgroup file, want pss", m.source)
	}
}

// TestMemStatRealProcess measures the test process with the files of the
// host, and reads in parallel.
func TestMemStatRealProcess(t *testing.T) {
	if _, err := os.Stat("/proc/self/smaps_rollup"); err != nil {
		t.Skipf("no smaps_rollup: %v", err)
	}
	// The test process is not in a cgroup of a sandbox, so the
	// measurement is the PSS of the process.
	m := openMemStat(hostMemPaths, "0123456789ab", os.Getpid(), 0)
	defer m.close()
	if m.source != helperproto.MemorySourcePSS {
		t.Fatalf("source %q, want pss", m.source)
	}
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			for range 20 {
				if n, ok := m.read(); !ok || n < 1<<20 {
					t.Errorf("read = %d, %v; want at least 1 MiB", n, ok)
					return
				}
			}
		})
	}
	wg.Wait()
}

func TestCgroupFSType(t *testing.T) {
	if got := cgroupFSType(t.TempDir()); got != "" {
		t.Errorf("cgroupFSType of a temporary folder = %q", got)
	}
	if got := cgroupFSType(filepath.Join(t.TempDir(), "missing")); got != "" {
		t.Errorf("cgroupFSType of a missing folder = %q", got)
	}
	if got := cgroupFSType("/sys/fs/cgroup"); got != "" && got != "v1" && got != "v2" {
		t.Errorf("cgroupFSType(/sys/fs/cgroup) = %q", got)
	}
}

func FuzzParseProcCgroup(f *testing.F) {
	f.Add([]byte("0::/sandpit/0123456789ab\n"), "")
	f.Add([]byte("12:pids:/a\n4:memory,cpu:/sandpit/0123456789ab\n0::/\n"), "memory")
	f.Add([]byte("0::/a/../b\n"), "")
	f.Fuzz(func(t *testing.T, data []byte, controller string) {
		p, ok := parseProcCgroup(data, controller)
		if !ok {
			if p != "" {
				t.Fatalf("path %q with ok false", p)
			}
			return
		}
		if !strings.HasPrefix(p, "/") || path.Clean(p) != p || len(p) > maxCgroupPath || strings.ContainsAny(p, "\x00\n") {
			t.Fatalf("bad path %q", p)
		}
		if ownCgroup(p, "0123456789ab") && path.Base(p) != "0123456789ab" && !strings.HasPrefix(path.Base(p), "sandpit-0123456789ab-") {
			t.Fatalf("ownCgroup(%q) is true", p)
		}
	})
}

func FuzzParseCgroupBytes(f *testing.F) {
	f.Add([]byte("123456\n"))
	f.Add([]byte("max\n"))
	f.Add([]byte("-1"))
	f.Fuzz(func(t *testing.T, data []byte) {
		if v, ok := parseCgroupBytes(data); v < 0 || !ok && v != 0 {
			t.Fatalf("parseCgroupBytes(%q) = %d, %v", data, v, ok)
		}
	})
}

func FuzzParseMemoryStat(f *testing.F) {
	f.Add([]byte("anon 1\ninactive_file 4096\n"))
	f.Add([]byte("inactive_file \ninactive_file 5\n"))
	f.Add([]byte("total_inactive_file 7\n"))
	f.Fuzz(func(t *testing.T, data []byte) {
		if v, ok := parseMemoryStat(data, "inactive_file"); v < 0 || !ok && v != 0 {
			t.Fatalf("parseMemoryStat(%q) = %d, %v", data, v, ok)
		}
	})
}

func FuzzParsePss(f *testing.F) {
	f.Add([]byte("Rss: 9 kB\nPss: 7 kB\nPss_Anon: 5 kB\n"))
	f.Add([]byte("Pss: 9223372036854775807 kB\n"))
	f.Add([]byte("Pss:\n"))
	f.Fuzz(func(t *testing.T, data []byte) {
		v, ok := parsePss(data)
		if v < 0 || !ok && v != 0 || v%1024 != 0 {
			t.Fatalf("parsePss(%q) = %d, %v", data, v, ok)
		}
	})
}
