//go:build e2e

package e2e

import (
	"bytes"
	"context"
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/itbm-labs/sandpit/internal/termtext"
)

// The tests of the TypeScript SDK (sdk/typescript) and the Python SDK
// (sdk/python) against a real daemon. Each test runs the e2e tests of one
// SDK: "npm run test:e2e" for TypeScript and "python -m pytest e2e" for
// Python. The SDK tests make a mountless sandbox, read the events, run
// commands, copy a file to the sandbox and back, and open an SSH stream to
// the sandbox. A test of this file fails when an SDK test fails or skips.
//
// TestSDKTypeScript and TestSDKPython use the local socket of the shared
// daemon. TestSDKTypeScriptSSH and TestSDKPythonSSH use an ssh:// host
// (StartSSHD) and a run token, so they need SANDPIT_E2E_SSHD.
//
// The tests read these environment variables:
//
//   - SANDPIT_E2E_NPM: the npm program. The default is npm in PATH. The
//     folder of npm goes first in PATH, so that npm finds its node.
//   - SANDPIT_E2E_SDK_PYTHON: a Python program that has the packages of
//     sdk/python/requirements-dev.txt. The default is the Python program
//     of the virtual environment of make sdk-test (.cache/sdk-venv), when
//     it is newer than requirements-dev.txt and pyproject.toml. Else the
//     test makes a virtual environment with python3 from PATH, and pip
//     installs requirements-dev.txt in it. This needs the network.
//
// A missing npm or Python makes a test skip, or fail with
// SANDPIT_E2E_REQUIRE=1.
//
// The TypeScript tests run in a copy of sdk/typescript, so that vitest
// writes its caches in the copy and not in the repository. The copy uses
// the node_modules folder of sdk/typescript when npm ci made it after the
// last change of package-lock.json (make sdk-test does this). Else npm ci
// runs in the copy. This needs the network. The Python tests run in
// sdk/python with PYTHONPATH=src, PYTHONDONTWRITEBYTECODE=1 and
// HYPOTHESIS_STORAGE_DIRECTORY in the temporary folder of the test, so
// they write nothing in the repository. Without that folder, the
// Hypothesis plug-in of pytest writes sdk/python/.hypothesis. When it
// cannot write there (for example as a user that does not own the
// repository), it gives a warning, and pyproject.toml makes each warning
// an error.

// sdkTimeout is the time limit of one run of the e2e tests of an SDK. The
// first sandbox of a daemon can pull its template.
const sdkTimeout = 20 * time.Minute

// sdkSetupTimeout is the time limit of npm ci, of python -m venv and of
// pip install.
const sdkSetupTimeout = 10 * time.Minute

// sdkSSHTimeout is the time for the ssh processes of an SDK to stop after
// its tests.
const sdkSSHTimeout = 30 * time.Second

// sdkMaxOutput limits the part of the output of an SDK run that a failed
// test shows.
const sdkMaxOutput = 64 << 10

// sdkMaxReport limits the size of the report file of vitest and pytest.
const sdkMaxReport = 16 << 20

// sdkMaxCopy limits the size of the copy of sdk/typescript, without
// node_modules and dist.
const sdkMaxCopy = 64 << 20

// The smallest number of tests in the e2e tests of each SDK
// (sdk/typescript/e2e and sdk/python/e2e). A run with fewer tests did not
// find all the tests.
const (
	sdkTypeScriptTests = 6
	sdkPythonTests     = 7
)

// TestSDKTypeScript runs the e2e tests of the TypeScript SDK against the
// local socket of the shared daemon.
func TestSDKTypeScript(t *testing.T) {
	ts := prepareTypeScriptSDK(t)
	d := Shared(t)
	ts.run(t, sdkTarget{host: hostURL(d.Paths.Socket())})
}

// TestSDKPython runs the e2e tests of the Python SDK against the local
// socket of the shared daemon.
func TestSDKPython(t *testing.T) {
	py := preparePythonSDK(t)
	d := Shared(t)
	py.run(t, sdkTarget{host: hostURL(d.Paths.Socket())})
}

// TestSDKTypeScriptSSH runs the e2e tests of the TypeScript SDK over SSH:
// an ssh:// host, the ssh wrapper of StartSSHD in SANDPIT_SSH_COMMAND,
// "sandpit system dial-stdio" on the server and a run token. At the end,
// no ssh process of the SDK is left, and no daemon log holds the token.
func TestSDKTypeScriptSSH(t *testing.T) {
	ts := prepareTypeScriptSDK(t)
	d, s, target := sdkOverSSH(t)
	ts.run(t, target)
	checkAfterSDKOverSSH(t, d, s, target)
}

