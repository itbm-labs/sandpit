//go:build desktope2e

// Package e2e has the end-to-end tests of the desktop app. The tests run
// the real app under Xvfb, on a private D-Bus session bus, against a fake
// daemon (package clienttest and the command sandpit-desktop-fake), and
// some tests against a real sandpitd. Two of these use the gVisor backend.
//
// Run the tests on Linux with "make desktop-frontend desktop-e2e", or
// with:
//
//	cd desktop && go test -tags desktope2e -v -count=1 -timeout 30m ./test/e2e/...
//
// The tests need Xvfb and dbus-daemon, GTK 4 and WebKitGTK 6.0, and the
// built front end (make desktop-frontend). TestDesktopTerminalClipboard
// also needs xdotool and xclip. The test package starts its own Xvfb
// server, so it does not need xvfb-run. Each test starts its own
// private bus (package dbustest), with a fake tray watcher and a fake
// notification server where the test needs them.
//
// The tests build these programs with go into a temporary folder, from
// the desktop module of this repository:
//
//   - sandpit-desktop: the app as a release builds it (tag production);
//   - sandpit-desktop-e2e: the app with the test hook (tags production and
//     desktope2e, see internal/app/e2ehook.go). The tests use the hook to
//     run JavaScript in the windows of the app, through a Unix socket;
//   - sandpit-desktop-fake: the fake daemon with demo data.
//
// The tests read these environment variables:
//
//   - SANDPIT_DESKTOP_E2E_BIN: a folder with the three programs above.
//     The tests then build nothing. Use it to run a test binary (go test
//     -c) as another user.
//   - SANDPIT_DESKTOP_E2E_SHOTS: a folder for the screenshots of the
//     tests (PNG files). The screenshots of docs/desktop.md come from
//     this folder (docs/images/desktop).
//   - SANDPIT_E2E_REQUIRE: when it is 1, a missing Xvfb, dbus-daemon,
//     xdotool, xclip or runsc is a failure and not a skip.
//   - SANDPIT_TEST_REQUIRE_DBUS: when it is 1, a missing dbus-daemon is a
//     failure (package dbustest).
//
// TestDesktopRealDaemon and TestDesktopRealDisplay also read the variables
// of the end-to-end tests of the daemon (test/e2e): SANDPIT_E2E_RUNSC,
// SANDPIT_E2E_UPSTREAM_CA, SANDPIT_E2E_TEMPLATE and SANDPIT_E2E_BIN (see
// realdaemon_test.go). TestDesktopDaemonError also runs a real sandpitd, but
// it needs no gVisor. The app never runs as root, so these tests run only
// as a user that is not root, with a rootless daemon.
// SANDPIT_DESKTOP_E2E_ROOT=1 lets them run as root, with a daemon that
// runs as root, for a host where only root can run gVisor.
// TestDesktopRealDisplay installs TigerVNC with apk in the sandbox, so it
// needs network access to the package hosts of Alpine.
package e2e

import (
	"fmt"
	"os"
	"runtime"
	"testing"
)

// requireEnv is the variable that makes a missing tool a failure.
const requireEnv = "SANDPIT_E2E_REQUIRE"

func TestMain(m *testing.M) {
	if runtime.GOOS != "linux" {
		fmt.Fprintln(os.Stderr, "desktop e2e: the tests run only on Linux; all tests skip")
		os.Exit(0)
	}
	code := m.Run()
	teardown()
	os.Exit(code)
}

// required tells if a missing tool is a failure.
func required() bool { return os.Getenv(requireEnv) == "1" }

// missing skips the test because a tool is missing, or fails it when
// SANDPIT_E2E_REQUIRE is 1.
func missing(t testing.TB, format string, args ...any) {
	t.Helper()
	msg := fmt.Sprintf(format, args...)
	if required() {
		t.Fatalf("%s (%s=1 makes this a failure)", msg, requireEnv)
	}
	t.Skip(msg)
}
