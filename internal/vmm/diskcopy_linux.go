package vmm

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"syscall"

	"github.com/itbm-labs/sandpit/internal/diskcopy"
	"github.com/itbm-labs/sandpit/internal/vmm/vmmconf"
)

// runDiskCopy copies the folders of the disk of a sandbox. The driver
// starts it in the outer user namespace when the daemon has no root, where
// it has the rights of root over the files of all the IDs of the sandbox.
//
// It writes vmmconf.DiskCopyMessage lines to its standard output. With
// --live, it sends a message with Pause, and waits for one line on its
// standard input. The driver sends the line when the guest does not write
// any more, and closes the input when that is not possible.
func runDiskCopy(args []string) int {
	fs := flag.NewFlagSet("disk-copy", flag.ContinueOnError)
	treesJSON := fs.String("trees", "", "the folders to copy as JSON")
	live := fs.Bool("live", false, "the sandbox runs during the copy")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if *treesJSON == "" || fs.NArg() != 0 {
		fmt.Fprintln(os.Stderr, "usage: sandpit-vmm disk-copy --trees <json> [--live]")
		return 2
	}
	if err := enterNamespace(); err != nil {
		return fail(err)
	}
	var trees []diskcopy.Tree
	if err := json.Unmarshal([]byte(*treesJSON), &trees); err != nil {
		return fail(fmt.Errorf("bad list of folders: %w", err))
	}
	for _, t := range trees {
		if err := errors.Join(checkAbs(t.Src), checkAbs(t.Dst)); err != nil {
			return fail(err)
		}
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
	defer stop()
	if err := diskCopy(ctx, trees, *live, os.Stdin, os.Stdout); err != nil {
		return fail(err)
	}
	return 0
}

// diskCopy copies trees, and speaks with the driver on in and out.
func diskCopy(ctx context.Context, trees []diskcopy.Tree, live bool, in io.Reader, out io.Writer) error {
	enc := json.NewEncoder(out)
	o := diskcopy.Options{Progress: func(n int64) { _ = enc.Encode(vmmconf.DiskCopyMessage{Done: n}) }}
	if live {
		o.Pause = func(context.Context) (func(), error) {
			if err := enc.Encode(vmmconf.DiskCopyMessage{Pause: true}); err != nil {
				return nil, err
			}
			if _, err := bufio.NewReader(in).ReadString('\n'); err != nil {
				return nil, errors.New("the daemon could not stop the writes of the sandbox")
			}
			return func() { _ = enc.Encode(vmmconf.DiskCopyMessage{Resume: true}) }, nil
		}
	}
	res, err := diskcopy.CopyTrees(ctx, trees, o)
	if err != nil {
		if errors.Is(err, syscall.ENOSPC) || errors.Is(err, syscall.EDQUOT) {
			_ = enc.Encode(vmmconf.DiskCopyMessage{Full: true})
		}
		return err
	}
	return enc.Encode(vmmconf.DiskCopyMessage{Done: res.Bytes, Cloned: res.Cloned, End: true})
}

// runDiskPlace puts a copy of a disk in the place of the disk of a stopped
// sandbox (diskcopy.Place). The driver starts it in the outer user
// namespace when the daemon has no root: a rename of a folder to another
// folder needs the right to write to it, and the folders belong to
// subordinate IDs.
func runDiskPlace(args []string) int {
	fs := flag.NewFlagSet("disk-place", flag.ContinueOnError)
	staged := fs.String("staged", "", "the folder with the copy")
	live := fs.String("live", "", "the data folder of the sandbox")
	old := fs.String("old", "", "the folder for the disk that the sandbox has")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if *staged == "" || *live == "" || fs.NArg() == 0 {
		fmt.Fprintln(os.Stderr, "usage: sandpit-vmm disk-place --staged <dir> --live <dir> [--old <dir>] -- <name>...")
		return 2
	}
	if err := enterNamespace(); err != nil {
		return fail(err)
	}
	for _, d := range []string{*staged, *live, *old} {
		if d == "" {
			continue
		}
		if err := checkAbs(d); err != nil {
			return fail(err)
		}
	}
	if err := diskcopy.Place(*live, *staged, *old, fs.Args()); err != nil {
		return fail(err)
	}
	return 0
}
