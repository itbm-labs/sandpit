package cli

import "testing"

// TestEnvGate checks that "sandpit env up" and "sandpit env down" give exit
// code 125 and the roadmap message. The change that ships environment files
// deletes this file, together with later_env.go.
func TestEnvGate(t *testing.T) {
	h := newHarness(t)
	for _, args := range [][]string{
		{"env", "up"},
		{"env", "down"},
		{"env", "up", "--file", "sandpit.yaml"},
	} {
		checkPhaseGate(t, h, "Environment files (sandpit.yaml) support", 3, args...)
	}
}
