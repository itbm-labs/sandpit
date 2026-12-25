package vmm

import (
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"strconv"
	"strings"

	"github.com/vishvananda/netlink"
	"golang.org/x/sys/unix"

	"github.com/itbm-labs/sandpit/internal/gateway/netconf"
	"github.com/itbm-labs/sandpit/internal/vmm/vmmconf"
)

// tapQueueLen is the queue length of the TAP device. A longer queue drops
// fewer guest frames in bursts.
const tapQueueLen = 4096

// openTAP makes the TAP device name (IFF_TAP | IFF_NO_PI) and returns its
// file descriptor.
func openTAP(name string) (int, error) {
	fd, err := unix.Open("/dev/net/tun", unix.O_RDWR|unix.O_CLOEXEC, 0)
	if err != nil {
		return -1, fmt.Errorf("open /dev/net/tun: %w (the user needs read and write access to it)", err)
	}
	ifr, err := unix.NewIfreq(name)
	if err != nil {
		unix.Close(fd)
		return -1, err
	}
	ifr.SetUint16(unix.IFF_TAP | unix.IFF_NO_PI)
	if err := unix.IoctlIfreq(fd, unix.TUNSETIFF, ifr); err != nil {
		unix.Close(fd)
		return -1, fmt.Errorf("make TAP device %s: %w", name, err)
	}
	return fd, nil
}

// setupNetwork brings up lo, makes the TAP device of the guest with the
// guest address and the default route through the gateway, and returns the
// TAP file descriptor.
func setupNetwork(mtu int) (int, error) {
	if mtu == 0 {
		mtu = netconf.MTU
	}
	lo, err := netlink.LinkByName("lo")
	if err != nil {
		return -1, fmt.Errorf("find lo: %w", err)
	}
	if err := netlink.LinkSetUp(lo); err != nil {
		return -1, fmt.Errorf("bring up lo: %w", err)
	}
	fd, err := openTAP(netconf.GuestInterface)
	if err != nil {
		return -1, err
	}
	fail := func(what string, err error) (int, error) {
		unix.Close(fd)
		return -1, fmt.Errorf("%s: %w", what, err)
	}
	link, err := netlink.LinkByName(netconf.GuestInterface)
	if err != nil {
		return fail("find TAP device", err)
	}
	if err := netlink.LinkSetMTU(link, mtu); err != nil {
		return fail("set MTU", err)
	}
	if err := netlink.LinkSetTxQLen(link, tapQueueLen); err != nil {
		return fail("set queue length", err)
	}
	if err := netlink.LinkSetUp(link); err != nil {
		return fail("bring up TAP device", err)
	}
	addr := &netlink.Addr{IPNet: &net.IPNet{
		IP:   net.IP(netconf.GuestIP.AsSlice()),
		Mask: net.CIDRMask(netconf.GuestPrefixLen, 32),
	}}
	if err := netlink.AddrAdd(link, addr); err != nil {
		return fail("add guest address", err)
	}
	if err := netlink.RouteAdd(&netlink.Route{LinkIndex: link.Attrs().Index, Gw: net.IP(netconf.GatewayIP.AsSlice())}); err != nil {
		return fail("add default route", err)
	}
	return fd, nil
}

// makeMountsPrivate stops mount events in this mount namespace from going
// to the host (and back).
func makeMountsPrivate() error {
	if err := unix.Mount("", "/", "", unix.MS_REC|unix.MS_PRIVATE, ""); err != nil {
		return fmt.Errorf("make mounts private: %w", err)
	}
	return nil
}

