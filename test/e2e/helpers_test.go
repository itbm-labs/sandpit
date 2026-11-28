//go:build e2e

package e2e

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/creack/pty"
	"github.com/google/go-containerregistry/pkg/name"
	v1 "github.com/google/go-containerregistry/pkg/v1"
	"github.com/google/go-containerregistry/pkg/v1/layout"
	"github.com/google/go-containerregistry/pkg/v1/tarball"

	"github.com/itbm/sandpit/pkg/api"
)

// The shared daemon.
var shared struct {
	once sync.Once
	d    *Daemon
	err  error
}

// Shared returns the daemon that the tests share, and starts it at the
// first call. The test template is on it. When the test fails, the cleanup
// writes the daemon log of the test time to the test log. Tests that use
// the shared daemon must not stop or restart it; make a daemon with
// NewDaemon for that. Use UniqueName for the sandbox names, so that tests
// can run in parallel.
func Shared(t testing.TB) *Daemon {
	t.Helper()
	requireSuite(t)
	shared.once.Do(func() {
		d, err := newDaemon("shared")
		if err == nil {
			err = d.start()
		}
		if err == nil {
			err = d.PullTemplateErr()
		}
		shared.d, shared.err = d, err
	})
	if shared.err != nil {
		t.Fatalf("the shared daemon: %v", shared.err)
	}
	d := shared.d
	if !d.Running() {
		t.Logf("the shared daemon does not run (an earlier test stopped it); it starts again")
		d.Start(t)
	}
	from := d.logSize()
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("log of the shared daemon during the test (%s):\n%s", d.LogPath, d.logTail(from))
		}
	})
	return d
}

// stopShared removes the sandboxes of the shared daemon and stops it.
func stopShared(failed bool) error {
	d := shared.d
	if d == nil {
		return nil
	}
	err := d.shutdown()
	if err != nil {
		fmt.Fprintf(os.Stderr, "e2e: end of the log of the shared daemon (%s):\n%s\n", d.LogPath, d.logTail(d.logSize()-64<<10))
	}
	d.removeFolders(func(format string, args ...any) {
		fmt.Fprintf(os.Stderr, "e2e: "+format+"\n", args...)
	})
	return err
}

// The test template, as an archive after the first pull of the run.
var templateCache struct {
	mu sync.Mutex
	// archive is a docker save archive of the template, or empty.
	archive string
	// ref is the reference that the daemon recorded for the template.
	ref string
}

// PullTemplate makes sure that the daemon has the test template
// (SANDPIT_E2E_TEMPLATE). NewDaemon and Shared call it. The first pull of
// the run comes from the registry; the harness then writes the image to a
// docker save archive, and the other daemons import the archive.
func (d *Daemon) PullTemplate(t testing.TB) {
	t.Helper()
	if err := d.PullTemplateErr(); err != nil {
		t.Fatalf("daemon %s: %v", d.Name, err)
	}
}

// PullTemplateErr is PullTemplate with an error result.
func (d *Daemon) PullTemplateErr() error {
	if d.noPull {
		return nil
	}
	d.pullOnce.Do(func() { d.pullErr = d.pullTemplate() })
	return d.pullErr
}

func (d *Daemon) pullTemplate() error {
	ref := suite.template
	if strings.HasPrefix(ref, "oci-layout:") || strings.HasPrefix(ref, "docker-archive:") {
		if r := d.run(RunOptions{Timeout: 5 * time.Minute}, "template", "pull", ref); r.Code != 0 {
			return fmt.Errorf("import the template %s: %s", ref, r)
		}
		return nil
	}
	templateCache.mu.Lock()
	defer templateCache.mu.Unlock()
	if templateCache.archive != "" {
		r := d.run(RunOptions{Timeout: 5 * time.Minute}, "--format", "json", "template", "pull", "docker-archive:"+templateCache.archive)
		if r.Code != 0 {
			return fmt.Errorf("import the template archive: %s", r)
		}
		var tpl api.Template
		if err := json.Unmarshal([]byte(r.Stdout), &tpl); err != nil {
			return fmt.Errorf("read the output of template pull: %v\n%s", err, r)
		}
		if tpl.Ref != templateCache.ref {
			return fmt.Errorf("the template archive gave the reference %q, not %q", tpl.Ref, templateCache.ref)
		}
		return nil
	}
	var r Result
	for attempt := 1; attempt <= 3; attempt++ {
		r = d.run(RunOptions{Timeout: 5 * time.Minute}, "--format", "json", "template", "pull", ref)
		if r.Code == 0 {
			break
		}
		time.Sleep(time.Duration(attempt) * 3 * time.Second)
	}
	if r.Code != 0 {
		return fmt.Errorf("pull the template %s: %s", ref, r)
	}
	var tpl api.Template
	if err := json.Unmarshal([]byte(r.Stdout), &tpl); err != nil {
		return fmt.Errorf("read the output of template pull: %v\n%s", err, r)
	}
	archive := filepath.Join(suite.tmp, "template.tar")
	if err := writeArchive(filepath.Join(d.Paths.TemplatesDir(), "layout"), tpl, archive); err != nil {
		// Not a failure: the next daemons pull from the registry again.
		fmt.Fprintf(os.Stderr, "e2e: cannot write an archive of the template, so each daemon pulls %s: %v\n", ref, err)
		return nil
	}
	templateCache.archive, templateCache.ref = archive, tpl.Ref
	return nil
}

