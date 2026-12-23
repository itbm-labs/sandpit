//go:build e2e && bench

package e2e

// The benchmarks of phase 2 measure one backend: the start of a sandbox,
// exec, file operations, the time until the guest sees a change of the
// host, the replay of host file events, and memory. docs/design/benchmark.md
// gives the method and the results. Run them with "make bench" (see
// CONTRIBUTING.md), for example:
//
//	make bench BENCH_BACKEND=gvisor BENCH_COUNT=10
//
// Each benchmark measures the part that it names itself, and reports it as
// ns/op. The other parts of an iteration (for example the removal of a
// sandbox) are not in ns/op. The file benchmarks report the time that
// fsbench measures in the guest. Each benchmark does one warm-up run in
// each test run that the results do not count. The sandboxes have 2 CPUs
// and 2 GiB of memory. The random data has a fixed seed.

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
	"runtime"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/itbm-labs/sandpit/pkg/api"
)

const (
	// benchSeed is the seed of the random data of fsbench.
	benchSeed = "20261128"
	// benchCPUs and benchMemory are the resources of each sandbox.
	benchCPUs   = "2"
	benchMemory = "2GiB"
	// benchFileSize is the file size of the sequential file benchmarks.
	benchFileSize = 256 << 20
	// benchFiles is the number of files of the tree benchmarks.
	benchFiles = 20000
	// benchSettle is the time that a new sandbox gets before the memory
	// measurement.
	benchSettle = 5 * time.Second
	// fsbenchGuest is the path of fsbench in a sandbox.
	fsbenchGuest = "/tmp/sandpit-fsbench"
	// benchWait limits each wait of the guest servers.
	benchWait = 60 * time.Second
)

// benchEnv writes the facts of the run once, before the first result: the
// backend, root or rootless, the number of CPUs, the kernel, the runsc
// version, the Sandpit version and the template. It writes them to the
// standard output as configuration lines ("key: value"). benchstat reads
// these lines and shows them with the results that follow. The go command
// writes the CPU model itself. A benchmark log (b.Log) is not used, because
// the go command shows the log of a benchmark with sub-benchmarks only with
// -v.
//
// Each benchmark calls benchEnv first. The first call is in the first run of
// the first benchmark, before the go command writes the name of a
// benchmark, so the lines do not break a result line.
func benchEnv(b *testing.B, d *Daemon) {
	benchEnvOnce.Do(func() {
		lines := [][2]string{
			{"backend", Backend()},
			{"root", strconv.FormatBool(IsRoot())},
			{"cpus", strconv.Itoa(runtime.NumCPU())},
			{"kernel", commandLine("uname", "-sr")},
		}
		if suite.runsc != "" {
			lines = append(lines, [2]string{"runsc", commandLine(suite.runsc, "--version")})
		}
		lines = append(lines, [2]string{"version", firstLine(d.Run(b, "version").Stdout)})
		ref, digest := Template(), ""
		if r := d.Run(b, "--format", "json", "template", "ls"); r.Code == 0 {
			var list []api.Template
			if json.Unmarshal([]byte(r.Stdout), &list) == nil {
				for _, tpl := range list {
					if tpl.Ref == templateCache.ref || tpl.Ref == ref {
						digest = tpl.Digest
					}
				}
			}
		}
		lines = append(lines, [2]string{"template", strings.TrimSpace(ref + " " + digest)})
		var out strings.Builder
		for _, l := range lines {
			v := strings.Join(strings.Fields(l[1]), " ")
			if v == "" {
				v = "unknown"
			}
			fmt.Fprintf(&out, "sandpit-%s: %s\n", l[0], v)
		}
		os.Stdout.WriteString(out.String())
	})
}

var benchEnvOnce sync.Once

// commandLine returns the first line of the output of a command, or the
// error.
func commandLine(name string, args ...string) string {
	out, err := exec.Command(name, args...).Output()
	if err != nil {
		return "unknown (" + err.Error() + ")"
	}
	return firstLine(string(out))
}

func firstLine(s string) string {
	line, _, _ := strings.Cut(strings.TrimSpace(s), "\n")
	return line
}

