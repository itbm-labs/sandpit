// Command sandpit is the Sandpit command-line tool.
//
// The binary is also the Git remote helper git-remote-sandpit. It runs as
// the helper when its program name is git-remote-sandpit, for example
// through the link bin/git-remote-sandpit -> sandpit. On Windows, the
// helper is a copy named git-remote-sandpit.exe, and the case of the name
// does not matter.
package main

import (
	"os"
	"runtime"
	"strings"

	"github.com/itbm-labs/sandpit/internal/cli"
)

func main() {
	if len(os.Args) > 0 && cli.IsGitRemoteHelper(programName(runtime.GOOS, os.Args[0])) {
		os.Exit(cli.GitRemoteMain(os.Args[1:]))
	}
	os.Exit(cli.Main(os.Args[1:]))
}

// programName returns argv0 for the helper check on the system goos.
// Windows file names do not depend on case, so on Windows it is in lower
// case: GIT-REMOTE-SANDPIT.EXE is the helper too. IsGitRemoteHelper
// removes the .exe suffix.
func programName(goos, argv0 string) string {
	if goos == "windows" {
		return strings.ToLower(argv0)
	}
	return argv0
}
