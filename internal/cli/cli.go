// Package cli is the sandpit command-line tool. It is a thin client of the
// daemon API: each command maps to API calls, and the CLI adds only the
// output format and the terminal attach.
//
// Some commands compose API calls. template build runs the build in a
// builder sandbox, and copies the image back for an import. run and create
// first build an official agent template that the template store does not
// have (see official.go). A lock file in the runtime folder makes a second
// command wait while the first one builds the same template.
//
// The binary is also git-remote-sandpit, the Git remote helper of clone
// mode (GitRemoteMain). It offers only fetch: it runs git upload-pack in
// the sandbox through the exec API.
//
// Exit codes: 0 success, 1 command failed, 125 Sandpit error (an API error,
// the daemon is not reachable, a usage error or a feature of a later
// phase), and for run, attach and exec the exit code of the agent or the
// command.
package cli

import "os"

// Main runs the CLI with the arguments (without the program name) and
// returns the exit code. run and exec return the exit code of the agent or
// the command.
func Main(args []string) int { return main(args) }

func main(args []string) int {
	return Run(Deps{Stdin: os.Stdin, Stdout: os.Stdout, Stderr: os.Stderr}, args)
}
