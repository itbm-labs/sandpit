// Command man writes the man pages of a release: one page for sandpit and for
// each of its commands in section 1, and sandpitd(8). GoReleaser
// (.goreleaser.yaml) and packaging/macos/build-tarball.sh run it.
//
// Usage:
//
//	man -version VERSION OUTDIR
//
// The pages go to OUTDIR/man1 and OUTDIR/man8, compressed with gzip. The date
// of the pages is SOURCE_DATE_EPOCH, or today without this variable.
package main

import (
	_ "embed"
	"flag"
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/itbm-labs/sandpit/internal/cli"
)

// daemonPage is the page of the daemon. @DATE@ and @VERSION@ stand for the
// date and the version.
//
//go:embed sandpitd.8
var daemonPage string

func main() {
	version := flag.String("version", "", "the version of the release")
	flag.Parse()
	if flag.NArg() != 1 || *version == "" {
		fmt.Fprintln(os.Stderr, "usage: man -version VERSION OUTDIR")
		os.Exit(2)
	}
	if err := run(flag.Arg(0), *version); err != nil {
		fmt.Fprintln(os.Stderr, "man:", err)
		os.Exit(1)
	}
}

// run writes all pages into dir.
func run(dir, version string) error {
	date := time.Now()
	if v := os.Getenv("SOURCE_DATE_EPOCH"); v != "" {
		sec, err := strconv.ParseInt(v, 10, 64)
		if err != nil {
			return fmt.Errorf("SOURCE_DATE_EPOCH is not a number of seconds: %q", v)
		}
		date = time.Unix(sec, 0)
	}
	// A page of a command that Sandpit does not have any more must not stay.
	if err := os.RemoveAll(dir); err != nil {
		return err
	}
	if err := cli.WriteManPages(dir+"/man1", cli.NewRootCommand(cli.Deps{}), version, date); err != nil {
		return err
	}
	page := strings.NewReplacer("@DATE@", date.UTC().Format("2006-01-02"), "@VERSION@", version).Replace(daemonPage)
	return cli.WriteManPage(dir+"/man8", "sandpitd.8", page)
}
