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

	"github.com/itbm-labs/sandpit/internal/daemon"
	"github.com/itbm-labs/sandpit/internal/paths"
	"github.com/itbm-labs/sandpit/internal/version"
)

func main() {
	// Take the signals first. Until signal.Notify runs, a SIGHUP ends the
	// process, and systemd sends SIGHUP for a reload. The daemon reads the
	// signals from the channel when it is ready for them.
	sigs := make(chan os.Signal, 8)
	signal.Notify(sigs, syscall.SIGHUP, syscall.SIGINT, syscall.SIGTERM)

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
	// The processes of the daemon (helpers, guests and hooks) must not send
	// notifications to systemd in its name.
	notifySocket := os.Getenv("NOTIFY_SOCKET")
	os.Unsetenv("NOTIFY_SOCKET")
	err = daemon.Run(context.Background(), daemon.Options{
		Paths:        p,
		LogLevel:     *logLevel,
		LogToStderr:  *logStderr,
		Signals:      sigs,
		NotifySocket: notifySocket,
	})
	if err != nil {
		fmt.Fprintln(os.Stderr, "sandpitd:", err)
		os.Exit(1)
	}
}
