package ownership

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"strconv"
	"time"

	"github.com/itbm-labs/sandpit/internal/nsexec"
	"github.com/itbm-labs/sandpit/internal/userns"
)

// GiveBack runs Walk for paths in the outer user namespace of the user, with
// the command Command of the binary vmmPath. The error is ErrUnsupported when
// the process has the rights of root.
func GiveBack(ctx context.Context, vmmPath string, paths []string, o Options) (Report, error) {
	if os.Geteuid() == 0 {
		return Report{}, ErrUnsupported
	}
	plan, err := userns.NewPlan()
	if err != nil {
		return Report{}, err
	}
	args, err := Args(plan, paths, o)
	if err != nil {
		return Report{}, err
	}
	out, err := nsexec.Run(ctx, vmmPath, nsexec.Options{Plan: plan, Args: args})
	if err != nil {
		return Report{}, err
	}
	var rep Report
	if err := json.Unmarshal(out, &rep); err != nil {
		return Report{}, fmt.Errorf("sandpit-vmm %s gave bad output: %w", Command, err)
	}
	return rep, nil
}

// Args returns the arguments of sandpit-vmm for a walk.
func Args(plan userns.Plan, paths []string, o Options) ([]string, error) {
	root, _, ok := plan.GuestToHost(0, 0)
	if !ok {
		return nil, errors.New("guest root cannot be mapped")
	}
	args := []string{Command, "--root", strconv.Itoa(root)}
	if o.RootOnly {
		args = append(args, "--root-only")
	}
	if o.DryRun {
		args = append(args, "--dry-run")
	}
	if !o.Since.IsZero() {
		args = append(args, "--since", strconv.FormatInt(o.Since.UnixNano(), 10))
	}
	if o.Timeout > 0 {
		args = append(args, "--timeout", o.Timeout.String())
	}
	for _, p := range o.Skip {
		args = append(args, "--skip", p)
	}
	return append(append(args, "--"), paths...), nil
}

// Main is the command Command of sandpit-vmm, after it entered the user
// namespace. args are the arguments after the name of the command. It writes
// the report to standard output.
func Main(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet(Command, flag.ContinueOnError)
	var o Options
	root := fs.Int("root", -1, "the user ID of guest root in the namespace")
	since := fs.Int64("since", 0, "only files from this time on, in nanoseconds since 1970")
	fs.BoolVar(&o.RootOnly, "root-only", false, "only files of guest root")
	fs.BoolVar(&o.DryRun, "dry-run", false, "change nothing")
	fs.DurationVar(&o.Timeout, "timeout", 0, "the time limit")
	fs.Func("skip", "an absolute path to leave out (repeatable)", func(s string) error {
		o.Skip = append(o.Skip, s)
		return nil
	})
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *root < 0 || fs.NArg() == 0 {
		return fmt.Errorf("usage: sandpit-vmm %s --root <uid> [--root-only] [--since <ns>] [--timeout <time>] [--dry-run] [--skip <path>]... -- <path>", Command)
	}
	if *since != 0 {
		o.Since = time.Unix(0, *since)
	}
	return json.NewEncoder(os.Stdout).Encode(Walk(ctx, fs.Args(), IDs{Root: *root}, o))
}
