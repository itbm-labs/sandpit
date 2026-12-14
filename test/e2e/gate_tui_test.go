//go:build e2e

package e2e

import "testing"

// TestPhaseGateTUI checks that sandpit tui gives exit code 125 and the
// roadmap message. The change that ships the TUI dashboard deletes or
// rewrites this file.
func TestPhaseGateTUI(t *testing.T) {
	d := Shared(t)
	checkPhaseGate(t, d, "The TUI dashboard", 4, "tui")
}
