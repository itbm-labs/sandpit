package cli

import (
	"errors"
	"strings"
	"testing"
)

// TestDaemonStartStopOtherHost checks that daemon start and stop refuse a
// --host or SANDPIT_HOST that is not the socket of the local daemon: start
// would start a daemon on the default socket and wait for another one, and
// stop would stop the local daemon.
func TestDaemonStartStopOtherHost(t *testing.T) {
	h := newHarness(t)
	host := newFakeHost(t)
	host.stats["/usr/bin/systemctl"] = true
	host.run = func(name string, args ...string) (string, error) { return "", nil }
	h.probes = host.probes(t)
	other := "unix:///tmp/sandpit-other-" + t.Name() + ".sock"
	for _, args := range [][]string{
		{"daemon", "start"},
		{"daemon", "stop"},
		{"--host", other, "daemon", "start"},
		{"--host", other, "daemon", "stop"},
	} {
		h.env["SANDPIT_HOST"] = other
		if args[0] == "--host" {
			h.env["SANDPIT_HOST"] = ""
		}
		code := h.run(args...)
		if code != 125 || !strings.Contains(h.errs(), "manages only the local daemon at "+h.paths.Socket()) ||
			!strings.Contains(h.errs(), "SANDPIT_RUNTIME_DIR") {
			t.Errorf("sandpit %s: exit %d, stderr %q", strings.Join(args, " "), code, h.errs())
		}
	}
	for _, c := range host.commands() {
		if strings.HasPrefix(c, "systemctl --user start") || strings.HasPrefix(c, "systemctl --user stop") {
			t.Errorf("ran %q", c)
		}
	}
	// The socket of the local daemon, given as --host, is fine.
	h.env["SANDPIT_HOST"] = ""
	host.run = func(name string, args ...string) (string, error) {
		if strings.Join(args, " ") == "--user is-active --quiet sandpitd" {
			return "", errors.New("inactive")
		}
		return "", nil
	}
	h.probes = host.probes(t)
	h.mustRun(0, "--host", socketHost(h.paths.Socket()), "daemon", "stop")
}