// mountOverlay mounts an overlay file system at target. The lower folders
// come with the lowest first. flags and extra are more mount flags and
// options; extra can be empty.
//
// The mount has no device nodes and no setuid programs on the host side
// (nodev, nosuid), so that the host never uses a device node or a setuid
// bit that the guest made there. The guest does not need them: gVisor
// implements its devices itself and refuses device nodes on this mount, and
// with --allow-suid it applies setuid bits in the guest itself.
//
// The kernel gets the lower folders as open file descriptors: the mount
// options have a limit of one page, and the paths of many folders are
// longer than that.
func mountOverlay(lowers []string, upper, work, target string, userxattr bool, flags uintptr, extra string) error {
	for _, p := range []string{upper, work} {
		if strings.ContainsAny(p, ",:\\") {
			return fmt.Errorf("overlayfs cannot use the path %q", p)
		}
	}
	if len(lowers) == 0 || len(lowers) > vmmconf.MaxLowerDirs {
		return fmt.Errorf("overlayfs with %d lower folders; the limit is 1 to %d", len(lowers), vmmconf.MaxLowerDirs)
	}
	// overlayfs wants the topmost folder first.
	names := make([]string, 0, len(lowers))
	for i := len(lowers) - 1; i >= 0; i-- {
		fd, err := unix.Open(lowers[i], unix.O_PATH|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
		if err != nil {
			return &os.PathError{Op: "open", Path: lowers[i], Err: err}
		}
		defer unix.Close(fd)
		names = append(names, "/proc/self/fd/"+strconv.Itoa(fd))
	}
	opts := "lowerdir=" + strings.Join(names, ":") + ",upperdir=" + upper + ",workdir=" + work
	if userxattr {
		opts += ",userxattr"
	}
	if extra != "" {
		opts += "," + extra
	}
	if err := unix.Mount("overlay", target, "overlay", unix.MS_NODEV|unix.MS_NOSUID|flags, opts); err != nil {
		return fmt.Errorf("mount overlayfs at %s: %w", target, err)
	}
	return nil
}

// isEmptyDir tells if dir is a folder with no entries. It does not follow a
// symbolic link at dir.
func isEmptyDir(dir string) (bool, error) {
	fi, err := os.Lstat(dir)
	if err != nil {
		return false, err
	}
	if !fi.IsDir() {
		return false, fmt.Errorf("%s is not a folder", dir)
	}
	f, err := os.Open(dir)
	if err != nil {
		return false, err
	}
	defer f.Close()
	_, err = f.Readdirnames(1)
	if errors.Is(err, io.EOF) {
		return true, nil
	}
	return false, err
}

// ensureDir makes dir with mode perm if it does not exist. An entry at dir
// that is not a folder, for example a symbolic link, is an error. It never
// follows a symbolic link at dir.
func ensureDir(dir string, perm os.FileMode) error {
	if err := os.Mkdir(dir, perm); err != nil && !errors.Is(err, os.ErrExist) {
		return err
	}
	fi, err := os.Lstat(dir)
	if err != nil {
		return err
	}
	if !fi.IsDir() {
		return fmt.Errorf("%s is not a folder", dir)
	}
	return nil
}

// ensureOwnedDir makes dir if it does not exist and, when it is empty,
// gives it the owner uid:gid and mode. It never follows a symbolic link at
// dir.
func ensureOwnedDir(dir string, uid, gid int, mode os.FileMode) error {
	if err := os.Mkdir(dir, mode); err != nil && !errors.Is(err, os.ErrExist) {
		return err
	}
	empty, err := isEmptyDir(dir)
	if err != nil {
		return err
	}
	if !empty {
		return nil
	}
	if err := os.Lchown(dir, uid, gid); err != nil {
		return fmt.Errorf("set owner of %s: %w", dir, err)
	}
	return os.Chmod(dir, mode)
}

// ensureOwnedFile makes the file p if it does not exist and, when it is
// empty, gives it the owner uid:gid and mode. An entry at p that is not a
// regular file, for example a symbolic link, is an error.
func ensureOwnedFile(p string, uid, gid int, mode os.FileMode) error {
	f, err := os.OpenFile(p, os.O_CREATE|os.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK, mode)
	if err != nil {
		return err
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return err
	}
	if !fi.Mode().IsRegular() {
		return fmt.Errorf("%s is not a file", p)
	}
	if fi.Size() > 0 {
		return nil
	}
	if err := f.Chown(uid, gid); err != nil {
		return fmt.Errorf("set owner of %s: %w", p, err)
	}
	return f.Chmod(mode)
}

// parentPID reads the parent process ID from /proc/<pid>/stat.
func parentPID(pid int) (int, error) {
	data, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat")
	if err != nil {
		return 0, err
	}
	return parseStatPPID(string(data))
}

// parseStatPPID reads field 4 of a /proc/<pid>/stat line. The command name
// in field 2 can hold spaces and parentheses, so the parse starts after the
// last ')'.
func parseStatPPID(stat string) (int, error) {
	i := strings.LastIndexByte(stat, ')')
	if i < 0 {
		return 0, errors.New("bad stat line")
	}
	f := strings.Fields(stat[i+1:])
	if len(f) < 2 {
		return 0, errors.New("bad stat line")
	}
	return strconv.Atoi(f[1])
}
