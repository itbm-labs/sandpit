package cli

import "testing"

// TestPhaseGateRemote checks the gates of remote host access: sandpit
// system dial-stdio, and an ssh:// or tcp:// host in --host or in
// SANDPIT_HOST. The change that ships remote host access deletes this file
// and later_remote.go, and also the gate of these hosts in app.client.
func TestPhaseGateRemote(t *testing.T) {
	const feature = "Remote host access (ssh:// and tcp://)"
	h := newHarness(t)
	for _, args := range [][]string{
		{"system", "dial-stdio"},
		{"--host", "ssh://me@server", "ls"},
		{"--host", "tcp://server:2376", "ls"},
	} {
		checkPhaseGate(t, h, feature, 4, args...)
	}
	h.env["SANDPIT_HOST"] = "ssh://me@server"
	checkPhaseGate(t, h, feature, 4, "ls")
}
