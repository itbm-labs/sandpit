package cli

import (
	"errors"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/itbm-labs/sandpit/internal/backend/gvisor/runscpath"
	"github.com/itbm-labs/sandpit/internal/update"
	"github.com/itbm-labs/sandpit/internal/version"
)

// The packages and the tarball of a release have runsc. A build from source
// has none: the script scripts/fetch-runsc.sh downloads the release that
// Sandpit is tested with. This file gives doctor and setup the commands.

// fetchScript downloads runsc, in the source folder.
const fetchScript = "scripts/fetch-runsc.sh"

// runscInstall tells how to install the runsc that Sandpit is tested with.
type runscInstall struct {
	// cmds are the commands that install it next to the daemon of a source
	// folder. They need no administrator rights. There are none when the
	// daemon is not in a source folder.
	cmds [][]string
	// how tells a person how to install it. The commands are at the end, with
	// no full stop, so that a person can copy them.
	how string
}

// runscInstall returns how to install runsc for this daemon.
func (a *app) runscInstall() runscInstall {
	if _, released := update.Release(version.Version); released {
		return runscInstall{how: "The packages and the tarball of Sandpit have it, so install Sandpit again."}
	}
	arch := a.probes.goarch
	if arch == "" {
		arch = runtime.GOARCH
	}
	// make build puts the daemon into bin in the source folder.
	if daemon, err := a.daemonBinary(); err == nil {
		dir := filepath.Dir(a.realPath(daemon))
		script := filepath.Join(filepath.Dir(dir), filepath.FromSlash(fetchScript))
		if fi, err := a.probes.stat(script); err == nil && !fi.IsDir() {
			from, to := filepath.Join(dir, "gvisor"), filepath.Join(dir, "lib", "sandpit")
			cmds := [][]string{
				{script, "-a", arch, from},
				{"mkdir", "-p", to},
				{"cp", "-r", filepath.Join(from, arch, "runsc"), filepath.Join(from, arch, runscpath.SidecarDir), to},
			}
			return runscInstall{cmds: cmds, how: "Run: " + commandLine(cmds)}
		}
	}
	from := "bin/gvisor/" + arch + "/"
	return runscInstall{how: "In the source folder of Sandpit, run: " + commandLine([][]string{
		{fetchScript, "-a", arch, "bin/gvisor"},
		{"sudo", "mkdir", "-p", runscpath.LibDir},
		{"sudo", "cp", "-r", from + "runsc", from + runscpath.SidecarDir, runscpath.LibDir},
	})}
}

// commandLine writes commands as one line for a shell.
func commandLine(cmds [][]string) string {
	out := make([]string, len(cmds))
	for i, c := range cmds {
		out[i] = shellQuote(c)
	}
	return strings.Join(out, " && ")
}

// runscProblems checks that the daemon finds a runsc that runs.
func (a *app) runscProblems() []hostProblem {
	c := a.checkRunsc()
	if c.Status != checkFail {
		return nil
	}
	p := hostProblem{name: "runsc", text: c.Message + ". The gVisor backend needs it for each sandbox.", hint: c.Hint}
	explicit, _ := a.settingsRunsc()
	_, err := a.findRunsc(explicit)
	var nse *runscpath.NoSidecarError
	if explicit == "" && (errors.Is(err, runscpath.ErrNotInstalled) || errors.As(err, &nse)) {
		if in := a.runscInstall(); in.cmds != nil {
			p.text += " The commands download gVisor " + runscpath.TestedRelease + ", which Sandpit is tested with, and put it next to sandpitd."
			p.cmds = in.cmds
		}
	}
	return []hostProblem{p}
}
