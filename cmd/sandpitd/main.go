// Command sandpitd is the Sandpit daemon. It owns the API, the policy, the
// secrets and the egress proxy. Run one daemon for each user.
package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"syscall"

	"github.com/itbm/sandpit/internal/daemon"
	"github.com/itbm/sandpit/internal/paths"
	"github.com/itbm/sandpit/internal/version"
)

func main() {
	logLevel := flag.String("log-level", "info", "log level: debug, info, warn or error")
	logStderr := flag.Bool("log-stderr", false, "also write the log to stderr")
	showVersion := flag.Bool("version", false, "print the version and exit")
	flag.Parse()
	if *showVersion {
		fmt.Println("sandpitd", version.String())
		return
	}
	p, err := paths.Default()
	if err != nil {
		fmt.Fprintln(os.Stderr, "sandpitd:", err)
		os.Exit(1)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := daemon.Run(ctx, daemon.Options{Paths: p, LogLevel: *logLevel, LogToStderr: *logStderr}); err != nil {
		fmt.Fprintln(os.Stderr, "sandpitd:", err)
		os.Exit(1)
	}
}
