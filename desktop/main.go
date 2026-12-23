// Command sandpit-desktop is the desktop app of Sandpit. It shows the
// sandboxes, the network policy, the approvals, the secrets and the
// templates of the Sandpit daemon of this user.
package main

import (
	"flag"
	"fmt"
	"io"
	"os"

	"github.com/itbm-labs/sandpit/desktop/internal/app"
	"github.com/itbm-labs/sandpit/internal/version"
)

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

func run(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("sandpit-desktop", flag.ContinueOnError)
	fs.SetOutput(stderr)
	host := fs.String("host", os.Getenv("SANDPIT_HOST"), "the daemon socket, for example unix:///run/user/1000/sandpit/sandpitd.sock (default: the daemon of this user; environment: SANDPIT_HOST)")
	hidden := fs.Bool("hidden", false, "start with no visible window")
	showVersion := fs.Bool("version", false, "show the version and stop")
	fs.Usage = func() {
		fmt.Fprintf(fs.Output(), "Usage: sandpit-desktop [--host HOST] [--hidden] [--version]\n\nThe desktop app of Sandpit.\n\nFlags:\n")
		fs.PrintDefaults()
	}
	if err := fs.Parse(args); err != nil {
		if err == flag.ErrHelp {
			return 0
		}
		return 2
	}
	if fs.NArg() > 0 {
		fmt.Fprintf(stderr, "sandpit-desktop: unknown argument %q\n", fs.Arg(0))
		return 2
	}
	if *showVersion {
		fmt.Fprintf(stdout, "sandpit-desktop %s\n", version.Version)
		return 0
	}
	if err := app.CheckLocalHost(*host); err != nil {
		fmt.Fprintf(stderr, "sandpit-desktop: %s\n", remoteHostText(fs, err))
		return 2
	}
	err := app.Run(app.Config{
		Host:    *host,
		Hidden:  *hidden,
		Version: version.Version,
		Commit:  version.Commit,
	})
	if err != nil {
		fmt.Fprintf(stderr, "sandpit-desktop: %v\n", err)
		return 1
	}
	return 0
}

// remoteHostText tells that the daemon host is a remote daemon, where the
// host comes from (the --host flag or SANDPIT_HOST), and what to do. It
// does not quote the host.
func remoteHostText(fs *flag.FlagSet, err error) string {
	flagSet := false
	fs.Visit(func(f *flag.Flag) {
		if f.Name == "host" {
			flagSet = true
		}
	})
	if flagSet {
		return fmt.Sprintf("the --host value is a remote daemon: %v.\nGive a unix:// or npipe:// host, or no --host. To use a remote daemon, use the sandpit command-line tool with --host.", err)
	}
	return fmt.Sprintf("SANDPIT_HOST is a remote daemon: %v.\nUnset SANDPIT_HOST, or set it to a unix:// or npipe:// host. To use a remote daemon, use the sandpit command-line tool with --host.", err)
}
