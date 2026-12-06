//go:build e2e

package e2e

import (
	"testing"

	"github.com/itbm/sandpit/pkg/api"
)

// TestOpenVMMGate checks that the daemon refuses the openvmm backend with
// the roadmap message, in the CLI (exit code 125) and in the API (code
// not_implemented). The change that adds the OpenVMM driver rewrites this
// test for the hosts that are not Windows.
func TestOpenVMMGate(t *testing.T) {
	d := Shared(t)
	ws := NewWorkspace(t)
	name := UniqueName("ov")
	// The daemon refuses the backend: the error comes from the API.
	checkPhaseGate(t, d, "The OpenVMM backend", 3,
		"create", "shell", ws, "--template", Template(), "--backend", "openvmm", "--name", name)
	be := "openvmm"
	err := createRefused(t, d, api.SandboxCreate{Agent: "shell", Workspace: &ws, Backend: &be})
	checkAPIPhaseError(t, err, "The OpenVMM backend", 3)
	checkNoSandbox(t, d, name)
}
