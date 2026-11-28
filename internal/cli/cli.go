// Package cli is the sandpit command-line tool. It is a thin client of the
// daemon API: each command maps to API calls, and the CLI adds only the
// output format and the terminal attach.
package cli

// Main runs the CLI with the arguments (without the program name) and
// returns the exit code. run and exec return the exit code of the agent or
// the command.
func Main(args []string) int { return main(args) }
