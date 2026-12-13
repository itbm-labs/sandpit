//go:build e2e

package e2e

import "testing"

// TestReviewGate checks that review mode gives exit code 125 and the
// roadmap message in the CLI. The API serves review mode, but the CLI
// gates it until the review commands come. The change that adds the
// review mode e2e tests deletes this file.
func TestReviewGate(t *testing.T) {
	d := Shared(t)
	ws := NewWorkspace(t)
	name := UniqueName("rv")
	for _, args := range [][]string{
		{"diff", "some-sandbox"},
		{"apply", "some-sandbox"},
		{"create", "shell", ws, "--template", Template(), "--mode", "review", "--name", name},
	} {
		checkPhaseGate(t, d, "Review mode", 3, args...)
	}
	checkNoSandbox(t, d, name)
}
