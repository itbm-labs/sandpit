package cli

import (
	"fmt"

	"github.com/itbm-labs/sandpit/pkg/api"
)

// restartDaemonHint tells what to do when the daemon is of an earlier
// version than the CLI.
const restartDaemonHint = "To use the new version, run sandpit daemon stop, then sandpit daemon start. On a remote host, update Sandpit on the server first."

// newCreateFields are the fields of a create request that a daemon of an
// earlier version does not know, with the option of run and create that
// sets each one.
var newCreateFields = []struct {
	field, option string
	set           func(api.SandboxCreate) bool
}{
	{"ports", "--publish", func(r api.SandboxCreate) bool { return r.Ports != nil }},
	{"workdir", "--workdir", func(r api.SandboxCreate) bool { return r.Workdir != nil }},
	{"pull", "--pull", func(r api.SandboxCreate) bool { return r.Pull != nil }},
	{"allow_network", "--allow-network", func(r api.SandboxCreate) bool { return r.AllowNetwork != nil }},
	{"deny_network", "--deny-network", func(r api.SandboxCreate) bool { return r.DenyNetwork != nil }},
}

// oldDaemonErr returns the error of a create. When a daemon of an earlier
// version refused a field of req, the error tells which option the daemon
// does not know, and what to do. Such a daemon makes no sandbox.
func oldDaemonErr(err error, req api.SandboxCreate) error {
	for _, f := range newCreateFields {
		if f.set(req) && isUnknownField(err, f.field) {
			return &sandpitError{msg: fmt.Sprintf("the daemon is an earlier version of Sandpit and does not support %s", f.option),
				hint: restartDaemonHint + " Or leave out " + f.option + "."}
		}
	}
	return err
}
