// Command sandpit-desktop-fake is a fake Sandpit daemon with demo data,
// for the tests and the screenshots of the desktop app. It serves the
// daemon API on a Unix socket with the fake daemon of package clienttest.
// It runs no sandbox: a terminal session runs a small demo shell, and the
// display of the demo sandbox claude-my-app shows a demo desktop.
//
// Usage:
//
//	sandpit-desktop-fake [--socket PATH] [--events DURATION] [--approval]
//
// The command writes one line SANDPIT_HOST=unix://PATH when it is ready. On
// Windows, the host is a named pipe: npipe:////./pipe/NAME.
// Give that value to the app with --host. The command stops on SIGINT or
// SIGTERM, and then removes the socket.
//
// The fake is a test tool. Do not use it as a daemon.
package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/itbm-labs/sandpit/pkg/client/clienttest"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	os.Exit(run(ctx, os.Args[1:], os.Stdout, os.Stderr))
}

// run starts the fake and serves until ctx ends. It returns the exit code.
func run(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("sandpit-desktop-fake", flag.ContinueOnError)
	fs.SetOutput(stderr)
	socket := fs.String("socket", "", "the path of the Unix socket, shorter than 108 bytes (default: a new temporary folder)")
	every := fs.Duration("events", 0, "send a demo network event at this interval, for example 2s (default: no demo events)")
	approval := fs.Bool("approval", false, "add an approval that waits, and send its event")
	fs.Usage = func() {
		fmt.Fprintf(fs.Output(), "Usage: sandpit-desktop-fake [--socket PATH] [--events DURATION] [--approval]\n\n"+
			"A fake Sandpit daemon with demo data, for the tests of the desktop app.\n\nFlags:\n")
		fs.PrintDefaults()
	}
	if err := fs.Parse(args); err != nil {
		if err == flag.ErrHelp {
			return 0
		}
		return 2
	}
	if fs.NArg() > 0 {
		fmt.Fprintf(stderr, "sandpit-desktop-fake: unknown argument %q\n", fs.Arg(0))
		return 2
	}
	if *every < 0 {
		fmt.Fprintln(stderr, "sandpit-desktop-fake: the --events interval must not be negative")
		return 2
	}
	var (
		fake *clienttest.Server
		err  error
	)
	if *socket == "" {
		fake, err = clienttest.Start()
	} else {
		fake, err = clienttest.StartAt(*socket)
	}
	if err != nil {
		fmt.Fprintf(stderr, "sandpit-desktop-fake: cannot start the fake daemon: %v\n", err)
		return 1
	}
	defer fake.Close()
	d := newDemo(fake, time.Now())
	d.load()
	if *approval {
		d.addApproval()
	}
	fmt.Fprintf(stdout, "SANDPIT_HOST=%s\n", fake.Host())
	if f, ok := stdout.(*os.File); ok {
		_ = f.Sync()
	}
	if *every > 0 {
		go d.tick(ctx, *every)
	}
	<-ctx.Done()
	return 0
}