// The warm-up runs that are done.
var warmed sync.Map

// warmUp runs f once in each test run for the key.
func warmUp(key string, f func()) {
	if _, done := warmed.LoadOrStore(key, true); !done {
		f()
	}
}

// benchSandbox makes a sandbox of the shell agent for a benchmark, with
// the resources of the benchmarks, and returns it. ws is the workspace, or
// "" for a mountless sandbox. The cleanup removes it.
func benchSandbox(b *testing.B, d *Daemon, ws string, extra ...string) api.Sandbox {
	b.Helper()
	args := []string{"--name", UniqueName("bench"), "--cpus", benchCPUs, "--memory", benchMemory}
	if ws == "" {
		args = append(args, "--mode", "mountless")
	} else {
		args = append(args, ws)
	}
	return d.Create(b, "shell", append(args, extra...)...)
}

// removeBench removes a sandbox and waits until its processes are gone, so
// that the next iteration does not run at the same time.
func removeBench(b *testing.B, d *Daemon, sb api.Sandbox) {
	b.Helper()
	d.MustRun(b, "rm", "-f", sb.Id)
	if left := waitNoProcesses(d.Paths.SandboxRuntimeDir(sb.Id)+"/", processTimeout); len(left) > 0 {
		killProcesses(left)
		b.Fatalf("processes of sandbox %s were left after sandpit rm -f (now killed):\n%s", sb.Name, formatProcs(left))
	}
}

// The sandbox that BenchmarkExec, BenchmarkFiles, BenchmarkVisibility and
// BenchmarkReplay share. It runs until the end of the test run, and the
// harness removes it with the other sandboxes of the shared daemon.
var box struct {
	once sync.Once
	err  error
	// name is the sandbox name, and ws its workspace. fsbench is in the
	// sandbox at fsbenchGuest.
	name, ws string
}

// benchBox returns the shared sandbox of the benchmarks: a sandbox in
// direct mode with an empty workspace, and fsbench.
func benchBox(b *testing.B, d *Daemon) (name, ws string) {
	b.Helper()
	bin := staticProgram(b, "fsbench")
	box.once.Do(func() {
		box.err = func() error {
			dir := filepath.Join(suite.tmp, "bench-workspace")
			if err := os.Mkdir(dir, 0o755); err != nil {
				return err
			}
			real, err := filepath.EvalSymlinks(dir)
			if err != nil {
				return err
			}
			name := UniqueName("bench")
			r := d.run(RunOptions{}, "--format", "json", "create", "shell", real, "--template", Template(),
				"--name", name, "--cpus", benchCPUs, "--memory", benchMemory)
			if r.Code != 0 {
				return fmt.Errorf("create the benchmark sandbox: %s", r)
			}
			if r := d.run(RunOptions{}, "cp", bin, name+":"+fsbenchGuest); r.Code != 0 {
				return fmt.Errorf("copy fsbench: %s", r)
			}
			box.name, box.ws = name, real
			return nil
		}()
	})
	if box.err != nil {
		b.Fatal(box.err)
	}
	return box.name, box.ws
}

// The programs that hostProgram built in this run.
var hostPrograms struct {
	mu    sync.Mutex
	built map[string]string
}

// hostProgram returns a build of the program in testdata/NAME for the
// host, for the host baseline. On Linux, the static build of staticProgram
// runs on the host too. On another system, hostProgram builds the program
// with the go command, one time for each run. It skips the benchmark when
// there is no go command.
func hostProgram(b testing.TB, name string) string {
	b.Helper()
	if runtime.GOOS == "linux" {
		return staticProgram(b, name)
	}
	goTool, err := exec.LookPath("go")
	if err != nil {
		b.Skipf("the host baseline builds testdata/%s and needs the go command", name)
	}
	hostPrograms.mu.Lock()
	defer hostPrograms.mu.Unlock()
	if bin, ok := hostPrograms.built[name]; ok {
		return bin
	}
	dir := filepath.Join(suite.tmp, "programs-host")
	mkdir(b, dir)
	bin := filepath.Join(dir, name)
	build := exec.Command(goTool, "build", "-trimpath", "-o", bin, ".")
	build.Dir = filepath.Join(packageDir(), "testdata", name)
	build.Env = append(os.Environ(), "CGO_ENABLED=0")
	if out, err := build.CombinedOutput(); err != nil {
		b.Fatalf("build the test program testdata/%s for the host: %v\n%s", name, err, out)
	}
	if hostPrograms.built == nil {
		hostPrograms.built = map[string]string{}
	}
	hostPrograms.built[name] = bin
	return bin
}

