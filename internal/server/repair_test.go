package server

import (
	"testing"

	"github.com/itbm-labs/sandpit/internal/sandbox"
)

// The API tells about a repair only in the state error: in each other
// state, an operation runs that completes the sandbox. The API has each
// repair of the manager.
func TestSandboxRepair(t *testing.T) {
	for _, r := range []sandbox.Repair{sandbox.RepairCreate, sandbox.RepairRecreate, sandbox.RepairRemove, sandbox.RepairStateFile} {
		out := apiSandbox(&sandbox.Sandbox{ID: "0123456789ab", Name: "box", State: sandbox.StateError, Repair: r})
		if out.Repair == nil || string(*out.Repair) != string(r) || !out.Repair.Valid() {
			t.Errorf("repair %v, want %q", out.Repair, r)
		}
		out = apiSandbox(&sandbox.Sandbox{ID: "0123456789ab", Name: "box", State: sandbox.StateCreating, Repair: r})
		if out.Repair != nil {
			t.Errorf("a sandbox in the state creating has the repair %q", *out.Repair)
		}
	}
	if out := apiSandbox(&sandbox.Sandbox{ID: "0123456789ab", Name: "box", State: sandbox.StateError}); out.Repair != nil {
		t.Errorf("a sandbox that needs no repair has %q", *out.Repair)
	}
}
