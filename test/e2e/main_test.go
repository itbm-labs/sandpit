//go:build e2e

// Package e2e has the end-to-end tests of Sandpit. The tests start real
// sandpitd daemons and real gVisor sandboxes, and use the sandpit CLI and
// the Go SDK as a user does.
//
// Run the tests with "make e2e", or with:
//
//	go test -tags e2e -v -count=1 -timeout 30m ./test/e2e/...
//
// The tests read these environment variables:
//
//   - SANDPIT_E2E_RUNSC: the runsc binary. The default is runsc in PATH.
//     With no runsc, each test skips. A value that is not an executable
//     file counts as no runsc.
//   - SANDPIT_E2E_REQUIRE: when it is 1, a missing runsc is a failure and
//     not a skip. CI sets it.
//   - SANDPIT_E2E_UPSTREAM_CA: a PEM file with the CA certificates of a TLS
//     proxy between the host and the internet. The harness writes it to
//     network.upstream_ca_file.
//   - SANDPIT_E2E_TEMPLATE: the template of the test sandboxes. The default
//     is alpine:3.22.
//   - SANDPIT_E2E_BIN: the folder with sandpit, sandpitd, sandpit-vmm and
//     sandpit-init. The default is the bin folder of the repository.
//   - SANDPIT_E2E_EUID: a built copy of the program in testdata/euid. When
//     it is not set, TestSetuidInGuest builds the program with go.
//
// Each daemon has its own folders (SANDPIT_CONFIG_DIR, SANDPIT_DATA_DIR,
// SANDPIT_STATE_DIR and SANDPIT_RUNTIME_DIR). Most tests share one daemon
// (Shared). A test that stops or restarts a daemon makes its own daemon
// (NewDaemon).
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

// binaries are the programs that the harness needs in the bin folder. The
// daemon finds sandpit-vmm and sandpit-init next to sandpitd.
var binaries = []string{"sandpit", "sandpitd", "sandpit-vmm", "sandpit-init"}

// suite is the configuration of the test run. TestMain sets it.
var suite struct {
	// binDir is the folder with the binaries.
	binDir string
	// runsc is the runsc binary.
	runsc string
	// upstreamCA is the PEM file for network.upstream_ca_file, or empty.
	upstreamCA string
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

	runsc, why := findRunsc()
	if runsc == "" {
		msg := "gVisor runsc is not available: " + why
		if os.Getenv("SANDPIT_E2E_REQUIRE") == "1" {
			return errors.New(msg + " (SANDPIT_E2E_REQUIRE=1 makes this a failure)")
		}
		suite.skip = msg
		fmt.Fprintf(os.Stderr, "e2e: %s; all tests skip (set SANDPIT_E2E_REQUIRE=1 to make this a failure)\n", msg)
		return nil
	}
	suite.runsc = runsc

	var err error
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
		if !fi.Mode().IsRegular() || fi.Mode()&0o111 == 0 {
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
		if err != nil || !fi.Mode().IsRegular() || fi.Mode()&0o111 == 0 {
			missing = append(missing, b)
		}
	}
	if len(missing) > 0 {
		return "", fmt.Errorf("%s (%s) does not have %s: run \"make build\", or set SANDPIT_E2E_BIN to the folder with the binaries",
			from, abs, strings.Join(missing, ", "))
	}
	return abs, nil
}

// requireSuite skips the test when the run has no gVisor.
func requireSuite(t testing.TB) {
	t.Helper()
	if suite.skip != "" {
		t.Skip(suite.skip)
	}
}