// fsResult is the output of "fsbench run".
type fsResult struct {
	Op    string `json:"op"`
	NS    int64  `json:"ns"`
	Bytes int64  `json:"bytes"`
	Files int    `json:"files"`
}

// parseFSResult reads the last line of the output of "fsbench run".
func parseFSResult(out string) (fsResult, error) {
	var r fsResult
	line := strings.TrimSpace(out)
	if i := strings.LastIndexByte(line, '\n'); i >= 0 {
		line = line[i+1:]
	}
	if err := json.Unmarshal([]byte(line), &r); err != nil || r.NS <= 0 {
		return r, fmt.Errorf("bad fsbench output %q: %v", out, err)
	}
	return r, nil
}

// fsbenchArgs are the arguments of "fsbench run" for op in dir.
func fsbenchArgs(op, dir string) []string {
	return []string{"run", "-op", op, "-dir", dir, "-seed", benchSeed,
		"-size", strconv.Itoa(benchFileSize), "-files", strconv.Itoa(benchFiles)}
}

// BenchmarkStart measures the time from a request to the end of the first
// exec of true in the sandbox:
//
//   - create: sandpit create (which starts the sandbox) of a new sandbox.
//   - cold: sandpit start of a sandbox that never ran.
//   - warm: sandpit start of a stopped sandbox that ran before.
//
// The removal and the stop between two iterations are not in ns/op.
func BenchmarkStart(b *testing.B) {
	d := Shared(b)
	benchEnv(b, d)
	b.Run("create", func(b *testing.B) {
		ws := NewWorkspace(b)
		once := func() time.Duration {
			start := time.Now()
			sb := benchSandbox(b, d, ws)
			d.MustRun(b, "exec", sb.Name, "--", "true")
			took := time.Since(start)
			removeBench(b, d, sb)
			return took
		}
		warmUp("start/create", func() { once() })
		var total time.Duration
		n := 0
		for b.Loop() {
			total += once()
			n++
		}
		b.ReportMetric(float64(total.Nanoseconds())/float64(n), "ns/op")
	})
	b.Run("cold", func(b *testing.B) {
		ws := NewWorkspace(b)
		once := func() time.Duration {
			sb := benchSandbox(b, d, ws, "--no-start")
			start := time.Now()
			d.MustRun(b, "start", sb.Name)
			d.MustRun(b, "exec", sb.Name, "--", "true")
			took := time.Since(start)
			removeBench(b, d, sb)
			return took
		}
		warmUp("start/cold", func() { once() })
		var total time.Duration
		n := 0
		for b.Loop() {
			total += once()
			n++
		}
		b.ReportMetric(float64(total.Nanoseconds())/float64(n), "ns/op")
	})
	b.Run("warm", func(b *testing.B) {
		sb := benchSandbox(b, d, NewWorkspace(b))
		d.MustRun(b, "exec", sb.Name, "--", "true")
		d.MustRun(b, "stop", sb.Name)
		once := func() time.Duration {
			start := time.Now()
			d.MustRun(b, "start", sb.Name)
			d.MustRun(b, "exec", sb.Name, "--", "true")
			took := time.Since(start)
			d.MustRun(b, "stop", sb.Name)
			return took
		}
		warmUp("start/warm", func() { once() })
		var total time.Duration
		n := 0
		for b.Loop() {
			total += once()
			n++
		}
		b.ReportMetric(float64(total.Nanoseconds())/float64(n), "ns/op")
	})
}

