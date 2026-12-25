package cli

import (
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/itbm-labs/sandpit/pkg/api"
	"github.com/itbm-labs/sandpit/pkg/client"
)

// profileKinds are the kinds of a profile of the daemon.
var profileKinds = []string{string(api.ProfileCPU), string(api.ProfileHeap), string(api.ProfileGoroutine)}

// The time of a CPU profile, in seconds. The daemon has the same limit.
const (
	defaultProfileSeconds = 30
	maxProfileSeconds     = 120
)

// profileJSON is the JSON output of sandpit system profile.
type profileJSON struct {
	File  string `json:"file"`
	Kind  string `json:"kind"`
	Bytes int64  `json:"bytes"`
}

func (a *app) systemProfileCmd() *cobra.Command {
	var (
		seconds int
		out     string
	)
	cmd := &cobra.Command{
		Use:   "profile [cpu|heap|goroutine] [--seconds N] [-o FILE]",
		Short: "Record a performance profile of the daemon for a bug report",
		Long: `Profile records a profile of the daemon and writes it to a file. Attach the
file to a bug report about a daemon that is slow, or that uses too much CPU
time or memory. The kinds are:

  - cpu (the default): the functions that use the CPU, for 30 seconds.
    --seconds gives another time, 1 to 120. Do the slow work during this
    time.
  - heap: the functions that use memory.
  - goroutine: what each thread of the daemon does now. Use it for a daemon
    that hangs.

The file has names of functions of the daemon, and counts. It has no
secrets, no names of sandboxes and no data of yours. To read it, use
"go tool pprof FILE".

The default file is sandpit-KIND-DATE-TIME.pprof in the current folder.
Profile never writes over a file. "-o -" writes the profile to stdout.

Only the local socket of the daemon gives a profile. For a daemon on another
computer, run the command there.`,
		Example: `  sandpit system profile
  sandpit system profile cpu --seconds 10
  sandpit system profile heap -o heap.pprof`,
		Args: func(cmd *cobra.Command, args []string) error {
			if len(args) > 1 {
				return usagef(cmd, "%s takes one kind", cmd.CommandPath())
			}
			return nil
		},
		ValidArgs: profileKinds,
		RunE: func(cmd *cobra.Command, args []string) error {
			kind := string(api.ProfileCPU)
			if len(args) == 1 {
				kind = args[0]
			}
			if !slices.Contains(profileKinds, kind) {
				return usagef(cmd, "the kind %q is not valid: use %s", kind, strings.Join(profileKinds, ", "))
			}
			if cmd.Flags().Changed("seconds") && kind != string(api.ProfileCPU) {
				return usagef(cmd, "--seconds works only with a cpu profile")
			}
			if seconds < 1 || seconds > maxProfileSeconds {
				return usagef(cmd, "--seconds must be 1 to %d", maxProfileSeconds)
			}
			file := out
			if file == "" {
				file = "sandpit-" + kind + "-" + time.Now().Format("20060102-150405") + ".pprof"
			}
			if file == "-" && a.term.StdoutIsTerminal() {
				return &cmdError{
					msg:  "a profile is binary data, so profile does not write it to a terminal",
					hint: "Send stdout to a file or a pipe, or give a file with -o FILE.",
				}
			}
			c, err := a.client()
			if err != nil {
				return err
			}
			if file == "-" {
				_, err := a.recordProfile(cmd, c, kind, seconds, a.out)
				return err
			}
			if file, err = a.absPath(file); err != nil {
				return &cmdError{msg: err.Error()}
			}
			n, err := a.profileFile(cmd, c, kind, seconds, file)
			if err != nil {
				return err
			}
			if a.jsonOut() {
				return a.printJSON(profileJSON{File: file, Kind: kind, Bytes: n})
			}
			fmt.Fprintf(a.out, "Wrote the %s profile of the daemon to %s.\n", kind, clean(file))
			return nil
		},
	}
	cmd.Flags().IntVar(&seconds, "seconds", defaultProfileSeconds, "the time of a cpu profile, 1 to 120")
	cmd.Flags().StringVarP(&out, "output", "o", "", "the profile file (default sandpit-KIND-DATE-TIME.pprof; \"-\" writes to stdout)")
	return cmd
}

// profileFile records a profile in a new file, and returns its size. On an
// error, it leaves no file.
func (a *app) profileFile(cmd *cobra.Command, c *client.Client, kind string, seconds int, file string) (int64, error) {
	// Make the file first, so that a file that exists stops the command
	// before the profile takes its time.
	f, err := os.OpenFile(file, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if errors.Is(err, os.ErrExist) {
		return 0, &cmdError{msg: fmt.Sprintf("the file %s exists", clean(file)), hint: "Give another file with -o FILE, or remove the file."}
	}
	if err != nil {
		return 0, &cmdError{msg: fmt.Sprintf("make the profile file: %v", err)}
	}
	n, err := a.recordProfile(cmd, c, kind, seconds, f)
	if cerr := f.Close(); err == nil && cerr != nil {
		err = &cmdError{msg: fmt.Sprintf("write the profile file %s: %v", clean(file), cerr)}
	}
	if err != nil {
		_ = os.Remove(file)
		return 0, err
	}
	return n, nil
}

// recordProfile records a profile and writes it to w. It returns the size of
// the profile.
func (a *app) recordProfile(cmd *cobra.Command, c *client.Client, kind string, seconds int, w io.Writer) (int64, error) {
	if kind == string(api.ProfileCPU) {
		a.infof("Recording a CPU profile of the daemon for %d seconds.", seconds)
	} else {
		seconds = 0
	}
	r, err := c.DaemonProfile(cmd.Context(), api.GetDaemonProfileParamsKind(kind), seconds)
	if err != nil {
		var e *client.Error
		if errors.As(err, &e) && (e.Status == http.StatusNotFound || e.Status == http.StatusMethodNotAllowed || e.Status == http.StatusNotImplemented) {
			return 0, &sandpitError{msg: "the daemon is an earlier version of Sandpit and does not support profiles", hint: restartDaemonHint}
		}
		return 0, err
	}
	defer r.Close()
	n, err := io.Copy(w, r)
	if err != nil {
		return n, &cmdError{msg: fmt.Sprintf("write the profile: %v", err), hint: "Run the command again."}
	}
	return n, nil
}
