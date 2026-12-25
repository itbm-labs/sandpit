//go:build e2e && bench

package e2e

// The benchmarks measure one backend: the start, the stop and the removal
// of a sandbox, exec and its output, file operations, the time until the
// guest sees a change of the host, the replay of host file events, new
// connections, downloads and uploads, the import of an image, and memory.
// docs/design/benchmark.md gives the method and the results. Run them with
// "make bench" (see docs/dev/testing.md), for example:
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
	"archive/tar"
	"bufio"
	"bytes"
	"compress/gzip"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/go-containerregistry/pkg/name"
	v1 "github.com/google/go-containerregistry/pkg/v1"
	"github.com/google/go-containerregistry/pkg/v1/empty"
	"github.com/google/go-containerregistry/pkg/v1/mutate"
	"github.com/google/go-containerregistry/pkg/v1/tarball"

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
//   - base: the same as create, with the base template that users get. The
//     other ones use a small template, which hides work of the start that
//     grows with the image. It has no warm-up, because a user also waits for
//     the first start. The pull is not in ns/op.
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
	b.Run("base", func(b *testing.B) {
		tpl := BaseTemplate()
		d.PullTemplateRef(b, tpl)
		ws := NewWorkspace(b)
		var total time.Duration
		n := 0
		for b.Loop() {
			start := time.Now()
			sb := benchSandbox(b, d, ws, "--template", tpl)
			d.MustRun(b, "exec", sb.Name, "--", "true")
			total += time.Since(start)
			n++
			removeBench(b, d, sb)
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

// benchGitWorkspace returns a workspace with an empty Git repository, so that
// the Git guard has work at the end of the sandbox.
func benchGitWorkspace(b *testing.B) string {
	b.Helper()
	ws := NewWorkspace(b)
	for _, dir := range []string{"hooks", "objects", "refs/heads"} {
		if err := os.MkdirAll(filepath.Join(ws, ".git", dir), 0o755); err != nil {
			b.Fatal(err)
		}
	}
	for name, text := range map[string]string{"HEAD": "ref: refs/heads/main\n", "config": "[core]\n\trepositoryformatversion = 0\n"} {
		if err := os.WriteFile(filepath.Join(ws, ".git", name), []byte(text), 0o644); err != nil {
			b.Fatal(err)
		}
	}
	return ws
}

// BenchmarkStop measures the end of a sandbox with a Git repository as its
// workspace, from the start of the CLI to its end:
//
//   - stop: sandpit stop of a running sandbox.
//   - rm: sandpit rm -f of a running sandbox.
//   - rmStopped: sandpit rm of a stopped sandbox.
//
// The start and the create before each of them are not in ns/op.
func BenchmarkStop(b *testing.B) {
	d := Shared(b)
	benchEnv(b, d)
	ws := benchGitWorkspace(b)
	timed := func(b *testing.B, args ...string) time.Duration {
		start := time.Now()
		d.MustRun(b, args...)
		return time.Since(start)
	}
	run := func(b *testing.B, name string, once func() time.Duration) {
		warmUp("stop/"+name, func() { once() })
		var total time.Duration
		n := 0
		for b.Loop() {
			total += once()
			n++
		}
		b.ReportMetric(float64(total.Nanoseconds())/float64(n), "ns/op")
	}
	b.Run("stop", func(b *testing.B) {
		sb := benchSandbox(b, d, ws)
		d.MustRun(b, "stop", sb.Name)
		run(b, "stop", func() time.Duration {
			d.MustRun(b, "start", sb.Name)
			d.MustRun(b, "exec", sb.Name, "--", "true")
			return timed(b, "stop", sb.Name)
		})
	})
	b.Run("rm", func(b *testing.B) {
		run(b, "rm", func() time.Duration {
			sb := benchSandbox(b, d, ws)
			d.MustRun(b, "exec", sb.Name, "--", "true")
			return timed(b, "rm", "-f", sb.Name)
		})
	})
	b.Run("rmStopped", func(b *testing.B) {
		run(b, "rmStopped", func() time.Duration {
			sb := benchSandbox(b, d, ws)
			d.MustRun(b, "exec", sb.Name, "--", "true")
			d.MustRun(b, "stop", sb.Name)
			return timed(b, "rm", "-f", sb.Name)
		})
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

// The lines of BenchmarkOutput. A terminal in the guest is much slower than a
// pipe.
const (
	benchPipeLines = 500000
	benchTTYLines  = 5000
)

// BenchmarkOutput measures a command that writes many short lines (seq), from
// the start of the CLI to its end:
//
//   - pipe: sandpit exec with no terminal.
//   - tty: sandpit exec -it in a terminal.
func BenchmarkOutput(b *testing.B) {
	d := Shared(b)
	benchEnv(b, d)
	name, _ := benchBox(b, d)
	run := func(b *testing.B, lines int, once func(last string)) {
		last := strconv.Itoa(lines)
		warmUp("output/"+last, func() { once(last) })
		n := 0
		for b.Loop() {
			once(last)
			n++
		}
		b.ReportMetric(float64(n)*float64(lines)/b.Elapsed().Seconds(), "lines/s")
	}
	b.Run("pipe", func(b *testing.B) {
		run(b, benchPipeLines, func(last string) {
			r := d.MustRun(b, "exec", name, "--", "seq", "1", last)
			if !strings.HasSuffix(r.Stdout, "\n"+last+"\n") {
				b.Fatalf("the output does not end with %s", last)
			}
		})
	})
	b.Run("tty", func(b *testing.B) {
		run(b, benchTTYLines, func(last string) {
			tm := d.StartTerm(b, "exec", "-it", name, "--", "seq", "1", last)
			if code := tm.Wait(5 * time.Minute); code != 0 {
				b.Fatalf("exec -it: exit code %d", code)
			}
			if out := tm.Output(); !strings.Contains(out, "\n"+last+"\r\n") {
				b.Fatalf("the output does not have the line %s", last)
			}
		})
	})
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

const (
	// benchImportData is the size of the large files of the image of
	// BenchmarkImport. The data is random, so it does not compress.
	benchImportData = 64 << 20
	// benchImportFiles is the number of the small files of the image.
	benchImportFiles = 10000
)

// benchLayer makes an image layer: large files of data bytes in all, and
// small files of 100 bytes. The content comes from seed.
func benchLayer(b *testing.B, dir string, seed uint64, data, small int) v1.Layer {
	b.Helper()
	rnd := rand.NewChaCha8([32]byte{})
	rnd.Seed([32]byte(binary.LittleEndian.AppendUint64(make([]byte, 24), seed)))
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	add := func(name string, size int) {
		content := make([]byte, size)
		_, _ = rnd.Read(content)
		err := tw.WriteHeader(&tar.Header{Name: dir + "/" + name, Typeflag: tar.TypeReg, Mode: 0o644, Size: int64(size)})
		if err == nil {
			_, err = tw.Write(content)
		}
		if err != nil {
			b.Fatal(err)
		}
	}
	const large = 4 << 20
	for i := range data / large {
		add(fmt.Sprintf("large/%03d", i), large)
	}
	for i := range small {
		add(fmt.Sprintf("small/%03d/%05d", i/100, i), 100)
	}
	if err := tw.Close(); err != nil {
		b.Fatal(err)
	}
	l, err := tarball.LayerFromOpener(func() (io.ReadCloser, error) { return io.NopCloser(bytes.NewReader(buf.Bytes())), nil },
		tarball.WithCompressionLevel(gzip.BestSpeed))
	if err != nil {
		b.Fatal(err)
	}
	return l
}

// BenchmarkImport measures sandpit template pull of an image in a file (the
// form of docker save), from the start of the CLI to its end:
//
//   - base: an image with 64 MiB of large files and 10,000 small files.
//   - derived: an image that adds a layer of 100 small files to a base image
//     that the daemon has, as a build of an own template does.
//
// Each iteration has new data, so that the daemon cannot use the layers of an
// earlier iteration. No outside registry is in the results.
func BenchmarkImport(b *testing.B) {
	d := Shared(b)
	benchEnv(b, d)
	seed := uint64(1)
	base := func(b *testing.B) v1.Image {
		seed++
		img, err := mutate.AppendLayers(empty.Image,
			benchLayer(b, "data", seed, benchImportData, 0), benchLayer(b, "tree", seed, 0, benchImportFiles))
		if err != nil {
			b.Fatal(err)
		}
		cfg, err := img.ConfigFile()
		if err != nil {
			b.Fatal(err)
		}
		cfg = cfg.DeepCopy()
		cfg.OS, cfg.Architecture = "linux", runtime.GOARCH
		if img, err = mutate.ConfigFile(img, cfg); err != nil {
			b.Fatal(err)
		}
		return img
	}
	// pull writes img to a file and imports it. It returns the time of the
	// import.
	pull := func(b *testing.B, ref string, img v1.Image) time.Duration {
		tag, err := name.NewTag(ref)
		if err != nil {
			b.Fatal(err)
		}
		file := filepath.Join(b.TempDir(), "image.tar")
		if err := tarball.WriteToFile(file, tag, img); err != nil {
			b.Fatal(err)
		}
		defer os.Remove(file)
		start := time.Now()
		d.MustRun(b, "template", "pull", "docker-archive:"+file)
		return time.Since(start)
	}
	run := func(b *testing.B, key string, once func() time.Duration) {
		warmUp("import/"+key, func() { once() })
		var total time.Duration
		n := 0
		for b.Loop() {
			total += once()
			n++
		}
		b.ReportMetric(float64(total.Nanoseconds())/float64(n), "ns/op")
	}
	const baseRef, derivedRef = "sandpit-bench-base:1", "sandpit-bench-derived:1"
	b.Run("base", func(b *testing.B) {
		run(b, "base", func() time.Duration {
			took := pull(b, baseRef, base(b))
			d.MustRun(b, "template", "rm", baseRef)
			return took
		})
	})
	b.Run("derived", func(b *testing.B) {
		img := base(b)
		pull(b, baseRef, img)
		defer d.MustRun(b, "template", "rm", baseRef)
		run(b, "derived", func() time.Duration {
			seed++
			derived, err := mutate.AppendLayers(img, benchLayer(b, "own", seed, 0, 100))
			if err != nil {
				b.Fatal(err)
			}
			took := pull(b, derivedRef, derived)
			d.MustRun(b, "template", "rm", derivedRef)
			return took
		})
	})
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

const (
	// netbenchGuest is the path of netbench in a sandbox.
	netbenchGuest = "/tmp/sandpit-netbench"
	// benchTransfer is the number of bytes of one download or upload.
	benchTransfer = 128 << 20
	// benchConns and benchConnsAtOnce are the connections of
	// BenchmarkConnections. gVisor takes the source ports at random, so 500
	// connections in a minute use some ports again.
	benchConns       = 500
	benchConnsAtOnce = 20
	// benchHostName is the name of the host in a guest (netconf.HostName).
	benchHostName = "host.sandpit.internal"
)

// benchNet is the daemon, the sandbox and the servers of the network
// benchmarks. All servers run in the test process, so no outside server is
// in the results.
type benchNet struct {
	d    *Daemon
	name string
	// raw is the address of benchRawServer in the guest, and plain is the
	// URL of an HTTP server. Both are services of the host.
	raw, plain string
	// tls and intercepted are the URLs of the TLS server of a FakeNet, behind
	// its proxy. The gateway sends the TLS stream of tls on as it is. It
	// decrypts intercepted, because an HTTP rule names the host.
	tls, intercepted string
}

// newBenchNet starts the servers, a daemon that uses them, and a sandbox
// with netbench and the rules for the servers.
func newBenchNet(b *testing.B) *benchNet {
	b.Helper()
	const tlsHost, interceptedHost = "example.com", "example.net"
	bin := staticProgram(b, "netbench")
	f := NewFakeNet(b)
	f.Handle(tlsHost, http.HandlerFunc(serveTransfer))
	f.Handle(interceptedHost, http.HandlerFunc(serveTransfer))
	raw, plain := benchRawServer(b), benchHTTPServer(b)
	n := &benchNet{
		d:           NewDaemon(b, WithSettings(f.Settings())),
		raw:         net.JoinHostPort(benchHostName, raw),
		plain:       "http://" + net.JoinHostPort(benchHostName, plain) + "/data",
		tls:         "https://" + tlsHost + "/data",
		intercepted: "https://" + interceptedHost + "/data",
	}
	benchEnv(b, n.d)
	n.name = benchSandbox(b, n.d, "").Name
	n.d.MustRun(b, "cp", bin, n.name+":"+netbenchGuest)
	for _, dst := range []string{n.raw, net.JoinHostPort(benchHostName, plain), tlsHost, interceptedHost} {
		n.d.addRule(b, "allow", "network", dst, "--sandbox", n.name)
	}
	n.d.addRule(b, "allow", "http", interceptedHost, "--path", "/**", "--sandbox", n.name)
	return n
}

// benchRawServer starts a TCP server on the host. It reads one line from
// each connection, answers one line and closes the connection. It returns
// the port.
func benchRawServer(b *testing.B) string {
	b.Helper()
	ln, port := benchListen(b)
	b.Cleanup(func() { ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				defer c.Close()
				_ = c.SetDeadline(time.Now().Add(benchWait))
				if _, err := bufio.NewReader(c).ReadString('\n'); err == nil {
					_, _ = io.WriteString(c, "ok\n")
				}
			}()
		}
	}()
	return port
}

// benchHTTPServer starts a plain HTTP server on the host with
// serveTransfer, and returns the port.
func benchHTTPServer(b *testing.B) string {
	b.Helper()
	ln, port := benchListen(b)
	srv := &http.Server{ReadHeaderTimeout: benchWait, Handler: http.HandlerFunc(serveTransfer)}
	go func() { _ = srv.Serve(ln) }()
	b.Cleanup(func() { _ = srv.Close() })
	return port
}

// benchListen opens a TCP port on the loopback address of the host.
func benchListen(b *testing.B) (net.Listener, string) {
	b.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		b.Fatal(err)
	}
	_, port, err := net.SplitHostPort(ln.Addr().String())
	if err != nil {
		b.Fatal(err)
	}
	return ln, port
}

// serveTransfer is the server of BenchmarkTransfer. A GET gives
// benchTransfer zero bytes, and a POST reads the whole body.
func serveTransfer(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodPost {
		_, _ = io.Copy(io.Discard, r.Body)
		return
	}
	block := make([]byte, 64<<10)
	w.Header().Set("Content-Length", strconv.Itoa(benchTransfer))
	for left := benchTransfer; left > 0; left -= len(block) {
		if _, err := w.Write(block); err != nil {
			return
		}
	}
}

// netResult is the output of netbench.
type netResult struct {
	NS    int64 `json:"ns"`
	Bytes int64 `json:"bytes"`
	Conns int   `json:"conns"`
	P50   int64 `json:"p50_ns"`
	P99   int64 `json:"p99_ns"`
	Max   int64 `json:"max_ns"`
}

// run runs netbench in the sandbox.
func (n *benchNet) run(b *testing.B, args ...string) netResult {
	b.Helper()
	r := n.d.Exec(b, n.name, append([]string{netbenchGuest}, args...)...)
	if r.Code != 0 {
		b.Fatalf("%s", r)
	}
	var res netResult
	if err := json.Unmarshal([]byte(r.Stdout), &res); err != nil || res.NS <= 0 {
		b.Fatalf("bad netbench output %q: %v", r.Stdout, err)
	}
	return res
}

// BenchmarkConnections measures 500 new TCP connections from the guest to a
// server on the host, 20 at the same time. The server closes each
// connection first. ns/op is the time of all connections. p50-ms, p99-ms
// and max-ms are the times of one connection; max-ms is the largest time of
// all iterations. A connection that has to wait for its source port shows
// in max-ms.
func BenchmarkConnections(b *testing.B) {
	n := newBenchNet(b)
	args := []string{"conns", "-addr", n.raw, "-n", strconv.Itoa(benchConns), "-c", strconv.Itoa(benchConnsAtOnce)}
	warmUp("connections", func() { n.run(b, "conns", "-addr", n.raw, "-n", "20") })
	var ns, p50, p99, longest int64
	count := 0
	for b.Loop() {
		r := n.run(b, args...)
		ns, p50, p99, longest = ns+r.NS, p50+r.P50, p99+r.P99, max(longest, r.Max)
		count++
	}
	ms := func(ns int64) float64 { return float64(ns) / 1e6 }
	b.ReportMetric(float64(ns)/float64(count), "ns/op")
	b.ReportMetric(ms(p50)/float64(count), "p50-ms")
	b.ReportMetric(ms(p99)/float64(count), "p99-ms")
	b.ReportMetric(ms(longest), "max-ms")
}

// BenchmarkTransfer measures one HTTP/1.1 transfer of 128 MiB between the
// guest and a server on the host, on the transparent path of the gateway:
//
//   - download, upload: plain HTTP to a host with no HTTP rule. The gateway
//     copies the bytes.
//   - downloadTLS: HTTPS that the gateway sends on as it is.
//   - downloadIntercepted: HTTPS that the gateway decrypts, because the host
//     has an HTTP rule.
//
// The two HTTPS transfers go through the upstream proxy of a FakeNet.
//
// ns/op is the time that netbench measures.
func BenchmarkTransfer(b *testing.B) {
	n := newBenchNet(b)
	for _, bm := range []struct{ name, cmd, url string }{
		{"download", "get", n.plain},
		{"downloadTLS", "get", n.tls},
		{"downloadIntercepted", "get", n.intercepted},
		{"upload", "put", n.plain},
	} {
		b.Run(bm.name, func(b *testing.B) {
			args := []string{bm.cmd, "-url", bm.url}
			if bm.cmd == "put" {
				args = append(args, "-size", strconv.Itoa(benchTransfer))
			}
			warmUp("transfer/"+bm.name, func() { n.run(b, args...) })
			var ns, bytes int64
			count := 0
			for b.Loop() {
				r := n.run(b, args...)
				if r.Bytes != benchTransfer {
					b.Fatalf("%s moved %d bytes, want %d", bm.name, r.Bytes, benchTransfer)
				}
				ns, bytes = ns+r.NS, bytes+r.Bytes
				count++
			}
			b.ReportMetric(float64(ns)/float64(count), "ns/op")
			b.ReportMetric(float64(bytes)/1e6/(float64(ns)/1e9), "MB/s")
		})
	}
}
