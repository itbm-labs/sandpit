package vmmconf

import (
	"os"
	"syscall"
)

// KrunSysProcAttr returns the process attributes of "sandpit-vmm krun" and
// "sandpit-vmm probe --krun". The helper gets a new session and a new
// network namespace. The namespace has no network interface but lo, so a
// VMM that the guest takes over has no network. The kernel can also make
// fallback tunnels there, such as sit0, which are down and have no address.
// The helper refuses to start in a namespace with another interface.
//
// A daemon that does not run as root (rootless) cannot make a network
// namespace alone, so the helper also gets a new user namespace. The
// namespace maps only the user ID and the group ID of the daemon, each to
// itself. Thus the helper needs no newuidmap, it has no capabilities, its
// files belong to the user, and the kvm group of the user still applies.
//
// The helper does not use the sync protocol of EnvSync.
func KrunSysProcAttr(rootless bool) *syscall.SysProcAttr {
	a := &syscall.SysProcAttr{Setsid: true, Cloneflags: syscall.CLONE_NEWNET}
	if rootless {
		uid, gid := os.Getuid(), os.Getgid()
		a.Cloneflags |= syscall.CLONE_NEWUSER
		a.UidMappings = []syscall.SysProcIDMap{{ContainerID: uid, HostID: uid, Size: 1}}
		a.GidMappings = []syscall.SysProcIDMap{{ContainerID: gid, HostID: gid, Size: 1}}
		a.GidMappingsEnableSetgroups = false
	}
	return a
}