// TestSDKPythonSSH is TestSDKTypeScriptSSH for the Python SDK.
func TestSDKPythonSSH(t *testing.T) {
	py := preparePythonSDK(t)
	d, s, target := sdkOverSSH(t)
	py.run(t, target)
	checkAfterSDKOverSSH(t, d, s, target)
}

// sdkTarget is the daemon of an SDK run.
type sdkTarget struct {
	// host is the value of SANDPIT_HOST.
	host string
	// token is the value of SANDPIT_TOKEN, or empty.
	token string
	// env has more K=V variables, for example SANDPIT_SSH_COMMAND.
	env []string
}

// sdkOverSSH starts a daemon and sshd for it, and makes a run token. It
// returns the target of the SDK. The test skips before it starts the
// daemon when SANDPIT_E2E_SSHD is not set.
func sdkOverSSH(t *testing.T) (*Daemon, *SSHD, sdkTarget) {
	t.Helper()
	sshdPrograms(t)
	d := NewDaemon(t)
	s := StartSSHD(t, d)
	// After a failed SDK run, end the ssh processes of the SDK before
	// sshd stops.
	t.Cleanup(func() { killProcesses(processesWith(s.SSH + "_config")) })
	value := strings.TrimSpace(d.MustRun(t, "token", "create", "sdk", "--scope", "run").Stdout)
	tokenSecret(t, value) // It checks the form of the token.
	return d, s, sdkTarget{host: s.URL, token: value, env: s.Env}
}

// checkAfterSDKOverSSH checks the end of an SDK run over SSH: no ssh
// process of the wrapper of s is left, and no daemon log holds the token.
func checkAfterSDKOverSSH(t *testing.T, d *Daemon, s *SSHD, target sdkTarget) {
	t.Helper()
	// The wrapper runs ssh with -F and its configuration file, so the
	// command line of each ssh process of the SDK has this path.
	cfg := s.SSH + "_config"
	if left := waitNoProcesses(cfg, sdkSSHTimeout); len(left) > 0 {
		killProcesses(left)
		t.Errorf("ssh processes of the SDK are left after its tests:\n%s", formatProcs(left))
	}
	noTokenIn(t, d.LogPath, d.Paths.DaemonLog())
	noSecretIn(t, []string{d.LogPath, d.Paths.DaemonLog()}, tokenSecret(t, target.token))
}

// typeScriptSDK is a copy of sdk/typescript that is ready for npm run
// test:e2e.
type typeScriptSDK struct {
	npm string
	dir string
}

// pythonSDK is sdk/python and a Python program for its e2e tests.
type pythonSDK struct {
	python string
	dir    string
}

// sdkPrepared keeps the copy of sdk/typescript and the Python program for
// all the SDK tests of the run.
var sdkPrepared struct {
	mu     sync.Mutex
	tsDir  string
	python string
}

// prepareTypeScriptSDK finds npm and makes the copy of sdk/typescript at
// the first call of the run.
func prepareTypeScriptSDK(t *testing.T) typeScriptSDK {
	t.Helper()
	requireSuite(t)
	npm := sdkProgram(t, "SANDPIT_E2E_NPM", "npm")
	sdkPrepared.mu.Lock()
	defer sdkPrepared.mu.Unlock()
	if sdkPrepared.tsDir == "" {
		dir, err := copyTypeScriptSDK(t, npm)
		if err != nil {
			t.Fatalf("prepare the TypeScript SDK: %v", err)
		}
		sdkPrepared.tsDir = dir
	}
	return typeScriptSDK{npm: npm, dir: sdkPrepared.tsDir}
}

// run runs npm run test:e2e against the target, and checks the JSON
// report of vitest.
func (s typeScriptSDK) run(t *testing.T, target sdkTarget) {
	t.Helper()
	report := filepath.Join(t.TempDir(), "vitest.json")
	what := "npm run test:e2e"
	out := runSDK(t, what, s.dir, sdkEnv(target, npmEnv(s.npm)...), target.token, s.npm,
		"run", "test:e2e", "--", "--reporter=default", "--reporter=json", "--outputFile.json="+report)
	if err := checkVitestReport(report, sdkTypeScriptTests); err != nil {
		t.Fatalf("%s: %v\n%s", what, err, out)
	}
}

