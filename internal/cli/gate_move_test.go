package cli

import "testing"

// TestPhaseGateMove checks the gate of sandpit move. The change that ships
// the move of a sandbox between hosts deletes this file and later_move.go.
func TestPhaseGateMove(t *testing.T) {
	h := newHarness(t)
	checkPhaseGate(t, h, "Moving a sandbox between hosts", 4, "move", "box", "server")
}
