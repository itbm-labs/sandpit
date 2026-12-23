//go:build linux

package agent

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"golang.org/x/sys/unix"

	"github.com/itbm-labs/sandpit/internal/guestproto"
)

// The xdg-open helper of open-url@1 (Config.Kit.OpenURL).
//
// The boot step bootKitOpenURL runs after startBrowser, so before the
// install hooks. It makes the folder guestproto.KitOpenURLDir in the
// folder of the BROWSER shim, with mode 0755, and the helper
// guestproto.KitOpenURLHelper in it. The helper is a symbolic link to the
// shim, so it is sandpit-init with the program name "xdg-open", and
// sandpit-init then runs as the shim (cmd/sandpit-init). The helper takes
// exactly one URL, as the shim does, and sends it through the BROWSER
// socket. The daemon checks the URL on the host and opens it there. The
// guest agent never opens a URL.
//
// kitOpenURLPath puts the folder first in the PATH of each hook, of the
// workload and of each exec, so that "xdg-open URL" runs the helper also
// when the image has its own xdg-open. The daemon sets BROWSER to the
// helper for the workload and for each exec, and for each hook that
// declares BROWSER.
//
// The boot step does nothing when the sandbox has no open-url setting, or
// when the BROWSER socket is off. The daemon turns the socket on for each
// sandbox with the open-url setting, and refuses the start when the guest
// does not have guestproto.FeatureKitOpenURL.
//
// checkKitOpenURL runs before the install hooks (runKitInstall) and again
// as the kit step "open-url", before the startup hooks and the workload.
// It makes the helper again, because a hook can remove it. When the guest
// cannot make the helper, for example because the BROWSER socket does not
// work, it stops the kit operation. Thus no hook and no workload of a
// sandbox with open-url@1 runs without the helper.

func init() {
	registerFeature(guestproto.FeatureKitOpenURL)
	registerKitStep("open-url", func(a *agent, kc *guestproto.KitConfig) error {
		return a.checkKitOpenURL(kc)
	})
}

// checkKitOpenURL makes sure that the xdg-open helper exists when the kits
// have the open-url setting. See the comment at the top of the file.
func (a *agent) checkKitOpenURL(kc *guestproto.KitConfig) error {
	if kc == nil || kc.OpenURL == nil {
		return nil
	}
	if !a.cfg.Browser || a.browserListener() == nil {
		return errors.New("the BROWSER socket does not work, so the guest has no xdg-open helper for open-url")
	}
	if err := makeKitOpenURL(a.sys.path(guestproto.BrowserSocketDir)); err != nil {
		return fmt.Errorf("make the xdg-open helper of open-url: %w", err)
	}
	return nil
}

// bootKitOpenURL is the boot step of the xdg-open helper.
func (a *agent) bootKitOpenURL() {
	if a.cfg.Kit == nil || a.cfg.Kit.OpenURL == nil {
		return
	}
	if !a.cfg.Browser {
		a.log.printf("open-url: the BROWSER socket is off, so the guest has no xdg-open helper")
		return
	}
	if a.browserListener() == nil {
		a.log.printf("open-url: the BROWSER socket does not work, so the guest has no xdg-open helper")
		return
	}
	if err := makeKitOpenURL(a.sys.path(guestproto.BrowserSocketDir)); err != nil {
		a.log.printf("make the xdg-open helper %s: %v", guestproto.KitOpenURLHelper, err)
		return
	}
	a.log.printf("the xdg-open helper of open-url is at %s", guestproto.KitOpenURLHelper)
}

// makeKitOpenURL makes the folder of the helper in the shim folder dir,
// and the helper in it: a symbolic link to the shim. The folder can exist
// from an earlier boot, but it must not be a symbolic link. An old helper
// is replaced, but only a symbolic link or a regular file. The shim must
// exist.
func makeKitOpenURL(dir string) error {
	fd, err := openDirNoFollow(dir)
	if err != nil {
		return err
	}
	defer unix.Close(fd)
	shim := filepath.Base(guestproto.BrowserShim)
	var st unix.Stat_t
	if err := unix.Fstatat(fd, shim, &st, 0); err != nil {
		return fmt.Errorf("the BROWSER shim is missing: %w", err)
	}
	name := filepath.Base(guestproto.KitOpenURLDir)
	if err := unix.Mkdirat(fd, name, 0o755); err != nil && !errors.Is(err, unix.EEXIST) {
		return fmt.Errorf("make the folder %s: %w", guestproto.KitOpenURLDir, err)
	}
	bfd, err := unix.Openat(fd, name, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		if errors.Is(err, unix.ELOOP) || errors.Is(err, unix.ENOTDIR) {
			return fmt.Errorf("%s is not a folder", guestproto.KitOpenURLDir)
		}
		return fmt.Errorf("open %s: %w", guestproto.KitOpenURLDir, err)
	}
	defer unix.Close(bfd)
	if err := unix.Fstat(bfd, &st); err != nil {
		return fmt.Errorf("examine %s: %w", guestproto.KitOpenURLDir, err)
	}
	if int(st.Uid) != os.Geteuid() || int(st.Gid) != os.Getegid() {
		if err := unix.Fchown(bfd, os.Geteuid(), os.Getegid()); err != nil {
			return fmt.Errorf("set the owner of %s: %w", guestproto.KitOpenURLDir, err)
		}
	}
	// The umask can remove bits of the mode of Mkdirat.
	if err := unix.Fchmod(bfd, 0o755); err != nil {
		return fmt.Errorf("set the mode of %s: %w", guestproto.KitOpenURLDir, err)
	}
	helper := filepath.Base(guestproto.KitOpenURLHelper)
	switch err := unix.Fstatat(bfd, helper, &st, unix.AT_SYMLINK_NOFOLLOW); {
	case err == nil:
		if t := st.Mode & unix.S_IFMT; t != unix.S_IFLNK && t != unix.S_IFREG {
			return fmt.Errorf("%s is not a symbolic link or a file", guestproto.KitOpenURLHelper)
		}
		if err := unix.Unlinkat(bfd, helper, 0); err != nil {
			return fmt.Errorf("remove the old helper: %w", err)
		}
	case !errors.Is(err, unix.ENOENT):
		return fmt.Errorf("examine the old helper: %w", err)
	}
	// A relative link works also when the guest root is not "/" (tests).
	return unix.Symlinkat("../"+shim, bfd, helper)
}

// kitOpenURLPath puts guestproto.KitOpenURLDir first in the PATH of env
// when the kits of the sandbox have the open-url setting. It removes the
// folder from the rest of the PATH. An empty PATH becomes the folder and
// the default PATH.
func kitOpenURLPath(kc *guestproto.KitConfig, env map[string]string) {
	if kc == nil || kc.OpenURL == nil {
		return
	}
	p, ok := env["PATH"]
	if !ok || p == "" {
		p = defaultPath
	}
	parts := []string{guestproto.KitOpenURLDir}
	for _, d := range strings.Split(p, ":") {
		if d != guestproto.KitOpenURLDir {
			parts = append(parts, d)
		}
	}
	env["PATH"] = strings.Join(parts, ":")
}