// preparePythonSDK finds the Python program at the first call of the run.
func preparePythonSDK(t *testing.T) pythonSDK {
	t.Helper()
	requireSuite(t)
	dir := filepath.Join(repoRoot(), "sdk", "python")
	sdkPrepared.mu.Lock()
	defer sdkPrepared.mu.Unlock()
	if sdkPrepared.python == "" {
		sdkPrepared.python = findSDKPython(t, dir)
	}
	return pythonSDK{python: sdkPrepared.python, dir: dir}
}

// run runs python -m pytest e2e against the target, and checks the JUnit
// report of pytest.
func (s pythonSDK) run(t *testing.T, target sdkTarget) {
	t.Helper()
	tmp := t.TempDir()
	report := filepath.Join(tmp, "pytest.xml")
	what := "python -m pytest e2e"
	env := sdkEnv(target, "PYTHONPATH="+filepath.Join(s.dir, "src"), "PYTHONDONTWRITEBYTECODE=1", "PYTHONUNBUFFERED=1",
		"HYPOTHESIS_STORAGE_DIRECTORY="+filepath.Join(tmp, "hypothesis"))
	out := runSDK(t, what, s.dir, env, target.token, s.python,
		"-m", "pytest", "e2e", "-v", "--basetemp="+filepath.Join(tmp, "pytest"), "--junitxml="+report)
	if err := checkJUnitReport(report, sdkPythonTests); err != nil {
		t.Fatalf("%s: %v\n%s", what, err, out)
	}
}

// repoRoot returns the root folder of the repository.
func repoRoot() string {
	dir, err := filepath.Abs(filepath.Join(packageDir(), "..", ".."))
	if err != nil {
		return filepath.Join(packageDir(), "..", "..")
	}
	return dir
}

// sdkMissing skips the test because a program of the SDK tests is
// missing, or fails it with SANDPIT_E2E_REQUIRE=1.
func sdkMissing(t *testing.T, format string, args ...any) {
	t.Helper()
	if os.Getenv("SANDPIT_E2E_REQUIRE") == "1" {
		t.Fatalf(format+" (SANDPIT_E2E_REQUIRE=1 makes this a failure)", args...)
	}
	t.Skipf(format, args...)
}

// sdkProgram returns the absolute path of a program: the variable envName
// when it is set, else the first of names in PATH.
func sdkProgram(t *testing.T, envName string, names ...string) string {
	t.Helper()
	if p := os.Getenv(envName); envName != "" && p != "" {
		abs, err := filepath.Abs(p)
		if err == nil {
			if fi, err := os.Stat(abs); err == nil && isExecutableFile(fi) {
				return abs
			}
		}
		sdkMissing(t, "%s=%s is not an executable file", envName, p)
		return ""
	}
	for _, name := range names {
		if p, err := exec.LookPath(name); err == nil {
			if abs, err := filepath.Abs(p); err == nil {
				return abs
			}
		}
	}
	if envName == "" {
		sdkMissing(t, "no %s in PATH", strings.Join(names, " or "))
	} else {
		sdkMissing(t, "no %s in PATH: put it in PATH, or set %s", strings.Join(names, " or "), envName)
	}
	return ""
}

// copyTypeScriptSDK copies sdk/typescript into a new folder in the
// temporary folder of the run, with no node_modules and no dist. It links
// the node_modules of sdk/typescript into the copy, or runs npm ci in the
// copy when that node_modules is missing or old.
func copyTypeScriptSDK(t *testing.T, npm string) (string, error) {
	t.Helper()
	src := filepath.Join(repoRoot(), "sdk", "typescript")
	if _, err := os.Stat(filepath.Join(src, "package.json")); err != nil {
		return "", err
	}
	dst, err := os.MkdirTemp(suite.tmp, "sdk-typescript-")
	if err != nil {
		return "", err
	}
	if err := copySDKTree(src, dst, "node_modules", "dist"); err != nil {
		return "", err
	}
	err = linkNodeModules(src, dst)
	if err == nil {
		return dst, nil
	}
	t.Logf("the copy of sdk/typescript cannot use its node_modules (%v), so npm ci runs in the copy", err)
	out := newSDKOutput("")
	env := append(sdkBaseEnv(), npmEnv(npm)...)
	if err := runProgram(dst, env, out, sdkSetupTimeout, npm, "ci", "--ignore-scripts"); err != nil {
		return "", fmt.Errorf("npm ci --ignore-scripts in %s: %v\n%s", dst, err, out)
	}
	return dst, nil
}

