//go:build e2e

package e2e

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/creack/pty"
	"github.com/google/go-containerregistry/pkg/name"
	v1 "github.com/google/go-containerregistry/pkg/v1"
	"github.com/google/go-containerregistry/pkg/v1/layout"
	"github.com/google/go-containerregistry/pkg/v1/tarball"

	"github.com/itbm-labs/sandpit/internal/workspace"
	"github.com/itbm-labs/sandpit/pkg/api"
)

// The shared daemon.
var shared struct {
	once sync.Once
	d    *Daemon
	err  error
}

// Shared returns the daemon that the tests share, and starts it at the
// first call. The test template is on it. When the test fails, the cleanup
// writes the daemon log of the test time to the test log, and the logs to
// the folder of SANDPIT_E2E_LOGS. Tests that use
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
	d := shared.d
	if d != nil {
		// Also when the daemon did not start.
		t.Cleanup(func() { d.keepLogs(t) })
	}
	if shared.err != nil {
		t.Fatalf("the shared daemon: %v", shared.err)
	}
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
// failed tells if a test of the run failed.
func stopShared(failed bool) error {
	d := shared.d
	if d == nil {
		return nil
	}
	err := d.stopAndKeepLogs(os.Getenv(logsEnv), failed || shared.err != nil, d.shutdown)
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

// pullAttempts is the number of times that a test pulls a template from a
// registry. Docker Hub can refuse a blob for a minute.
const pullAttempts = 6

// pullWait is the time before an attempt, the first of which is 0: together
// one minute and a half.
func pullWait(attempt int) time.Duration {
	if attempt == 0 {
		return 0
	}
	return 3 * time.Second << (attempt - 1)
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
	for attempt := range pullAttempts {
		time.Sleep(pullWait(attempt))
		r = d.run(RunOptions{Timeout: 5 * time.Minute}, "--format", "json", "template", "pull", ref)
		if r.Code == 0 {
			break
		}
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

// The backends of SANDPIT_E2E_BACKEND. They are the names of the drivers
// of the daemon.
const (
	backendGVisor  = "gvisor"
	backendLibkrun = "libkrun"
	backendVZ      = "vz"
	backendOpenVMM = "openvmm"
)

// parseBackend returns the backend for the value of SANDPIT_E2E_BACKEND.
// An empty value gives gvisor. The value microvm gives the microVM backend
// of the host: vz on macOS, openvmm on Windows, libkrun on other hosts.
func parseBackend(v string) (string, error) {
	switch v = strings.TrimSpace(v); v {
	case "":
		return backendGVisor, nil
	case backendGVisor, backendLibkrun, backendVZ, backendOpenVMM:
		return v, nil
	case "microvm":
		switch runtime.GOOS {
		case "darwin":
			return backendVZ, nil
		case "windows":
			return backendOpenVMM, nil
		}
		return backendLibkrun, nil
	}
	return "", fmt.Errorf("SANDPIT_E2E_BACKEND is %q: use gvisor, libkrun, vz, openvmm or microvm", v)
}

// backendMissing returns why the host cannot run sandboxes of a microVM
// backend, or "" when it can. It does a short check only. The daemon does
// the full check at its start.
func backendMissing(backend string) string {
	switch backend {
	case backendLibkrun:
		if runtime.GOOS != "linux" {
			return "the e2e tests run libkrun only on Linux"
		}
		f, err := os.OpenFile("/dev/kvm", os.O_RDWR, 0)
		if err != nil {
			return err.Error()
		}
		f.Close()
	case backendVZ:
		if runtime.GOOS != "darwin" {
			return "vz needs a macOS host"
		}
	case backendOpenVMM:
		if runtime.GOOS != "windows" {
			return "openvmm needs a Windows host"
		}
		// Windows has WinHvPlatform.dll only when the feature Windows
		// Hypervisor Platform is on.
		dll := filepath.Join(os.Getenv("SystemRoot"), "System32", "WinHvPlatform.dll")
		if _, err := os.Stat(dll); err != nil {
			return "the Windows Hypervisor Platform is not installed (" + err.Error() + ")"
		}
	}
	return ""
}

// GuestPath returns the path at which the guest sees the host folder
// hostPath. It is hostPath on Linux and macOS. On Windows, it is the
// /c/... form of the openvmm backend: C:\Users\me\ws is /c/Users/me/ws.
// Use it for a host path in a command that runs in the sandbox.
func GuestPath(t testing.TB, hostPath string) string {
	t.Helper()
	p, err := workspace.GuestPathFor(runtime.GOOS, hostPath)
	if err != nil {
		t.Fatalf("the guest path of %s: %v", hostPath, err)
	}
	return p
}

// Backend returns the backend of the test sandboxes (SANDPIT_E2E_BACKEND).
// The harness writes it to the backend setting of each daemon.
func Backend() string { return suite.backend }

// requireBackend skips the test when the run does not use one of backends
// (SANDPIT_E2E_BACKEND). Call it at the start of a test that checks the
// behaviour of some backends only, for example backendGVisor.
func requireBackend(t testing.TB, backends ...string) {
	t.Helper()
	requireSuite(t)
	if !slices.Contains(backends, suite.backend) {
		t.Skipf("the test is only for the backends %s, and this run uses %s (SANDPIT_E2E_BACKEND)",
			strings.Join(backends, ", "), suite.backend)
	}
}

// requireIPv6 skips the test when the host has no IPv6 loopback address.
// When SANDPIT_TEST_REQUIRE_IPV6 is set (to a value that is not empty), it
// fails the test instead. CI sets the variable to 1.
func requireIPv6(t testing.TB) {
	t.Helper()
	ln, err := net.Listen("tcp6", "[::1]:0")
	if err == nil {
		ln.Close()
		return
	}
	msg := fmt.Sprintf("the host has no IPv6 loopback address (%v)", err)
	if os.Getenv("SANDPIT_TEST_REQUIRE_IPV6") != "" {
		t.Fatalf("%s; SANDPIT_TEST_REQUIRE_IPV6 is set, so this is a failure", msg)
	}
	t.Skipf("%s; set SANDPIT_TEST_REQUIRE_IPV6=1 to make this a failure", msg)
}

// simpleName is the form of a program name for staticProgram and of an
// agent or a base template in the lists of parseTemplateRefs.
var simpleName = regexp.MustCompile(`^[a-z][a-z0-9-]*$`)

// The programs that staticProgram built in this run.
var programs struct {
	mu sync.Mutex
	// built has the path of each program, by name.
	built map[string]string
}

// programEnv returns the variable that overrides the program name:
// SANDPIT_E2E_ and the name in upper case, with "_" for "-".
func programEnv(name string) string {
	return "SANDPIT_E2E_" + strings.ToUpper(strings.ReplaceAll(name, "-", "_"))
}

// staticProgram returns the path of a static Linux build of the program in
// testdata/NAME, for a test that copies it into a sandbox with sandpit cp.
// When the variable of programEnv is set, for example SANDPIT_E2E_EUID, it
// returns that file. Else it builds the program with the go command, one
// time for each run. It skips the test when there is no go command.
func staticProgram(t testing.TB, name string) string {
	t.Helper()
	requireSuite(t)
	if !simpleName.MatchString(name) {
		t.Fatalf("staticProgram: %q is not a program name", name)
	}
	env := programEnv(name)
	if bin := os.Getenv(env); bin != "" {
		abs, err := filepath.Abs(bin)
		if err != nil {
			t.Fatalf("%s (%s): %v", env, bin, err)
		}
		if fi, err := os.Stat(abs); err != nil || !fi.Mode().IsRegular() {
			t.Fatalf("%s (%s) is not a file", env, bin)
		}
		return abs
	}
	goTool, err := exec.LookPath("go")
	if err != nil {
		t.Skipf("the test builds the program testdata/%s and needs the go command (or set %s)", name, env)
	}
	programs.mu.Lock()
	defer programs.mu.Unlock()
	if bin, ok := programs.built[name]; ok {
		return bin
	}
	src := filepath.Join(packageDir(), "testdata", name)
	if fi, err := os.Stat(src); err != nil || !fi.IsDir() {
		t.Fatalf("there is no program testdata/%s (%s)", name, src)
	}
	dir := filepath.Join(suite.tmp, "programs")
	mkdir(t, dir)
	bin := filepath.Join(dir, name)
	build := exec.Command(goTool, "build", "-trimpath", "-o", bin, ".")
	build.Dir = src
	build.Env = append(os.Environ(), "CGO_ENABLED=0", "GOOS=linux", "GOARCH="+runtime.GOARCH)
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build the test program testdata/%s: %v\n%s", name, err, out)
	}
	if programs.built == nil {
		programs.built = map[string]string{}
	}
	programs.built[name] = bin
	return bin
}

// The programs that hostProgram built in this run.
var hostPrograms struct {
	mu    sync.Mutex
	built map[string]string
}

// hostProgram returns a build of the program in testdata/NAME that runs on
// the host. On Linux, the static build of staticProgram runs on the host
// too. On another system, hostProgram builds the program with the go
// command, one time for each run. It skips the test when there is no go
// command.
func hostProgram(t testing.TB, name string) string {
	t.Helper()
	if runtime.GOOS == "linux" {
		return staticProgram(t, name)
	}
	goTool, err := exec.LookPath("go")
	if err != nil {
		t.Skipf("the test builds the program testdata/%s for the host and needs the go command", name)
	}
	hostPrograms.mu.Lock()
	defer hostPrograms.mu.Unlock()
	if bin, ok := hostPrograms.built[name]; ok {
		return bin
	}
	dir := filepath.Join(suite.tmp, "programs-host")
	mkdir(t, dir)
	bin := filepath.Join(dir, name)
	build := exec.Command(goTool, "build", "-trimpath", "-o", bin, ".")
	build.Dir = filepath.Join(packageDir(), "testdata", name)
	build.Env = append(os.Environ(), "CGO_ENABLED=0")
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build the test program testdata/%s for the host: %v\n%s", name, err, out)
	}
	if hostPrograms.built == nil {
		hostPrograms.built = map[string]string{}
	}
	hostPrograms.built[name] = bin
	return bin
}

// packageDir returns the folder of the source files of this package. The
// go command runs the tests in that folder. A test binary that runs in
// another folder finds it from the path of this file.
func packageDir() string {
	if _, file, _, ok := runtime.Caller(0); ok && filepath.IsAbs(file) {
		return filepath.Dir(file)
	}
	return "."
}

// The templates of the tests that need more than the test template. Each
// one is pinned by digest, so that a run does not depend on a tag.
const (
	// defaultDockerTemplate has the Docker Engine, BuildKit and Compose.
	// The digest is the one of the image index, with an image for each
	// platform.
	defaultDockerTemplate = "docker:29.10.1-dind@sha256:637dfe00c0d4978768f4037864ecf8cb35f7a7ca6125f588fda21846f324141f"
	// defaultGitTemplate is Alpine Linux with Git, OpenSSH and BusyBox.
	// As for defaultDockerTemplate, the digest is the one of the index.
	defaultGitTemplate = "alpine/git:v2.54.1@sha256:27279f417b0d0f6267fe22468fb12ecc2dd84783e6b44a6642d1c31f61e174b7"
)

// defaultBaseTemplate is the base template that a new installation uses.
const defaultBaseTemplate = "ghcr.io/itbm-labs/sandpit/base:1"

// BaseTemplate returns the template of BenchmarkStart/base: the value of
// SANDPIT_E2E_BASE_TEMPLATE, else defaultBaseTemplate.
func BaseTemplate() string { return envOr("SANDPIT_E2E_BASE_TEMPLATE", defaultBaseTemplate) }

// DockerTemplate returns the template of the Docker Engine tests:
// SANDPIT_E2E_DOCKER_TEMPLATE, else defaultDockerTemplate.
func DockerTemplate() string { return envOr("SANDPIT_E2E_DOCKER_TEMPLATE", defaultDockerTemplate) }

// GitTemplate returns the template of the clone mode tests:
// SANDPIT_E2E_GIT_TEMPLATE, else defaultGitTemplate.
func GitTemplate() string { return envOr("SANDPIT_E2E_GIT_TEMPLATE", defaultGitTemplate) }

// envOr returns the value of the variable key with no spaces at its ends,
// or def when that is empty.
func envOr(key, def string) string {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		return v
	}
	return def
}

