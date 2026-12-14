package cli

import "testing"

// TestPhaseGateKit checks the gate of sandpit kit. The change that ships
// kit support deletes this file and later_kit.go.
func TestPhaseGateKit(t *testing.T) {
	h := newHarness(t)
	checkPhaseGate(t, h, "Kit support", 4, "kit", "add", "x")
}