// copySDKTree copies the folders and the regular files of src into the
// folder dst, which exists. It does not copy the folders of src with the
// names in skip, or symbolic links. The copy has at most sdkMaxCopy bytes.
func copySDKTree(src, dst string, skip ...string) error {
	var total int64
	return filepath.WalkDir(src, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(src, path)
		if err != nil || rel == "." {
			return err
		}
		if d.IsDir() && slices.Contains(skip, rel) {
			return fs.SkipDir
		}
		target := filepath.Join(dst, rel)
		switch {
		case d.IsDir():
			return os.Mkdir(target, 0o755)
		case d.Type().IsRegular():
			fi, err := d.Info()
			if err != nil {
				return err
			}
			if total += fi.Size(); total > sdkMaxCopy {
				return fmt.Errorf("%s has more than %d bytes", src, sdkMaxCopy)
			}
			return copyFile(path, target)
		default:
			return nil
		}
	})
}

// copyFile copies the regular file src to the new file dst.
func copyFile(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		return err
	}
	return out.Close()
}

// linkNodeModules makes the folder node_modules in dst, with a symbolic
// link to each entry of src/node_modules. The caches of vite and vitest
// are not linked: vitest makes them in the copy. It returns an error when
// src/node_modules is not newer than src/package-lock.json, as the
// Makefile does.
func linkNodeModules(src, dst string) error {
	nm := filepath.Join(src, "node_modules")
	lock, err := os.Stat(filepath.Join(src, "package-lock.json"))
	if err != nil {
		return err
	}
	stamp, err := os.Stat(filepath.Join(nm, ".package-lock.json"))
	if err != nil {
		return err
	}
	if !stamp.ModTime().After(lock.ModTime()) {
		return errors.New("node_modules is older than package-lock.json")
	}
	entries, err := os.ReadDir(nm)
	if err != nil {
		return err
	}
	out := filepath.Join(dst, "node_modules")
	if err := os.Mkdir(out, 0o755); err != nil {
		return err
	}
	for _, e := range entries {
		name := e.Name()
		// .vite, .vite-temp, .vitest-cache and .cache.
		if strings.HasPrefix(name, ".vite") || name == ".cache" {
			continue
		}
		if err := os.Symlink(filepath.Join(nm, name), filepath.Join(out, name)); err != nil {
			_ = os.RemoveAll(out)
			return err
		}
	}
	return nil
}

// findSDKPython returns a Python program with the packages of
// requirements-dev.txt of the Python SDK in dir: SANDPIT_E2E_SDK_PYTHON,
// else the program of .cache/sdk-venv, else the program of a new virtual
// environment in the temporary folder of the run.
func findSDKPython(t *testing.T, dir string) string {
	t.Helper()
	if os.Getenv("SANDPIT_E2E_SDK_PYTHON") != "" {
		return sdkProgram(t, "SANDPIT_E2E_SDK_PYTHON")
	}
	py, err := freshVenv(filepath.Join(repoRoot(), ".cache", "sdk-venv"), dir)
	if err == nil {
		return py
	}
	t.Logf("the virtual environment of make sdk-test cannot be used (%v), so the test makes one", err)
	base := sdkProgram(t, "", "python3", "python")
	venv := filepath.Join(suite.tmp, "sdk-venv")
	py = venvProgram(venv)
	env := sdkBaseEnv()
	out := newSDKOutput("")
	if err := runProgram(dir, env, out, sdkSetupTimeout, base, "-m", "venv", venv); err != nil {
		t.Fatalf("python -m venv %s: %v\n%s", venv, err, out)
	}
	out = newSDKOutput("")
	if err := runProgram(dir, env, out, sdkSetupTimeout, py, "-m", "pip", "install", "--quiet",
		"--disable-pip-version-check", "--require-hashes", "-r", "requirements-dev.txt"); err != nil {
		t.Fatalf("pip install -r requirements-dev.txt in %s: %v\n%s", venv, err, out)
	}
	return py
}

// venvProgram returns the Python program of the virtual environment venv.
func venvProgram(venv string) string {
	if runtime.GOOS == "windows" {
		return filepath.Join(venv, "Scripts", "python.exe")
	}
	return filepath.Join(venv, "bin", "python")
}

