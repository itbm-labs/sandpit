package cli

import "testing"

// TestOAuthGate checks that "sandpit secret login" gives exit code 125 and
// the roadmap message. The change that ships OAuth login in the CLI deletes
// this file.
func TestOAuthGate(t *testing.T) {
	h := newHarness(t)
	for _, args := range [][]string{
		{"secret", "login", "openai"},
		{"secret", "login", "anthropic", "--scope", "box"},
	} {
		checkPhaseGate(t, h, "OAuth login", 3, args...)
	}
}
