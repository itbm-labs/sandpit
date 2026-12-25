package vmm

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"slices"
	"strconv"
	"syscall"

	"golang.org/x/sys/unix"

	"github.com/itbm-labs/sandpit/internal/templates/unpack"
	"github.com/itbm-labs/sandpit/internal/userns"
	"github.com/itbm-labs/sandpit/internal/vmm/vmmconf"
)

// exitNoStack is the exit code of "sandpit-vmm unpack-stack" when the host
// cannot unpack into several folders (unpack.ErrNoStack). Package
// backend/gvisor has the same value.
const exitNoStack = 3

// runUnpackStack unpacks the layers of an image into several folders. It
// reads a vmmconf.UnpackStack on standard input. The driver starts it in a
// new mount namespace, and also in the outer user namespace when the daemon
// has no root.
func runUnpackStack(args []string) int {
	fs := flag.NewFlagSet("unpack-stack", flag.ContinueOnError)
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if fs.NArg() != 0 {
		fmt.Fprintln(os.Stderr, "usage: sandpit-vmm unpack-stack")
		return 2
	}
	if err := enterNamespace(); err != nil {
		fail(err)
		return exitNoStack
	}
	spec, err := vmmconf.ReadUnpackStack(os.Stdin)
	if err != nil {
		return fail(err)
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
	defer stop()
	if err := makeMountsPrivate(); err != nil {
		fail(err)
		return exitNoStack
	}
	if err := unpackStack(ctx, spec); err != nil {
		code := fail(err)
		if errors.Is(err, unpack.ErrNoStack) && code != vmmconf.ExitDiskFull {
			return exitNoStack
		}
		return code
	}
	return 0
}

// unpackStack extracts the layers of each folder of s. The folders become
// the layers of an overlay file system, so a folder must hold only what its
// layers change. The kernel does that: unpackStack mounts an overlay with
// the folder as the upper layer and the folders before it as the lower
// layers, and extracts the layers into the merged view. So a whiteout, an
// opaque folder, a folder that a layer changes and a hard link to a file of
// a lower layer get the format that overlayfs reads later.
//
// The mounts stay in the mount namespace of this process.
func unpackStack(ctx context.Context, s *vmmconf.UnpackStack) error {
	if slices.ContainsFunc(s.Folders[1:], func(f unpack.Folder) bool { return len(f.Layers) > 0 }) {
		if err := probeStack(filepath.Join(s.Work, "probe"), s.Plan.Rootless); err != nil {
			return fmt.Errorf("%w: %w", unpack.ErrNoStack, err)
		}
	}
	target := filepath.Join(s.Work, "merged")
	if err := os.Mkdir(target, 0o700); err != nil {
		return err
	}
	err := unpack.Folders(ctx, s.Folders, unpackOptions(s.Plan), func(i int) (string, func() error, error) {
		dir := s.Folders[i].Dir
		own := func() error { return ownRoot(s.Plan, dir) }
		if i == 0 {
			return dir, own, nil
		}
		lowers := make([]string, i)
		for j, f := range s.Folders[:i] {
			lowers[j] = f.Dir
		}
		// Each mount needs its own work folder: a volatile mount leaves a
		// mark in it, and the kernel then refuses the folder.
		work := filepath.Join(s.Work, "work"+strconv.Itoa(i))
		if err := os.Mkdir(work, 0o700); err != nil {
			return "", nil, err
		}
		if err := mountUnpackOverlay(lowers, dir, work, target, s.Plan.Rootless); err != nil {
			return "", nil, err
		}
		return target, func() error {
			if err := unix.Unmount(target, 0); err != nil {
				return fmt.Errorf("unmount the layers: %w", err)
			}
			return own()
		}, nil
	})
	if err != nil {
		return err
	}
	return syncTree(s.Work)
}

// unpackOptions are the options for the layers of an image.
func unpackOptions(plan userns.Plan) unpack.Options {
	return unpack.Options{Chown: plan.GuestToHost, SkipDevices: plan.Rootless}
}

// syncTree writes the data of the file system of dir to the disk. Other
// templates use the folders of the layers for a long time, and nothing
// checks their files again, so they must be complete also after a power
// failure.
func syncTree(dir string) error {
	fd, err := unix.Open(dir, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
	if err != nil {
		return &os.PathError{Op: "open", Path: dir, Err: err}
	}
	defer unix.Close(fd)
	if err := unix.Syncfs(fd); err != nil {
		return fmt.Errorf("write the layers to the disk: %w", err)
	}
	return nil
}

// mountUnpackOverlay mounts the overlay for the layers of one folder.
//
// The options stop overlayfs from keeping a file partly in a lower layer
// (redirect_dir, metacopy) and from an index of the lower layers, because
// the folder gets other mounts later. A volatile mount does not write all
// its data to the disk at each unmount: unpackStack does that one time at
// the end. A kernel before 5.10 does not know the option.
func mountUnpackOverlay(lowers []string, upper, work, target string, userxattr bool) error {
	const opts = "redirect_dir=nofollow,metacopy=off,index=off"
	err := mountOverlay(lowers, upper, work, target, userxattr, unix.MS_NOATIME, opts+",volatile")
	if errors.Is(err, unix.EINVAL) {
		err = mountOverlay(lowers, upper, work, target, userxattr, unix.MS_NOATIME, opts)
	}
	return err
}

// probeStack checks in dir that overlayfs can hide the files and the
// folders of a lower layer. It needs extended attributes and device nodes
// of its own kind on the file system. Some file systems do not have them.
func probeStack(dir string, userxattr bool) (err error) {
	p := func(name ...string) string { return filepath.Join(append([]string{dir}, name...)...) }
	for _, d := range []string{"", "lower", "lower/d", "upper", "work", "merged"} {
		if err := os.Mkdir(p(d), 0o700); err != nil {
			return err
		}
	}
	for _, f := range []string{"lower/f", "lower/d/f"} {
		if err := os.WriteFile(p(f), nil, 0o600); err != nil {
			return err
		}
	}
	if err := mountUnpackOverlay([]string{p("lower")}, p("upper"), p("work"), p("merged"), userxattr); err != nil {
		return err
	}
	defer func() {
		if uerr := unix.Unmount(p("merged"), 0); err == nil && uerr != nil {
			err = fmt.Errorf("unmount overlayfs: %w", uerr)
		}
	}()
	if err := os.Remove(p("merged/f")); err != nil {
		return fmt.Errorf("remove a file through overlayfs: %w", err)
	}
	if err := os.RemoveAll(p("merged/d")); err != nil {
		return fmt.Errorf("remove a folder through overlayfs: %w", err)
	}
	if err := os.Mkdir(p("merged/d"), 0o700); err != nil {
		return fmt.Errorf("replace a folder through overlayfs: %w", err)
	}
	if empty, err := isEmptyDir(p("merged/d")); err != nil {
		return err
	} else if !empty {
		return errors.New("overlayfs shows the files of a folder that was removed")
	}
	return nil
}
