package cli

import (
	"errors"
	"os"
	"strings"

	"github.com/itbm-labs/sandpit/pkg/client"
)

// setupHint is the hint on a computer where nobody used Sandpit before.
const setupHint = "On a new computer, run: sandpit setup"

// newComputer tells if the user did not use Sandpit on this computer before:
// the CLI uses the local daemon, and the configuration folder has no files.
// Each daemon writes files there.
func (a *app) newComputer() bool {
	p, err := a.d.Paths()
	if err != nil || a.c == nil || a.c.Remote() || !sameSocket(a.c.Socket(), p.Socket()) {
		return false
	}
	list, err := os.ReadDir(p.ConfigDir)
	return len(list) == 0 && (err == nil || errors.Is(err, os.ErrNotExist))
}

// firstContact adds the way to setup to the hint of an error when no daemon
// ran on this computer.
func (a *app) firstContact(err error, hint string) string {
	var un *client.UnreachableError
	if !errors.As(err, &un) || !strings.Contains(un.Error(), "does not exist") || !a.newComputer() {
		return hint
	}
	return strings.TrimSpace(setupHint + ". " + hint)
}