// AgentTemplate returns the template of the smoke test of an agent, from
// SANDPIT_E2E_AGENT_TEMPLATES. It skips the test when the variable does not
// name the agent. It fails the test when the variable is not valid.
func AgentTemplate(t testing.TB, agent string) string {
	t.Helper()
	m, err := parseTemplateRefs(os.Getenv("SANDPIT_E2E_AGENT_TEMPLATES"))
	if err != nil {
		t.Fatalf("SANDPIT_E2E_AGENT_TEMPLATES: %v", err)
	}
	ref, ok := m[agent]
	if !ok {
		t.Skipf("the smoke test of %s needs the template of the agent: set SANDPIT_E2E_AGENT_TEMPLATES=%s=REF", agent, agent)
	}
	return ref
}

// parseTemplateRefs parses the value of SANDPIT_E2E_AGENT_TEMPLATES or
// SANDPIT_E2E_BASE_TEMPLATES: NAME=REF items with commas between them, for
// example
// "copilot=docker-archive:/tmp/copilot.tar,kiro=registry.example.com/team/kiro:1".
// It returns the template reference of each name.
func parseTemplateRefs(v string) (map[string]string, error) {
	out := map[string]string{}
	for _, item := range strings.Split(v, ",") {
		item = strings.TrimSpace(item)
		if item == "" {
			continue
		}
		name, ref, ok := strings.Cut(item, "=")
		name, ref = strings.TrimSpace(name), strings.TrimSpace(ref)
		switch {
		case !ok || ref == "":
			return nil, fmt.Errorf("the item %q is not NAME=REF", item)
		case !simpleName.MatchString(name):
			return nil, fmt.Errorf("%q is not the name of an agent or a base template", name)
		case out[name] != "":
			return nil, fmt.Errorf("%s has two templates", name)
		}
		out[name] = ref
	}
	return out, nil
}