// freshVenv returns the Python program of the virtual environment venv of
// make sdk-test. It returns an error when the stamp file of the Makefile
// is missing, or older than requirements-dev.txt or pyproject.toml of the
// Python SDK in dir.
func freshVenv(venv, dir string) (string, error) {
	stamp, err := os.Stat(filepath.Join(venv, ".sandpit-installed"))
	if err != nil {
		return "", err
	}
	for _, name := range []string{"requirements-dev.txt", "pyproject.toml"} {
		fi, err := os.Stat(filepath.Join(dir, name))
		if err != nil {
			return "", err
		}
		if fi.ModTime().After(stamp.ModTime()) {
			return "", fmt.Errorf("%s is newer than %s", name, venv)
		}
	}
	py := venvProgram(venv)
	if fi, err := os.Stat(py); err != nil || !isExecutableFile(fi) {
		return "", fmt.Errorf("%s is not an executable file", py)
	}
	return py, nil
}

// sdkBaseEnv returns the environment of the test process without the
// SANDPIT_ variables, so that no variable of the run reaches an SDK.
func sdkBaseEnv() []string {
	var env []string
	for _, kv := range os.Environ() {
		if k, _, _ := strings.Cut(kv, "="); strings.HasPrefix(strings.ToUpper(k), "SANDPIT_") {
			continue
		}
		env = append(env, kv)
	}
	return env
}

// sdkEnv returns the environment of an SDK run against the target: the
// variables of sdkBaseEnv, extra, and the variables of the e2e tests of
// the SDKs. A later variable replaces an earlier one with the same name.
func sdkEnv(target sdkTarget, extra ...string) []string {
	env := append(sdkBaseEnv(), extra...)
	env = append(env,
		"SANDPIT_HOST="+target.host,
		"SANDPIT_E2E_REQUIRE=1",
		"SANDPIT_E2E_TEMPLATE="+suite.template,
		"NO_COLOR=1")
	if target.token != "" {
		env = append(env, "SANDPIT_TOKEN="+target.token)
	}
	return append(env, target.env...)
}

// npmEnv returns the variables for npm: the folder of npm first in PATH,
// an npm cache in the temporary folder of the run, and no log files, no
// audit and no update check.
func npmEnv(npm string) []string {
	return []string{
		"PATH=" + filepath.Dir(npm) + string(os.PathListSeparator) + os.Getenv("PATH"),
		"npm_config_cache=" + filepath.Join(suite.tmp, "npm-cache"),
		"npm_config_logs_max=0",
		"npm_config_audit=false",
		"npm_config_fund=false",
		"npm_config_update_notifier=false",
	}
}

// runSDK runs an SDK program and returns its output. It fails the test
// when the program fails, and marks the test failed when the output holds
// secret.
func runSDK(t *testing.T, what, dir string, env []string, secret, prog string, args ...string) *sdkOutput {
	t.Helper()
	out := newSDKOutput(secret)
	err := runProgram(dir, env, out, sdkTimeout, prog, args...)
	if out.holdsSecret() {
		t.Errorf("the output of %s holds the API token", what)
	}
	if err != nil {
		t.Fatalf("%s: %v\n%s", what, err, out)
	}
	return out
}

// runProgram runs prog in the folder dir with the environment env, and
// writes its output to out. The program runs in a process group of its
// own: at the time limit, the harness ends the group.
func runProgram(dir string, env []string, out io.Writer, timeout time.Duration, prog string, args ...string) error {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, prog, args...)
	cmd.Dir = dir
	cmd.Env = env
	cmd.Stdout, cmd.Stderr = out, out
	cmd.SysProcAttr = daemonProcAttr()
	cmd.Cancel = func() error { return killProcessGroup(cmd.Process.Pid) }
	cmd.WaitDelay = 10 * time.Second
	err := cmd.Run()
	if ctx.Err() != nil {
		return fmt.Errorf("it did not stop in %v and was killed", timeout)
	}
	return err
}

// sdkOutput keeps the end of the output of a program, at most
// sdkMaxOutput bytes. It also tells if the whole output had the secret.
type sdkOutput struct {
	mu     sync.Mutex
	secret []byte
	buf    []byte
	cut    bool
	found  bool
}

