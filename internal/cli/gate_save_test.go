package cli

import "testing"

// TestSaveGate checks that "sandpit template save" gives exit code 125 and
// the roadmap message. The change that ships template save in the CLI
// deletes this file.
func TestSaveGate(t *testing.T) {
	h := newHarness(t)
	checkPhaseGate(t, h, "Saving a sandbox as a template", 3, "template", "save", "box", "t")
}