// writeArchive writes the template image from the OCI layout of a daemon
// (see docs/design/internals.md) to a docker save archive.
func writeArchive(layoutDir string, tpl api.Template, dst string) error {
	p, err := layout.FromPath(layoutDir)
	if err != nil {
		return err
	}
	h, err := v1.NewHash(tpl.Digest)
	if err != nil {
		return err
	}
	img, err := p.Image(h)
	if err != nil {
		return err
	}
	tag, err := name.NewTag(tpl.Ref)
	if err != nil {
		return err
	}
	tmp := dst + ".tmp"
	if err := tarball.WriteToFile(tmp, tag, img); err != nil {
		os.Remove(tmp)
		return err
	}
	return os.Rename(tmp, dst)
}

// Template returns the template reference of the test sandboxes.
func Template() string { return suite.template }

// IsRoot tells if the tests run as root. Rootless daemons have no CPU,
// memory or PID limits on this host, so do not test limits when it is
// false.
func IsRoot() bool { return suite.root }

// Poll calls check until it returns nil, or fails the test with the last
// error when the timeout passes. The wait between two calls grows from
// 20 ms to 500 ms.
func Poll(t testing.TB, timeout time.Duration, what string, check func() error) {
	t.Helper()
	if err := PollErr(timeout, check); err != nil {
		t.Fatalf("%s: still not true after %v: %v", what, timeout, err)
	}
}

// PollErr is Poll with an error result.
func PollErr(timeout time.Duration, check func() error) error {
	deadline := time.Now().Add(timeout)
	delay := 20 * time.Millisecond
	for {
		err := check()
		if err == nil {
			return nil
		}
		if time.Now().After(deadline) {
			return err
		}
		time.Sleep(delay)
		delay = min(2*delay, 500*time.Millisecond)
	}
}

// UniqueName returns a sandbox name: prefix, a hyphen and 6 random hex
// digits.
func UniqueName(prefix string) string {
	var b [3]byte
	_, _ = rand.Read(b[:])
	return prefix + "-" + hex.EncodeToString(b[:])
}

// NewWorkspace makes an empty folder for a workspace and returns its real
// path (with no symbolic links). The cleanup removes it. Files of guest
// root in a rootless sandbox can belong to a subordinate ID, so a removal
// error is only logged.
func NewWorkspace(t testing.TB) string {
	t.Helper()
	dir, err := os.MkdirTemp("", "sandpit-e2e-ws-")
	if err != nil {
		t.Fatal(err)
	}
	// The mode of a usual project folder.
	if err := os.Chmod(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := removeTree(dir); err != nil {
			t.Logf("cannot remove the workspace %s: %v", dir, err)
		}
	})
	real, err := filepath.EvalSymlinks(dir)
	if err != nil {
		t.Fatal(err)
	}
	return real
}

// Create runs "sandpit create AGENT ARGS..." with --template (unless ARGS
// has one) and --format json, and returns the new sandbox. ARGS can hold
// the workspace path, flags such as --name, and "-- AGENT_ARGS". The
// cleanup removes the sandbox with "sandpit rm -f" and checks that no
// process of the sandbox is left.
func (d *Daemon) Create(t testing.TB, agent string, args ...string) api.Sandbox {
	t.Helper()
	full := []string{"--format", "json", "create", agent}
	if !slices.ContainsFunc(args, func(a string) bool { return a == "--template" || strings.HasPrefix(a, "--template=") }) {
		full = append(full, "--template", suite.template)
	}
	full = append(full, args...)
	r := d.Run(t, full...)
	if r.Code != 0 {
		t.Fatalf("create a sandbox: %s", r)
	}
	var sb api.Sandbox
	if err := json.Unmarshal([]byte(r.Stdout), &sb); err != nil || sb.Id == "" {
		t.Fatalf("read the output of create: %v\n%s", err, r)
	}
	d.CleanupSandbox(t, sb.Id)
	return sb
}