// BenchmarkExec measures one sandpit exec of true in a running sandbox,
// from the start of the CLI to its end.
func BenchmarkExec(b *testing.B) {
	d := Shared(b)
	benchEnv(b, d)
	name, _ := benchBox(b, d)
	warmUp("exec", func() { d.MustRun(b, "exec", name, "--", "true") })
	for b.Loop() {
		d.MustRun(b, "exec", name, "--", "true")
	}
}

// BenchmarkFiles measures file operations with fsbench, in each location:
//
//   - host: a folder of the host, on the file system of the workspace. This
//     is the baseline.
//   - workspace: the workspace of the sandbox (a folder of the host).
//   - disk: /var/tmp, on the disk of the sandbox.
//   - tmp: /tmp in the sandbox.
//
// ns/op is the time that fsbench measures. seqwrite256M_fsync and seqread
// also report MB/s; untar20k, walk and rm report files/s.
func BenchmarkFiles(b *testing.B) {
	d := Shared(b)
	benchEnv(b, d)
	name, ws := benchBox(b, d)
	host := hostProgram(b, "fsbench")
	hostDir, err := os.MkdirTemp(filepath.Dir(ws), "bench-host-")
	if err != nil {
		b.Fatal(err)
	}
	b.Cleanup(func() { os.RemoveAll(hostDir) })
	ops := []struct{ name, op string }{
		{"seqwrite256M_fsync", "seqwrite"},
		{"seqread", "seqread"},
		{"untar20k", "untar"},
		{"walk", "walk"},
		{"rm", "rm"},
	}
	for _, loc := range []struct{ name, dir string }{
		{"host", hostDir},
		{"workspace", ws},
		{"disk", "/var/tmp"},
		{"tmp", "/tmp"},
	} {
		run := func(b *testing.B, args []string) fsResult {
			b.Helper()
			var out string
			if loc.name == "host" {
				cmd := exec.Command(host, args...)
				var stderr bytes.Buffer
				cmd.Stderr = &stderr
				o, err := cmd.Output()
				if err != nil {
					b.Fatalf("fsbench %s on the host: %v\n%s", strings.Join(args, " "), err, stderr.String())
				}
				out = string(o)
			} else {
				r := d.Run(b, append([]string{"exec", name, "--", fsbenchGuest}, args...)...)
				if r.Code != 0 {
					b.Fatalf("%s", r)
				}
				out = r.Stdout
			}
			res, err := parseFSResult(out)
			if err != nil {
				b.Fatal(err)
			}
			return res
		}
		b.Run(loc.name, func(b *testing.B) {
			for _, op := range ops {
				b.Run(op.name, func(b *testing.B) {
					args := fsbenchArgs(op.op, loc.dir)
					warmUp("files/"+loc.name+"/"+op.name, func() { run(b, args) })
					var ns, bytes, files int64
					n := 0
					for b.Loop() {
						r := run(b, args)
						ns += r.NS
						bytes += r.Bytes
						files += int64(r.Files)
						n++
					}
					b.ReportMetric(float64(ns)/float64(n), "ns/op")
					switch op.op {
					case "seqwrite", "seqread":
						b.ReportMetric(float64(bytes)/1e6/(float64(ns)/1e9), "MB/s")
					case "untar", "walk":
						b.ReportMetric(float64(files)/(float64(ns)/1e9), "files/s")
					case "rm":
						b.ReportMetric(float64(benchFiles*n)/(float64(ns)/1e9), "files/s")
					}
				})
			}
		})
	}
}

// guestServer is "fsbench stat-server" or "fsbench inotify-server" in a
// sandbox, with its input and output.
type guestServer struct {
	cmd    *exec.Cmd
	in     io.WriteCloser
	lines  chan string
	stderr *bytes.Buffer
}

