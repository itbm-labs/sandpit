//go:build e2e

// Package e2e has the end-to-end tests of Sandpit. The tests start real
// sandpitd daemons and real sandboxes, and use the sandpit CLI and the Go
// SDK as a user does.
//
// Run the tests with "make e2e", or with:
//
//	go test -tags e2e -v -count=1 -timeout 30m ./test/e2e/...
//
// The benchmarks have the build tags e2e and bench. Run them with
// "make bench".
//
// The tests read these environment variables:
//
//   - SANDPIT_E2E_BACKEND: the backend of the test sandboxes: gvisor (the
//     default), libkrun, vz or openvmm. The value microvm selects libkrun
//     on Linux, vz on macOS and openvmm on Windows. The harness writes it
//     to the backend setting. A test for one backend only calls
//     requireBackend.
//   - SANDPIT_E2E_RUNSC: the runsc binary. The default is runsc in PATH.
//     With no runsc, each test of the gvisor backend skips. A value that is
//     not an executable file counts as no runsc.
//   - SANDPIT_E2E_REQUIRE: when it is 1, a missing backend (runsc for
//     gvisor, /dev/kvm for libkrun, the Windows Hypervisor Platform for
//     openvmm) is a failure and not a skip. CI sets it.
//   - SANDPIT_E2E_UPSTREAM_CA: a PEM file with the CA certificates of a TLS
//     proxy between the host and the internet. The harness writes it to
//     network.upstream_ca_file.
//   - SANDPIT_E2E_TEMPLATE: the template of the test sandboxes. The default
//     is alpine:3.22.
//   - SANDPIT_E2E_BIN: the folder with sandpit, sandpitd, sandpit-vmm and
//     sandpit-init. The default is the bin folder of the repository. On
//     Windows, the programs have the .exe suffix, and the folder does not
//     need sandpit-init: the daemon also finds it in lib\guest\<arch>
//     next to the folder (see the openvmm backend).
//   - SANDPIT_E2E_OPENVMM: the openvmm.exe program of the openvmm backend
//     on Windows. The harness writes it to microvm.openvmm_path. When it
//     is not set, the daemon finds openvmm.exe next to sandpitd.exe.
//   - SANDPIT_E2E_SSHD: the sshd program of OpenSSH, for example
//     /usr/sbin/sshd. The tests over SSH (StartSSHD) start it on
//     127.0.0.1 as the user of the tests, and they need ssh in PATH. When
//     the variable is not set, these tests skip. When it is set but sshd
//     or ssh does not work, they skip, or fail with SANDPIT_E2E_REQUIRE=1.
//   - SANDPIT_E2E_MOTO: 1, or the URL of a moto server (a local server of
//     the AWS API). TestCredentialHelperAWS needs it, and skips when it is
//     not set. With 1, the test starts moto_server from PATH.
//   - SANDPIT_E2E_ORG, SANDPIT_E2E_ORG_BUNDLES and SANDPIT_E2E_ORG_PREPARE:
//     the tests of the organisation policy (see org_test.go). Without
//     SANDPIT_E2E_ORG=1, these tests skip.
//   - SANDPIT_E2E_KIT_TCK and SANDPIT_E2E_KIT_TCK_OUT: the kit conformance
//     suites (see kits_tck_test.go). Without SANDPIT_E2E_KIT_TCK=1,
//     TestKitTCK skips.
//   - SANDPIT_E2E_<NAME>: a built copy of the program in testdata/<name>,
//     for example SANDPIT_E2E_EUID, SANDPIT_E2E_PORTSRV,
//     SANDPIT_E2E_SSHAGENT and SANDPIT_E2E_FSBENCH. When it is not set,
//     staticProgram builds the program with go.
//   - SANDPIT_E2E_BASE_TEMPLATE: the template of BenchmarkStart/base.
//   - SANDPIT_E2E_DOCKER_TEMPLATE: the template of the Docker Engine tests.
//     The default is defaultDockerTemplate.
//   - SANDPIT_E2E_GIT_TEMPLATE: the template of the clone mode tests. The
//     default is defaultGitTemplate.
//   - SANDPIT_E2E_AGENT_TEMPLATES: the templates of the agent smoke tests,
//     as AGENT=REF items with commas between them. A smoke test skips
//     when its agent is not in the list.
//   - SANDPIT_E2E_BASE_TEMPLATES: the base templates of TestBaseTemplates,
//     as NAME=REF items with commas between them. The names are slim,
//     docker and full.
//   - SANDPIT_E2E_LOGS: a folder. When a test fails, or the shared daemon
//     does not start or stop, the harness copies the logs of the daemon, of
//     the microVM helpers and of the plug-ins to this folder. CI sets it,
//     and keeps the folder as an artefact.
//   - SANDPIT_TEST_REQUIRE_IPV6: when it is set (to a value that is not
//     empty), a host with no IPv6 makes a test of IPv6 fail and not skip.
//
// Each daemon has its own folders (SANDPIT_CONFIG_DIR, SANDPIT_DATA_DIR,
// SANDPIT_STATE_DIR and SANDPIT_RUNTIME_DIR). Most tests share one daemon
// (Shared). A test that stops or restarts a daemon makes its own daemon
// (NewDaemon).
//
// The harness also runs on Windows with the openvmm backend. There, the
// SDK and the CLI connect to the named pipe of each daemon, a stop of the
// daemon uses POST /v1/system/shutdown (Windows has no SIGTERM), and a
// reload restarts the daemon (Windows has no SIGHUP). Each daemon keeps
// its secrets in a file in its own folders, not in the Credential Manager
// of the user. The harness has no pseudo terminal on Windows, so the
// tests that need one skip there (see StartTerm).
package e2e

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// defaultTemplate is the template of the test sandboxes. It is small, and
// its BusyBox has sh, wget and nslookup.
const defaultTemplate = "alpine:3.22"

