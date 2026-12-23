//go:build linux

package main

import (
	"bytes"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// runMainEnv makes the test binary run main in place of the tests.
const runMainEnv = "SANDPIT_INIT_TEST_RUN_MAIN"

func TestMain(m *testing.M) {
	if os.Getenv(runMainEnv) == "1" {
		main()
	}
	os.Exit(m.Run())
}

// runAs runs main of the test binary with the program name name, and
// returns the exit code, stdout and stderr.
func runAs(t *testing.T, name string, args ...string) (int, string, string) {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(t.TempDir(), name)
	if err := os.Symlink(exe, link); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(link, args...)
	cmd.Env = append(os.Environ(), runMainEnv+"=1")
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	err = cmd.Run()
	var ee *exec.ExitError
	switch {
	case err == nil:
		return 0, stdout.String(), stderr.String()
	case errors.As(err, &ee):
		return ee.ExitCode(), stdout.String(), stderr.String()
	default:
		t.Fatal(err)
		return -1, "", ""
	}
}

// With the program name "sandpit-browser", sandpit-init runs as the
// BROWSER shim. With the program name "sandpit-sftp-server", it runs as
// the SFTP child of the SSH server. With another name, it runs as the
// guest agent.
func TestProgramName(t *testing.T) {
	if code, stdout, _ := runAs(t, "sandpit-browser", "--help"); code != 0 || !strings.HasPrefix(stdout, "Usage: sandpit-browser URL") {
		t.Errorf("sandpit-browser --help: exit code %d, stdout %q", code, stdout)
	}
	if code, _, stderr := runAs(t, "sandpit-browser"); code != 2 || !strings.HasPrefix(stderr, "Usage: sandpit-browser URL") {
		t.Errorf("sandpit-browser with no URL: exit code %d, stderr %q", code, stderr)
	}
	if code, _, stderr := runAs(t, "sandpit-browser", "https://example.com/\x1b"); code != 1 || stderr != "sandpit-browser: The URL has a control character.\n" {
		t.Errorf("sandpit-browser with a bad URL: exit code %d, stderr %q", code, stderr)
	}
	if code, _, stderr := runAs(t, "sandpit-sftp-server", "--uid=1"); code != 2 || stderr != "sandpit-sftp-server: the group ID is not valid\n" {
		t.Errorf("sandpit-sftp-server with no group: exit code %d, stderr %q", code, stderr)
	}
	if code, _, stderr := runAs(t, "sandpit-sftp-server", "--uid=1", "--gid=1", "extra"); code != 2 || stderr != "sandpit-sftp-server: the arguments are not valid\n" {
		t.Errorf("sandpit-sftp-server extra: exit code %d, stderr %q", code, stderr)
	}
	if code, _, stderr := runAs(t, "sandpit-init", "extra"); code != 2 || !strings.Contains(stderr, `unexpected argument "extra"`) {
		t.Errorf("sandpit-init extra: exit code %d, stderr %q", code, stderr)
	}
}