// startGuestServer starts fsbench with args in the sandbox, with sandpit
// exec -i. The cleanup ends it.
func startGuestServer(b *testing.B, d *Daemon, sandbox string, args ...string) *guestServer {
	b.Helper()
	cmd := d.Command(b.Context(), append([]string{"exec", "-i", sandbox, "--", fsbenchGuest}, args...)...)
	in, err := cmd.StdinPipe()
	if err != nil {
		b.Fatal(err)
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		b.Fatal(err)
	}
	s := &guestServer{cmd: cmd, in: in, lines: make(chan string, 16), stderr: &bytes.Buffer{}}
	cmd.Stderr = s.stderr
	cmd.WaitDelay = 5 * time.Second
	if err := cmd.Start(); err != nil {
		b.Fatal(err)
	}
	go func() {
		defer close(s.lines)
		sc := bufio.NewScanner(out)
		for sc.Scan() {
			s.lines <- sc.Text()
		}
	}()
	b.Cleanup(func() {
		in.Close()
		done := make(chan struct{})
		go func() {
			_ = cmd.Wait()
			close(done)
		}()
		select {
		case <-done:
		case <-time.After(10 * time.Second):
			_ = cmd.Process.Kill()
			<-done
		}
	})
	return s
}

// ask sends a file name to the server and waits for its "wait" line.
func (s *guestServer) ask(name string) error {
	if _, err := io.WriteString(s.in, name+"\n"); err != nil {
		return err
	}
	return s.expect("wait " + name)
}

// expect waits for the next line of the server, and checks that it starts
// with want.
func (s *guestServer) expect(want string) error {
	select {
	case line, ok := <-s.lines:
		if !ok {
			return fmt.Errorf("fsbench stopped before %q: %s", want, s.stderr.String())
		}
		if !strings.HasPrefix(line, want) {
			return fmt.Errorf("fsbench wrote %q, want %q", line, want)
		}
		return nil
	case <-time.After(benchWait):
		return fmt.Errorf("fsbench did not write %q in %v", want, benchWait)
	}
}

// latency makes the file NAME in the host folder dir after the server is
// ready, and returns the time until the server writes the line want for
// it. It removes the file at the end.
func (s *guestServer) latency(dir, name, want string) (time.Duration, error) {
	if err := s.ask(name); err != nil {
		return 0, err
	}
	p := filepath.Join(dir, name)
	start := time.Now()
	if err := os.WriteFile(p, []byte("sandpit benchmark\n"), 0o644); err != nil {
		return 0, err
	}
	err := s.expect(want + " " + name)
	took := time.Since(start)
	_ = os.Remove(p)
	return took, err
}

// benchLatency measures the time from a write of a new file in the folder
// sub of the workspace of the shared sandbox, on the host, to the line want
// of the fsbench server cmd in the sandbox.
func benchLatency(b *testing.B, sub, cmd, want string) {
	d := Shared(b)
	benchEnv(b, d)
	name, ws := benchBox(b, d)
	dir := filepath.Join(ws, sub)
	mkdir(b, dir)
	Poll(b, benchWait, "the guest sees "+dir, func() error {
		if r := d.Exec(b, name, "test", "-d", dir); r.Code != 0 {
			return errors.New(r.String())
		}
		return nil
	})
	s := startGuestServer(b, d, name, cmd, dir)
	i := 0
	next := func() string {
		i++
		return fmt.Sprintf("f%06d", i)
	}
	warmUp(sub, func() {
		if _, err := s.latency(dir, next(), want); err != nil {
			b.Fatal(err)
		}
	})
	var total time.Duration
	n := 0
	for b.Loop() {
		took, err := s.latency(dir, next(), want)
		if err != nil {
			b.Fatal(err)
		}
		total += took
		n++
	}
	b.ReportMetric(float64(total.Nanoseconds())/float64(n), "ns/op")
}

// BenchmarkVisibility measures the time from a write of a new file in the
// workspace on the host to the first lstat in the guest that finds it. The
// guest calls lstat each millisecond. ns/op also has the time of one line
// from the guest to the host.
func BenchmarkVisibility(b *testing.B) {
	benchLatency(b, "visibility", "stat-server", "seen")
}

// BenchmarkReplay measures the time from a write of a new file in the
// workspace on the host to the first inotify event of the file in the
// guest. The guest gets the event from the replay of the daemon. ns/op also
// has the time of one line from the guest to the host.
func BenchmarkReplay(b *testing.B) {
	benchLatency(b, "replay", "inotify-server", "event")
}

