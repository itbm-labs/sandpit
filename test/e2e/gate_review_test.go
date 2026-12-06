//go:build e2e

package e2e

import (
	"testing"

	"github.com/itbm/sandpit/pkg/api"
)

// TestReviewGate checks that review mode gives exit code 125 and the
// roadmap message in the CLI, and the code not_implemented in the API. The
// change that adds the review mode e2e tests deletes this file.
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
	// The API refuses review mode too.
	mode := api.Review
	err := createRefused(t, d, api.SandboxCreate{Agent: "shell", Workspace: &ws, Mode: &mode})
	checkAPIPhaseError(t, err, "Review mode", 3)
	checkNoSandbox(t, d, name)
}
