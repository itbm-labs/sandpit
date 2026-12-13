// Command sandpit-desktop is the desktop app of Sandpit. It shows the
// sandboxes, the network policy, the approvals, the secrets and the
// templates of the Sandpit daemon of this user.
package main

import (
	"flag"
	"fmt"
	"io"
	"os"

	"github.com/itbm/sandpit/desktop/internal/app"
	"github.com/itbm/sandpit/internal/version"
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