// BenchmarkMemory measures memory in a new sandbox, after benchSettle:
//
//   - idle: the sandbox runs only its agent session.
//   - afterFiles: fsbench wrote a file of 256 MiB and a tree of 20,000
//     files on the disk of the sandbox, and the files stay.
//   - docker: the Docker Engine runs, with one container that sleeps.
//
// host-MiB is memory_usage_bytes of the API: the memory that the sandbox
// uses on the host. guest-avail-MiB is MemAvailable in the guest. The
// benchmark log tells how the helper measures the memory. ns/op is not
// reported.
func BenchmarkMemory(b *testing.B) {
	d := Shared(b)
	benchEnv(b, d)
	b.Run("idle", func(b *testing.B) {
		sb := benchSandbox(b, d, NewWorkspace(b))
		benchMeasureMemory(b, d, sb)
	})
	b.Run("afterFiles", func(b *testing.B) {
		bin := staticProgram(b, "fsbench")
		sb := benchSandbox(b, d, NewWorkspace(b))
		d.MustRun(b, "cp", bin, sb.Name+":"+fsbenchGuest)
		for _, op := range []string{"seqwrite", "untar"} {
			if r := d.Exec(b, sb.Name, append([]string{fsbenchGuest}, append(fsbenchArgs(op, "/var/tmp"), "-keep")...)...); r.Code != 0 {
				b.Fatalf("%s", r)
			}
		}
		benchMeasureMemory(b, d, sb)
	})
	b.Run("docker", func(b *testing.B) {
		tpl := DockerTemplate()
		d.PullTemplateRef(b, tpl)
		sb := benchSandbox(b, d, NewWorkspace(b), "--template", tpl)
		if r := d.Exec(b, sb.Name, "sh", "-c", makeImageScript+"docker run -d --name idle "+dockerImage+" sleep 3600\n"); r.Code != 0 {
			b.Fatalf("%s", r)
		}
		benchMeasureMemory(b, d, sb)
	})
}

// benchMeasureMemory waits benchSettle, then measures the memory of the
// sandbox until the loop ends, and reports the means.
func benchMeasureMemory(b *testing.B, d *Daemon, sb api.Sandbox) {
	b.Helper()
	time.Sleep(benchSettle)
	b.Logf("sandbox %s: %s", sb.Name, helperMemorySource(d, sb.Id))
	var host, avail float64
	nHost, nAvail := 0, 0
	for b.Loop() {
		got := d.Inspect(b, sb.Id)
		if got.MemoryUsageBytes != nil {
			host += float64(*got.MemoryUsageBytes)
			nHost++
		}
		r := d.Exec(b, sb.Name, "cat", "/proc/meminfo")
		if r.Code != 0 {
			b.Fatalf("%s", r)
		}
		v, err := memAvailable(r.Stdout)
		if err != nil {
			b.Fatal(err)
		}
		avail += float64(v)
		nAvail++
	}
	b.ReportMetric(0, "ns/op")
	if nHost > 0 {
		b.ReportMetric(host/float64(nHost)/(1<<20), "host-MiB")
	} else {
		b.Log("the daemon does not report memory_usage_bytes for this sandbox")
	}
	b.ReportMetric(avail/float64(nAvail)/(1<<20), "guest-avail-MiB")
}

// memAvailable returns MemAvailable of a /proc/meminfo text, in bytes.
func memAvailable(meminfo string) (int64, error) {
	for line := range strings.Lines(meminfo) {
		rest, ok := strings.CutPrefix(line, "MemAvailable:")
		if !ok {
			continue
		}
		f := strings.Fields(rest)
		if len(f) != 2 || f[1] != "kB" {
			break
		}
		kb, err := strconv.ParseInt(f[0], 10, 64)
		if err != nil || kb < 0 {
			break
		}
		return kb << 10, nil
	}
	return 0, fmt.Errorf("no MemAvailable line in %q", meminfo)
}
