// Package cli is the sandpit command-line tool. It is a thin client of the
// daemon API: each command maps to API calls, and the CLI adds only the
// output format and the terminal attach.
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
