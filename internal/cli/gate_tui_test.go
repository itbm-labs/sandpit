package cli

import "testing"

// TestPhaseGateTUI checks the gate of sandpit tui. The change that ships
// the TUI dashboard deletes this file and later_tui.go.
func TestPhaseGateTUI(t *testing.T) {
	h := newHarness(t)
	checkPhaseGate(t, h, "The TUI dashboard", 4, "tui")
}
