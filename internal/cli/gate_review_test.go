package cli

import "testing"

// TestReviewGate checks that the review mode commands give exit code 125
// and the roadmap message. The change that ships review mode in the CLI
// deletes this file, together with later_review.go.
func TestReviewGate(t *testing.T) {
	h := newHarness(t)
	for _, args := range [][]string{
		{"create", "claude", "--mode", "review"},
		{"run", "claude", "--mode", "review"},
		{"diff", "box"},
		{"apply", "box"},
		{"apply", "box", "src/main.go", "--discard"},
	} {
		checkPhaseGate(t, h, "Review mode", 3, args...)
	}
}