// binaries are the programs that the harness needs in the bin folder,
// with the suffix of programFile. The daemon finds sandpit-vmm and
// sandpit-init next to sandpitd. sandpit-init is a Linux program for the
// guest. On Windows, the daemon also finds it in lib\guest\<arch>, so the
// harness does not need it in the bin folder there.
var binaries = hostBinaries(runtime.GOOS)

// hostBinaries returns the file names of binaries for the operating
// system goos.
func hostBinaries(goos string) []string {
	if goos == "windows" {
		return []string{"sandpit.exe", "sandpitd.exe", "sandpit-vmm.exe"}
	}
	return []string{"sandpit", "sandpitd", "sandpit-vmm", "sandpit-init"}
}

// programFile returns the file name of the host program name: name with
// the .exe suffix on Windows.
func programFile(name string) string { return name + exeSuffix }

// suite is the configuration of the test run. TestMain sets it.
var suite struct {
	// binDir is the folder with the binaries.
	binDir string
	// backend is the backend of the test sandboxes (SANDPIT_E2E_BACKEND).
	backend string
	// runsc is the runsc binary, or empty when the backend is not gvisor
	// and the host has no runsc.
	runsc string
	// upstreamCA is the PEM file for network.upstream_ca_file, or empty.
	upstreamCA string
	// openvmm is the file for microvm.openvmm_path (SANDPIT_E2E_OPENVMM),
	// or empty.
	openvmm string
	// template is the template reference of the test sandboxes.
	template string
	// root tells if the tests run as root.
	root bool
	// uid and gid are the IDs of the test process.
	uid, gid int
	// skip is the reason to skip all tests, or empty.
	skip string
	// tmp is a folder for the files of the whole run.
	tmp string
}

func TestMain(m *testing.M) {
	if err := setup(); err != nil {
		fmt.Fprintf(os.Stderr, "e2e: %v\n", err)
		os.Exit(1)
	}
	code := m.Run()
	if err := teardown(code != 0); err != nil {
		fmt.Fprintf(os.Stderr, "e2e: %v\n", err)
		if code == 0 {
			code = 1
		}
	}
	os.Exit(code)
}

