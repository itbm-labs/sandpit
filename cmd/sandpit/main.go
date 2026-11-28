// Command sandpit is the Sandpit command-line tool.
//
// The binary is also the Git remote helper git-remote-sandpit. It runs as
// the helper when its program name is git-remote-sandpit, for example
// through the link bin/git-remote-sandpit -> sandpit.
package main

import (
	"os"

	"github.com/itbm/sandpit/internal/cli"
)

func main() {
	if len(os.Args) > 0 && cli.IsGitRemoteHelper(os.Args[0]) {
		os.Exit(cli.GitRemoteMain(os.Args[1:]))
	}
	os.Exit(cli.Main(os.Args[1:]))
}