func newSDKOutput(secret string) *sdkOutput {
	return &sdkOutput{secret: []byte(secret)}
}

func (o *sdkOutput) Write(p []byte) (int, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	// The kept output ends with the bytes before p, so a secret across
	// two writes is found too.
	from := len(o.buf)
	if n := len(o.secret); n > 0 {
		from = max(0, from-(n-1))
	}
	o.buf = append(o.buf, p...)
	if len(o.secret) > 0 && bytes.Contains(o.buf[from:], o.secret) {
		o.found = true
	}
	if over := len(o.buf) - sdkMaxOutput; over > 0 {
		o.buf = append(o.buf[:0], o.buf[over:]...)
		o.cut = true
	}
	return len(p), nil
}

// holdsSecret tells if the output had the secret.
func (o *sdkOutput) holdsSecret() bool {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.found
}

// String returns the kept output for the test log, safe for a terminal:
// the output can have text from a guest. When the output had the secret,
// it returns no output.
func (o *sdkOutput) String() string {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.found {
		return "(the output is not shown, because it holds the API token)"
	}
	s := termtext.Clean(string(o.buf), 0)
	if o.cut {
		s = "(the start of the output is cut)\n" + s
	}
	return s
}

// readReport reads a report file of vitest or pytest, at most
// sdkMaxReport bytes.
func readReport(path string) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, sdkMaxReport+1))
	if err != nil {
		return nil, err
	}
	if len(data) > sdkMaxReport {
		return nil, fmt.Errorf("%s has more than %d bytes", path, sdkMaxReport)
	}
	return data, nil
}

// checkCounts checks the test counts of a report: at least atLeast tests,
// and all passed.
func checkCounts(total, passed, failed, skipped, atLeast int) error {
	if total < atLeast || passed != total || failed != 0 || skipped != 0 {
		return fmt.Errorf("the report has %d tests: %d passed, %d failed, %d skipped; want at least %d tests, and all passed",
			total, passed, failed, skipped, atLeast)
	}
	return nil
}

// vitestReport is the part of the JSON report of vitest that the tests
// check. Pending tests are skipped tests.
type vitestReport struct {
	NumTotalTests   int  `json:"numTotalTests"`
	NumPassedTests  int  `json:"numPassedTests"`
	NumFailedTests  int  `json:"numFailedTests"`
	NumPendingTests int  `json:"numPendingTests"`
	NumTodoTests    int  `json:"numTodoTests"`
	Success         bool `json:"success"`
}

// checkVitestReport checks the JSON report of vitest in path: at least
// atLeast tests, and all passed.
func checkVitestReport(path string, atLeast int) error {
	data, err := readReport(path)
	if err != nil {
		return err
	}
	var r vitestReport
	if err := json.Unmarshal(data, &r); err != nil {
		return fmt.Errorf("the JSON report of vitest: %w", err)
	}
	if err := checkCounts(r.NumTotalTests, r.NumPassedTests, r.NumFailedTests, r.NumPendingTests+r.NumTodoTests, atLeast); err != nil {
		return err
	}
	if !r.Success {
		return errors.New("the JSON report of vitest has success false")
	}
	return nil
}

// junitReport is the part of a JUnit XML report that the tests check. The
// root element is testsuites with testsuite elements, or one testsuite.
type junitReport struct {
	XMLName  xml.Name
	Tests    int           `xml:"tests,attr"`
	Failures int           `xml:"failures,attr"`
	Errors   int           `xml:"errors,attr"`
	Skipped  int           `xml:"skipped,attr"`
	Suites   []junitReport `xml:"testsuite"`
}

// checkJUnitReport checks the JUnit XML report of pytest in path: at
// least atLeast tests, and all passed.
func checkJUnitReport(path string, atLeast int) error {
	data, err := readReport(path)
	if err != nil {
		return err
	}
	var r junitReport
	if err := xml.Unmarshal(data, &r); err != nil {
		return fmt.Errorf("the JUnit report of pytest: %w", err)
	}
	if r.XMLName.Local == "testsuites" {
		sum := junitReport{}
		for _, s := range r.Suites {
			sum.Tests += s.Tests
			sum.Failures += s.Failures
			sum.Errors += s.Errors
			sum.Skipped += s.Skipped
		}
		r = sum
	}
	failed := r.Failures + r.Errors
	return checkCounts(r.Tests, r.Tests-failed-r.Skipped, failed, r.Skipped, atLeast)
}
