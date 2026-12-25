package cli

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"time"

	"github.com/itbm-labs/sandpit/internal/paths"
	"github.com/itbm-labs/sandpit/internal/version"
	"github.com/itbm-labs/sandpit/pkg/client"
)

// After an update, the old daemon runs until it restarts. The CLI tells the
// user, but not at each command.

// versionCheckEvery is the time between two version checks, and so between
// two warnings, of the commands that are not about the daemon.
const versionCheckEvery = 24 * time.Hour

// versionNote returns the warning for a local daemon with the version
// daemon, or "" when the CLI has the same version.
func versionNote(daemon string) string {
	if daemon == "" || daemon == version.Version {
		return ""
	}
	return "the daemon is version " + clean(daemon) + " and the CLI is version " + clean(version.Version) +
		". " + versionHint
}

const versionHint = "Restart the daemon: " + restartCommand + ". The sandboxes keep running."

// noteVersion warns when the local daemon has another version than the CLI.
func (a *app) noteVersion(daemon string) {
	if n := versionNote(daemon); n != "" && !a.quiet {
		a.warnf("%s", n)
	}
}

// versionCheck is the content of the file version-check.json in the state
// folder: the last check of the version of the daemon.
type versionCheck struct {
	CLI  string    `json:"cli"`
	Time time.Time `json:"time"`
}

// checkVersion is noteVersion at most one time in versionCheckEvery. A CLI
// with a new version checks at once. An error of the check or of the file
// gives no message, because the command does not need them.
func (a *app) checkVersion(ctx context.Context, c *client.Client) {
	p, err := a.d.Paths()
	if err != nil {
		return
	}
	file := filepath.Join(p.StateDir, "version-check.json")
	var last versionCheck
	if b, err := os.ReadFile(file); err == nil && json.Unmarshal(b, &last) == nil && last.CLI == version.Version {
		if age := time.Since(last.Time); age >= 0 && age < versionCheckEvery {
			return
		}
	}
	info := systemInfo(ctx, c)
	if info == nil {
		return
	}
	b, err := json.Marshal(versionCheck{CLI: version.Version, Time: time.Now().UTC()})
	if err != nil {
		return
	}
	// With no file, each command would give the warning again.
	if paths.MakeDir(p.StateDir) != nil || os.WriteFile(file, append(b, '\n'), 0o600) != nil {
		return
	}
	a.noteVersion(info.Version)
}
