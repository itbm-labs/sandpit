// Demo records the terminal session of README.md. It runs the commands of a
// scenario with the real CLI, the real daemon and a real sandbox, and writes
// the session as animated pictures, as still pictures and as text.
//
// Usage:
//
//	demo [-scenario FILE] [-bin DIR] [-out DIR]
//
// "make demo" builds the programs and runs it. It needs a computer that can
// run a sandbox, and a connection to the internet for a small image. It does
// not use the daemon, the settings or the sandboxes of the user: it starts
// its own daemon with its own folders, and removes all of it at the end.
//
// The output is the same for each run of the same scenario, apart from the
// times and the IDs that the commands show. So a change of the pictures in
// Git shows a change of the scenario or of Sandpit. For this, the times of
// the picture come from the scenario, not from the run.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
)

func main() {
	scenario := flag.String("scenario", "test/demo/scenario.yaml", "the `FILE` with the scenario")
	bin := flag.String("bin", "bin", "the `DIR` with the programs of make build")
	out := flag.String("out", "docs/images/demo", "the `DIR` that gets the pictures and the text")
	flag.Parse()
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := run(ctx, *scenario, *bin, *out); err != nil {
		stop()
		fmt.Fprintln(os.Stderr, "demo:", err)
		os.Exit(1)
	}
}

func run(ctx context.Context, scenario, bin, out string) error {
	sc, err := load(scenario)
	if err != nil {
		return err
	}
	rec, err := record(ctx, sc, bin)
	if err != nil {
		return err
	}
	s, end, err := play(sc, rec)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(out, 0o755); err != nil {
		return err
	}
	var errs error
	for name, data := range render(sc, s, end) {
		errs = errors.Join(errs, os.WriteFile(filepath.Join(out, name), []byte(data), 0o644))
	}
	if errs == nil {
		fmt.Printf("Wrote the demo of %.0f seconds to %s.\n", end.Seconds(), out)
	}
	return errs
}

// render returns the files of the demo by their name.
func render(sc *scenario, s *screen, end duration) map[string]string {
	return map[string]string{
		"demo-light.svg":  svg(sc, s, end, light, true),
		"demo-dark.svg":   svg(sc, s, end, dark, true),
		"still-light.svg": svg(sc, s, end, light, false),
		"still-dark.svg":  svg(sc, s, end, dark, false),
		"session.txt":     s.text(),
	}
}