// CreateShell makes a sandbox of the shell agent with the workspace ws,
// and a unique name with the prefix "sh". An empty ws makes a mountless
// sandbox. extra has more create flags.
func (d *Daemon) CreateShell(t testing.TB, ws string, extra ...string) api.Sandbox {
	t.Helper()
	args := []string{"--name", UniqueName("sh")}
	if ws == "" {
		args = append(args, "--mode", "mountless")
	} else {
		args = append(args, ws)
	}
	return d.Create(t, "shell", append(args, extra...)...)
}

// CleanupSandbox removes the sandbox (an ID or a name) at the end of the
// test, and checks that no process of the sandbox is left. Create calls it.
// When the daemon does not run then, the cleanup of the daemon removes the
// sandbox.
func (d *Daemon) CleanupSandbox(t testing.TB, id string) {
	t.Cleanup(func() {
		if !d.Running() {
			return
		}
		sb, err := d.get(id)
		if err != nil {
			return // the test removed it
		}
		if r := d.run(RunOptions{}, "rm", "-f", sb.Id); r.Code != 0 && !strings.Contains(r.Stderr, "no sandbox") {
			t.Errorf("remove sandbox %s: %s", sb.Name, r)
		}
		if left := waitNoProcesses(d.Paths.SandboxRuntimeDir(sb.Id)+"/", processTimeout); len(left) > 0 {
			killProcesses(left)
			t.Errorf("processes of sandbox %s were left after sandpit rm -f (now killed):\n%s", sb.Name, formatProcs(left))
		}
	})
}

func (d *Daemon) get(name string) (*api.Sandbox, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	return d.Client().GetSandbox(ctx, name)
}

// Inspect returns the sandbox (an ID or a name) from the API.
func (d *Daemon) Inspect(t testing.TB, name string) api.Sandbox {
	t.Helper()
	sb, err := d.get(name)
	if err != nil {
		t.Fatalf("get sandbox %s: %v", name, err)
	}
	return *sb
}

// WaitState waits until the sandbox has the state want, and returns it.
func (d *Daemon) WaitState(t testing.TB, name string, want api.SandboxState, timeout time.Duration) api.Sandbox {
	t.Helper()
	var sb *api.Sandbox
	Poll(t, timeout, fmt.Sprintf("sandbox %s is %s", name, want), func() error {
		var err error
		if sb, err = d.get(name); err != nil {
			return err
		}
		if sb.State != want {
			msg := "the state is " + string(sb.State)
			if sb.Error != nil {
				msg += ": " + *sb.Error
			}
			return errors.New(msg)
		}
		return nil
	})
	return *sb
}

// Exec runs "sandpit exec NAME -- CMD..." and returns the result.
func (d *Daemon) Exec(t testing.TB, name string, cmd ...string) Result {
	t.Helper()
	return d.Run(t, append([]string{"exec", name, "--"}, cmd...)...)
}

// Sh runs script with sh -c in the sandbox. It fails the test when the
// exit code is not 0, and returns the stdout.
func (d *Daemon) Sh(t testing.TB, name, script string) string {
	t.Helper()
	r := d.Exec(t, name, "sh", "-c", script)
	if r.Code != 0 {
		t.Fatalf("%s", r)
	}
	return r.Stdout
}

// Term is a CLI command in a pseudo terminal, for attach and exec -t.
type Term struct {
	t    testing.TB
	cmd  *exec.Cmd
	pty  *os.File
	mu   sync.Mutex
	out  bytes.Buffer
	mark int
	read chan struct{} // closed when the output ends
	done chan struct{} // closed when the command exits
	err  error
}

// StartTerm starts "sandpit ARGS..." in a pseudo terminal of 120x40. The
// cleanup kills the command if it still runs.
func (d *Daemon) StartTerm(t testing.TB, args ...string) *Term {
	t.Helper()
	cmd := d.Command(context.Background(), args...)
	f, err := pty.StartWithSize(cmd, &pty.Winsize{Rows: 40, Cols: 120})
	if err != nil {
		t.Fatalf("start sandpit %s in a terminal: %v", strings.Join(args, " "), err)
	}
	tm := &Term{t: t, cmd: cmd, pty: f, read: make(chan struct{}), done: make(chan struct{})}
	go func() {
		defer close(tm.read)
		buf := make([]byte, 4096)
		for {
			n, err := f.Read(buf)
			if n > 0 {
				tm.mu.Lock()
				tm.out.Write(buf[:n])
				tm.mu.Unlock()
			}
			if err != nil {
				return
			}
		}
	}()
	go func() {
		err := cmd.Wait()
		tm.mu.Lock()
		tm.err = err
		tm.mu.Unlock()
		close(tm.done)
	}()
	t.Cleanup(func() {
		select {
		case <-tm.done:
		default:
			_ = cmd.Process.Kill()
			<-tm.done
		}
		f.Close()
	})
	return tm
}

