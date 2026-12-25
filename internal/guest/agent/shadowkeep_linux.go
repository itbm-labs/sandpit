package agent

import (
	"errors"
	"strings"
	"time"

	"golang.org/x/sys/unix"

	"github.com/itbm-labs/sandpit/internal/cover"
)

// The shadow keeper of a microVM.
//
// Stage 0 mounts each shadow over its path in a share. When a host program
// replaces that path, the guest kernel finds a new file at the next look-up
// of the name, and removes the mount. The sandbox would then see the file of
// the host, for example a .env file that the user saved in an editor.
//
// The kernel does not ask the host for a name that it asked for a short time
// before: a virtio-fs server gives each name a lifetime, 5 s in libkrun. So
// the keeper asks for each name one time each second, before the lifetime
// ends, and mounts the shadow again at once (internal/cover). Thus the keeper
// sees a new file before the other programs of the sandbox.
//
// Guest root can stop this: it can unmount a shadow. docs/workspaces.md tells
// the user that a shadow file does not stop hostile code.

const (
	// shadowPoll is the time between two looks. It is shorter than the
	// lifetime of a name in the virtio-fs server.
	shadowPoll = time.Second
	// maxShadowLog is the largest number of log lines of the keeper.
	maxShadowLog = 200
)

// keepShadows starts the shadow keeper. It runs until the VM powers off. An
// error goes to the log: the shadows of stage 0 are there.
func (s *vmBoot) keepShadows() {
	k, err := s.shadowKeeper(-1)
	if err != nil {
		s.log.printf("shadow keeper: %v; when the host replaces the path of a shadow, the sandbox sees the new file", err)
		return
	}
	if k == nil {
		return
	}
	go func() {
		if err := k.Run(); err != nil {
			s.log.printf("shadow keeper: %v", err)
		}
	}()
}

// shadowKeeper returns the keeper of the shadows of the boot configuration,
// or nil when there are none. It needs the mounts of stage 0. stop is
// cover.Options.Stop.
func (s *vmBoot) shadowKeeper(stop int) (*cover.Keeper, error) {
	var covers []*cover.Cover
	roots := map[string]int{}
	// The covers use the roots until the VM powers off. After an error,
	// nothing uses them.
	fail := func(err error) (*cover.Keeper, error) {
		for _, c := range covers {
			c.Close()
		}
		for _, fd := range roots {
			unix.Close(fd)
		}
		return nil, err
	}
	var errs error
	for _, sd := range s.cfg.Shadows {
		share := s.shareOf(sd.GuestPath)
		if share == "" {
			continue // The host cannot change this path.
		}
		root, ok := roots[share]
		if !ok {
			var err error
			root, err = unix.Open(s.rootPath(share), unix.O_PATH|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
			if err != nil {
				return fail(err)
			}
			roots[share] = root
		}
		item := cover.Item{Path: strings.TrimPrefix(sd.GuestPath, share+"/"), File: sd.File}
		if s.cfg.Review != nil && share == s.cfg.Review.Path {
			// The overlay keeps the old name of a file that the host replaced.
			view := s.rootPath(share)
			item.Drop = func() error {
				return dropNames(view, unix.OVERLAYFS_SUPER_MAGIC, unix.MS_NOSUID|unix.MS_NODEV)
			}
		}
		c, err := cover.New(root, item, s.rootPath(sd.GuestPath))
		if err != nil {
			errs = errors.Join(errs, err)
			continue
		}
		covers = append(covers, c)
	}
	if errs != nil {
		return fail(errs)
	}
	if len(covers) == 0 {
		return nil, nil
	}
	lines := 0
	k, err := cover.NewKeeper(covers, cover.Options{
		Poll: shadowPoll, Revalidate: true, Stop: stop,
		Log: func(format string, args ...any) {
			if lines++; lines <= maxShadowLog {
				s.log.printf("shadow keeper: "+format, args...)
			}
		},
	})
	if err != nil {
		return fail(err)
	}
	return k, nil
}