// setup reads the environment and checks the binaries.
func setup() error {
	suite.uid, suite.gid = os.Getuid(), os.Getgid()
	suite.root = os.Geteuid() == 0
	suite.template = strings.TrimSpace(os.Getenv("SANDPIT_E2E_TEMPLATE"))
	if suite.template == "" {
		suite.template = defaultTemplate
	}

	var err error
	if suite.backend, err = parseBackend(os.Getenv("SANDPIT_E2E_BACKEND")); err != nil {
		return err
	}
	runsc, why := findRunsc()
	msg := ""
	switch {
	case suite.backend == backendGVisor && runsc == "":
		msg = "gVisor runsc is not available: " + why
	case suite.backend != backendGVisor:
		if reason := backendMissing(suite.backend); reason != "" {
			msg = "the " + suite.backend + " backend is not available: " + reason
		}
	}
	if msg != "" {
		if os.Getenv("SANDPIT_E2E_REQUIRE") == "1" {
			return errors.New(msg + " (SANDPIT_E2E_REQUIRE=1 makes this a failure)")
		}
		suite.skip = msg
		fmt.Fprintf(os.Stderr, "e2e: %s; all tests skip (set SANDPIT_E2E_REQUIRE=1 to make this a failure)\n", msg)
		return nil
	}
	suite.runsc = runsc

	if suite.binDir, err = findBinDir(); err != nil {
		return err
	}
	if ca := os.Getenv("SANDPIT_E2E_UPSTREAM_CA"); ca != "" {
		abs, err := filepath.Abs(ca)
		if err != nil {
			return fmt.Errorf("SANDPIT_E2E_UPSTREAM_CA: %w", err)
		}
		if _, err := os.ReadFile(abs); err != nil {
			return fmt.Errorf("SANDPIT_E2E_UPSTREAM_CA: %w", err)
		}
		suite.upstreamCA = abs
	}
	if exe := os.Getenv("SANDPIT_E2E_OPENVMM"); exe != "" {
		abs, err := filepath.Abs(exe)
		if err != nil {
			return fmt.Errorf("SANDPIT_E2E_OPENVMM: %w", err)
		}
		if fi, err := os.Stat(abs); err != nil || !fi.Mode().IsRegular() {
			return fmt.Errorf("SANDPIT_E2E_OPENVMM (%s) is not a file", exe)
		}
		suite.openvmm = abs
	}
	if suite.tmp, err = os.MkdirTemp("", "sandpit-e2e-run-"); err != nil {
		return err
	}
	return nil
}

// teardown stops the shared daemon and removes the files of the run.
func teardown(failed bool) error {
	err := stopShared(failed)
	if suite.tmp != "" {
		_ = os.RemoveAll(suite.tmp)
	}
	return err
}

// findRunsc returns the runsc binary: SANDPIT_E2E_RUNSC, else runsc in
// PATH. When there is no usable runsc, it returns "" and the reason.
func findRunsc() (path, why string) {
	if p := os.Getenv("SANDPIT_E2E_RUNSC"); p != "" {
		abs, err := filepath.Abs(p)
		if err != nil {
			return "", fmt.Sprintf("SANDPIT_E2E_RUNSC is %q: %v", p, err)
		}
		fi, err := os.Stat(abs)
		if err != nil {
			return "", fmt.Sprintf("SANDPIT_E2E_RUNSC is %q: %v", p, err)
		}
		if !isExecutableFile(fi) {
			return "", fmt.Sprintf("SANDPIT_E2E_RUNSC is %q, which is not an executable file", abs)
		}
		return abs, ""
	}
	p, err := exec.LookPath("runsc")
	if err != nil {
		return "", "set SANDPIT_E2E_RUNSC, or put runsc in PATH"
	}
	abs, err := filepath.Abs(p)
	if err != nil {
		return "", fmt.Sprintf("runsc in PATH (%s): %v", p, err)
	}
	return abs, ""
}

// findBinDir returns the folder with the binaries: SANDPIT_E2E_BIN, else
// the bin folder of the repository.
func findBinDir() (string, error) {
	dir := os.Getenv("SANDPIT_E2E_BIN")
	from := "SANDPIT_E2E_BIN"
	if dir == "" {
		from = "the bin folder of the repository"
		if _, file, _, ok := runtime.Caller(0); ok && filepath.IsAbs(file) {
			dir = filepath.Join(filepath.Dir(file), "..", "..", "bin")
		} else {
			dir = filepath.Join("..", "..", "bin")
		}
	}
	abs, err := filepath.Abs(dir)
	if err != nil {
		return "", err
	}
	var missing []string
	for _, b := range binaries {
		fi, err := os.Stat(filepath.Join(abs, b))
		if err != nil || !isExecutableFile(fi) {
			missing = append(missing, b)
		}
	}
	if len(missing) > 0 {
		return "", fmt.Errorf("%s (%s) does not have %s: run \"make build\", or set SANDPIT_E2E_BIN to the folder with the binaries",
			from, abs, strings.Join(missing, ", "))
	}
	return abs, nil
}

// requireSuite skips the test when the run has no backend.
func requireSuite(t testing.TB) {
	t.Helper()
	if suite.skip != "" {
		t.Skip(suite.skip)
	}
}