// Send writes s to the terminal, as typed keys.
func (tm *Term) Send(s string) {
	tm.t.Helper()
	if _, err := tm.pty.Write([]byte(s)); err != nil {
		tm.t.Fatalf("write to the terminal: %v\noutput so far:\n%q", err, tm.Output())
	}
}

// Expect waits until the output after the last match has want. The next
// Expect looks only after this match.
func (tm *Term) Expect(want string, timeout time.Duration) {
	tm.t.Helper()
	deadline := time.Now().Add(timeout)
	for {
		tm.mu.Lock()
		rest := tm.out.String()[tm.mark:]
		if i := strings.Index(rest, want); i >= 0 {
			tm.mark += i + len(want)
			tm.mu.Unlock()
			return
		}
		tm.mu.Unlock()
		select {
		case <-tm.read:
			tm.mu.Lock()
			found := strings.Contains(tm.out.String()[tm.mark:], want)
			tm.mu.Unlock()
			if !found {
				tm.t.Fatalf("the terminal output ended before %q; output:\n%q", want, tm.Output())
			}
			continue
		default:
		}
		if time.Now().After(deadline) {
			tm.t.Fatalf("no %q in the terminal output after %v; output:\n%q", want, timeout, tm.Output())
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// Output returns all output of the terminal.
func (tm *Term) Output() string {
	tm.mu.Lock()
	defer tm.mu.Unlock()
	return tm.out.String()
}

// Wait waits until the command exits and returns its exit code.
func (tm *Term) Wait(timeout time.Duration) int {
	tm.t.Helper()
	select {
	case <-tm.done:
	case <-time.After(timeout):
		tm.t.Fatalf("the terminal command did not exit in %v; output:\n%q", timeout, tm.Output())
	}
	// Read the last output.
	select {
	case <-tm.read:
	case <-time.After(5 * time.Second):
	}
	tm.mu.Lock()
	err := tm.err
	tm.mu.Unlock()
	var ee *exec.ExitError
	switch {
	case err == nil:
		return 0
	case errors.As(err, &ee) && ee.ExitCode() >= 0:
		return ee.ExitCode()
	}
	tm.t.Fatalf("the terminal command failed: %v; output:\n%q", err, tm.Output())
	return -1
}

// proc is a host process.
type proc struct {
	pid     int
	cmdline string
}

// processesWith returns the host processes whose command line has substr.
func processesWith(substr string) []proc {
	entries, err := os.ReadDir("/proc")
	if err != nil {
		return nil
	}
	self := os.Getpid()
	var out []proc
	for _, e := range entries {
		pid, err := strconv.Atoi(e.Name())
		if err != nil || pid == self {
			continue
		}
		b, err := os.ReadFile(filepath.Join("/proc", e.Name(), "cmdline"))
		if err != nil || len(b) == 0 {
			continue
		}
		cl := strings.TrimSpace(strings.ReplaceAll(string(b), "\x00", " "))
		if strings.Contains(cl, substr) {
			out = append(out, proc{pid: pid, cmdline: cl})
		}
	}
	return out
}

// waitNoProcesses waits until no process has substr in its command line.
// It returns the processes that are left at the timeout.
func waitNoProcesses(substr string, timeout time.Duration) []proc {
	var left []proc
	_ = PollErr(timeout, func() error {
		if left = processesWith(substr); len(left) > 0 {
			return errors.New("processes are left")
		}
		return nil
	})
	return left
}

func killProcesses(ps []proc) {
	for _, p := range ps {
		_ = syscall.Kill(p.pid, syscall.SIGKILL)
	}
}

func formatProcs(ps []proc) string {
	var b strings.Builder
	for _, p := range ps {
		cl := p.cmdline
		if len(cl) > 300 {
			cl = cl[:300] + "..."
		}
		fmt.Fprintf(&b, "  %d %s\n", p.pid, cl)
	}
	return b.String()
}

// ProcessesOf returns the command lines of the host processes of a sandbox
// (its sandpit-vmm, runsc and gVisor processes).
func (d *Daemon) ProcessesOf(id string) []string {
	var out []string
	for _, p := range processesWith(d.Paths.SandboxRuntimeDir(id) + "/") {
		out = append(out, p.cmdline)
	}
	return out
}

// mkdir makes a folder and its parents.
func mkdir(t testing.TB, dir string) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
}

// writeFile writes a file and makes its folder.
func writeFile(t testing.TB, path, data string) {
	t.Helper()
	mkdir(t, filepath.Dir(path))
	if err := os.WriteFile(path, []byte(data), 0o644); err != nil {
		t.Fatal(err)
	}
}

// readFile returns the contents of a file.
func readFile(t testing.TB, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// mustNotExist returns an error when path exists.
func mustNotExist(path string) error {
	if _, err := os.Lstat(path); err == nil {
		return fmt.Errorf("%s exists", path)
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}