// PullTemplateRef makes sure that the daemon has the template ref, and
// returns the template. Use it for a template that is not the test
// template, for example DockerTemplate. It tries a pull from a registry
// three times.
func (d *Daemon) PullTemplateRef(t testing.TB, ref string) api.Template {
	t.Helper()
	local := strings.HasPrefix(ref, "oci-layout:") || strings.HasPrefix(ref, "docker-archive:")
	var r Result
	for attempt := range pullAttempts {
		time.Sleep(pullWait(attempt))
		r = d.run(RunOptions{Timeout: 10 * time.Minute}, "--format", "json", "template", "pull", ref)
		if r.Code == 0 || local {
			break
		}
	}
	if r.Code != 0 {
		t.Fatalf("pull the template %s: %s", ref, r)
	}
	var tpl api.Template
	if err := json.Unmarshal([]byte(r.Stdout), &tpl); err != nil {
		t.Fatalf("read the output of template pull: %v\n%s", err, r)
	}
	return tpl
}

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
	// On macOS, a new file gets the group of its folder, and the temporary
	// folder belongs to the group wheel. A usual project folder has the
	// group of the user.
	if runtime.GOOS == "darwin" {
		if err := os.Chown(dir, -1, suite.gid); err != nil {
			t.Fatal(err)
		}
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

// realTempDir returns a new temporary folder of the test, as a path with no
// symbolic link: /tmp is a link on macOS, and the daemon refuses some paths
// with a link.
func realTempDir(t testing.TB) string {
	t.Helper()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return dir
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
// sandbox. When the test fails, the end of the VM log goes to the test log:
// it has the console of the guest, which tells more than the daemon log
// when a guest stops to answer.
func (d *Daemon) CleanupSandbox(t testing.TB, id string) {
	t.Cleanup(func() {
		if t.Failed() {
			if tail := d.vmLogTail(id); tail != "" {
				t.Logf("end of the VM log of sandbox %s:\n%s", id, tail)
			}
		}
		if !d.Running() {
			return
		}
		sb, err := d.get(id)
		if err != nil {
			return // the test removed it
		}
		d.keepLogs(t)
		if r := d.run(RunOptions{}, "rm", "-f", sb.Id); r.Code != 0 && !strings.Contains(r.Stderr, "no sandbox") {
			t.Errorf("remove sandbox %s: %s", sb.Name, r)
		}
		if left := waitNoProcesses(d.Paths.SandboxRuntimeDir(sb.Id)+string(filepath.Separator), processTimeout); len(left) > 0 {
			killProcesses(left)
			t.Errorf("processes of sandbox %s were left after sandpit rm -f (now killed):\n%s", sb.Name, formatProcs(left))
		}
	})
}

// vmLogTail returns the end of the VM log of the sandbox with the ID id, or
// an empty string when there is no log. Only the microVM backends have one.
func (d *Daemon) vmLogTail(id string) string {
	data, err := os.ReadFile(filepath.Join(d.Paths.SandboxRuntimeDir(id), "vmm.log"))
	if err != nil {
		return ""
	}
	const limit = 8 << 10
	if len(data) > limit {
		data = append([]byte("...\n"), data[len(data)-limit:]...)
	}
	return strings.ToValidUTF8(strings.TrimSpace(string(data)), "?")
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
// cleanup kills the command if it still runs. The harness has no pseudo
// terminal on Windows, so the test skips there.
func (d *Daemon) StartTerm(t testing.TB, args ...string) *Term {
	t.Helper()
	cmd := d.Command(context.Background(), args...)
	f, err := pty.StartWithSize(cmd, &pty.Winsize{Rows: 40, Cols: 120})
	if errors.Is(err, pty.ErrUnsupported) {
		t.Skipf("the harness has no pseudo terminal on %s", runtime.GOOS)
	}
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

// processesWith returns the host processes whose command line has the
// path substr (see hasPath).
func processesWith(substr string) []proc {
	var out []proc
	for _, p := range allProcesses() {
		if hasPath(p.cmdline, substr) {
			out = append(out, p)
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
		killPID(p.pid)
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
	for _, p := range processesWith(d.Paths.SandboxRuntimeDir(id) + string(filepath.Separator)) {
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

// TestHarness checks the parsers of the harness variables and the request
// records of FakeNet. It needs no backend, so it runs also when the other
// tests skip.
func TestHarness(t *testing.T) {
	t.Run("backend", func(t *testing.T) {
		microVM := map[string]string{"darwin": backendVZ, "windows": backendOpenVMM}[runtime.GOOS]
		if microVM == "" {
			microVM = backendLibkrun
		}
		for in, want := range map[string]string{
			"": backendGVisor, " gvisor ": backendGVisor, "libkrun": backendLibkrun,
			"vz": backendVZ, "openvmm": backendOpenVMM, "microvm": microVM,
		} {
			if got, err := parseBackend(in); err != nil || got != want {
				t.Errorf("parseBackend(%q) = %q, %v; want %q", in, got, err, want)
			}
		}
		for _, in := range []string{"auto", "GVISOR", "OpenVMM", "kvm"} {
			if got, err := parseBackend(in); err == nil {
				t.Errorf("parseBackend(%q) = %q, want an error", in, got)
			}
		}
		// A microVM backend of another OS is always missing.
		for b, goos := range map[string]string{backendLibkrun: "linux", backendVZ: "darwin", backendOpenVMM: "windows"} {
			if runtime.GOOS != goos && backendMissing(b) == "" {
				t.Errorf("backendMissing(%s) on %s gives no reason", b, runtime.GOOS)
			}
		}
	})
	t.Run("host programs", func(t *testing.T) {
		if got := hostBinaries("windows"); !slices.Equal(got, []string{"sandpit.exe", "sandpitd.exe", "sandpit-vmm.exe"}) {
			t.Errorf("hostBinaries(windows) = %q", got)
		}
		if got := hostBinaries("linux"); !slices.Equal(got, []string{"sandpit", "sandpitd", "sandpit-vmm", "sandpit-init"}) {
			t.Errorf("hostBinaries(linux) = %q", got)
		}
		if got, want := programFile("sandpitd"), "sandpitd"+exeSuffix; got != want {
			t.Errorf("programFile(sandpitd) = %q, want %q", got, want)
		}
	})
	t.Run("processes", func(t *testing.T) {
		if runtime.GOOS == "windows" {
			t.Skip("Windows has no sleep program")
		}
		cmd := exec.Command("sleep", "61.5")
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		defer func() { _ = cmd.Process.Kill(); _ = cmd.Wait() }()
		if !slices.ContainsFunc(allProcesses(), func(p proc) bool {
			return p.pid == cmd.Process.Pid && strings.HasSuffix(p.cmdline, "sleep 61.5")
		}) {
			t.Errorf("allProcesses does not have the process %d", cmd.Process.Pid)
		}
	})
	t.Run("host URL", func(t *testing.T) {
		for in, want := range map[string]string{
			`\\.\pipe\sandpitd-S-1-5-21-1-2-3-1001-0123abcd`: "npipe:////./pipe/sandpitd-S-1-5-21-1-2-3-1001-0123abcd",
			"/tmp/spe2e-1/sandpitd.sock":                     "unix:///tmp/spe2e-1/sandpitd.sock",
		} {
			if got := hostURL(in); got != want {
				t.Errorf("hostURL(%q) = %q, want %q", in, got, want)
			}
		}
	})
	t.Run("guest path", func(t *testing.T) {
		host, want := "/home/me/ws", "/home/me/ws"
		if runtime.GOOS == "windows" {
			host, want = `C:\Users\me\ws`, "/c/Users/me/ws"
		}
		if got := GuestPath(t, host); got != want {
			t.Errorf("GuestPath(%q) = %q, want %q", host, got, want)
		}
	})
	t.Run("processes", func(t *testing.T) {
		for _, p := range allProcesses() {
			if p.pid == os.Getpid() {
				t.Errorf("allProcesses has the test process: %+v", p)
			}
		}
		if !hasPath("/usr/bin/x --config /tmp/a/b", "/tmp/a/") || hasPath("x", "/tmp/a/") {
			t.Errorf("hasPath does not find a path in a command line")
		}
	})
	t.Run("agent templates", func(t *testing.T) {
		got, err := parseTemplateRefs(" copilot=docker-archive:/tmp/a=b.tar, kiro = registry.example.com/team/kiro:1 ,")
		want := map[string]string{"copilot": "docker-archive:/tmp/a=b.tar", "kiro": "registry.example.com/team/kiro:1"}
		if err != nil || !maps.Equal(got, want) {
			t.Errorf("parseTemplateRefs = %v, %v; want %v", got, err, want)
		}
		if got, err := parseTemplateRefs(""); err != nil || len(got) != 0 {
			t.Errorf("parseTemplateRefs of an empty value = %v, %v", got, err)
		}
		for _, in := range []string{"copilot", "copilot=", "=ref", "Copilot=ref", "a=x,a=y"} {
			if got, err := parseTemplateRefs(in); err == nil {
				t.Errorf("parseTemplateRefs(%q) = %v, want an error", in, got)
			}
		}
	})
	t.Run("program variable", func(t *testing.T) {
		for in, want := range map[string]string{"euid": "SANDPIT_E2E_EUID", "port-srv": "SANDPIT_E2E_PORT_SRV"} {
			if got := programEnv(in); got != want {
				t.Errorf("programEnv(%q) = %q, want %q", in, got, want)
			}
		}
	})
	t.Run("save logs", testSaveLogs)
	t.Run("stop and keep logs", testStopAndKeepLogs)
	t.Run("fakenet records", testFakeNetRecords)
}

// testFakeNetRecords sends requests straight to the proxy of a FakeNet, and
// checks the records and the answers.
func testFakeNetRecords(t *testing.T) {
	f := NewFakeNet(t)
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM([]byte(readFile(t, f.CAFile))) {
		t.Fatal("the CA file of the FakeNet has no certificate")
	}
	proxy, err := url.Parse(f.ProxyURL)
	if err != nil {
		t.Fatal(err)
	}
	tr := &http.Transport{Proxy: http.ProxyURL(proxy), TLSClientConfig: &tls.Config{RootCAs: pool}}
	t.Cleanup(tr.CloseIdleConnections)
	c := &http.Client{Transport: tr, Timeout: 30 * time.Second}
	do := func(req *http.Request) string {
		t.Helper()
		resp, err := c.Do(req)
		if err != nil {
			t.Fatalf("%s %s: %v", req.Method, req.URL, err)
		}
		defer resp.Body.Close()
		b, err := io.ReadAll(resp.Body)
		if err != nil || resp.StatusCode != http.StatusOK {
			t.Fatalf("%s %s: %s, %v", req.Method, req.URL, resp.Status, err)
		}
		return string(b)
	}

	// Each trusted name has a certificate of the test CA. The registries
	// are the real ones until a test sets their handlers.
	for _, n := range fakeNames {
		if n == untrustedName || slices.Contains(registryNames, n) {
			continue
		}
		req, _ := http.NewRequest(http.MethodGet, "https://"+n+"/name", nil)
		if _, err := f.ParseEcho(do(req)); err != nil {
			t.Errorf("https://%s: %v", n, err)
		}
	}

	// A body larger than the record keeps. It is hex, so that the JSON
	// answer has the same bytes.
	raw := make([]byte, (maxSeenBody+maxSeenBody/2)/2)
	_, _ = rand.Read(raw)
	body := []byte(hex.EncodeToString(raw))
	req, _ := http.NewRequest(http.MethodPost, "https://example.com/rec?q=a%20b&x=1&x=2", bytes.NewReader(body))
	req.Header.Set("X-E2e-Test", "header value")
	e, err := f.ParseEcho(do(req))
	if err != nil {
		t.Fatal(err)
	}
	if e.Body != string(body) {
		t.Errorf("the answer has %d bytes of the body, want all %d", len(e.Body), len(body))
	}
	r := f.LastRequestTo(t, "Example.COM")
	switch {
	case r.Method != http.MethodPost || r.Path != "/rec?q=a%20b&x=1&x=2" || !r.TLS || r.Proto == "":
		t.Errorf("record: method %s, path %s, TLS %v, protocol %q", r.Method, r.Path, r.TLS, r.Proto)
	case r.Query.Get("q") != "a b" || !slices.Equal(r.Query["x"], []string{"1", "2"}):
		t.Errorf("record: query %v", r.Query)
	case r.Header.Get("X-E2e-Test") != "header value":
		t.Errorf("record: no X-E2e-Test header")
	case r.BodySize != int64(len(body)) || r.BodySHA256 != sha256Hex(body):
		t.Errorf("record: body size %d, SHA-256 %s; want %d, %s", r.BodySize, r.BodySHA256, len(body), sha256Hex(body))
	case r.Body != string(body[:maxSeenBody]):
		t.Errorf("record: %d bytes of the body, want the first %d", len(r.Body), maxSeenBody)
	}

	// An absolute http URL goes to the HTTP server of the proxy itself.
	req, _ = http.NewRequest(http.MethodGet, "http://example.net/plain", nil)
	if _, err := f.ParseEcho(do(req)); err != nil {
		t.Fatal(err)
	}
	reqs := f.WaitRequestsTo(t, "example.net", 2, 5*time.Second)
	if r := reqs[len(reqs)-1]; r.TLS || r.Path != "/plain" || r.BodySize != 0 || r.BodySHA256 != sha256Hex(nil) {
		t.Errorf("record of the plain request: TLS %v, path %s, body size %d, SHA-256 %s", r.TLS, r.Path, r.BodySize, r.BodySHA256)
	}
}
