package agent

// The microVM mode of sandpit-init.
//
// In a microVM, the kernel starts sandpit-init as PID 1. The root file
// system is then the boot share: a read-only virtio-fs folder of the host
// with guestproto.BootConfigPath (see guestproto.BootConfig). Stage 0 makes
// the real root file system, and then the normal start (run) continues.
//
// Stage 0 of a sandbox:
//
//  1. Mount /proc, /sys and /dev in the boot share, and find the disks by
//     their virtio-blk serial in /sys/block/<name>/serial.
//  2. Make an ext4 file system on the read-write disk when the disk is new
//     (all zero). Stage 0 runs the static mke2fs of the boot share
//     (guestproto.BootMke2fsPath).
//  3. Mount a staging tmpfs on /mnt. Mount the base disk read-only and the
//     read-write disk, and mount an overlay of the two: the base disk is
//     the lower folder, upper/ and work/ on the read-write disk are the
//     upper and work folders. With BootConfig.LayersSerial, the base disk
//     has only the lower layers of the template: upper/ of the layers disk,
//     also read-only, has the changes of the other layers, and is a second
//     lower folder above the base disk. With BootConfig.ResetRoot (the first boot
//     after a recreate), stage 0 first removes upper/ and work/, so that
//     the root file system has no changes. The other folders of the
//     read-write disk stay. When the host made the read-write disk larger
//     (sandpit update --disk), stage 0 makes its file system larger too.
//  4. Make the overlay the root file system (pivot_root), and remove the
//     boot share from the mount tree.
//  5. Mount /proc, /sys, /dev, /dev/pts, /dev/shm, /dev/mqueue and the
//     cgroup2 file system. Stage 0 mounts no cgroup v1 file system. Make
//     the links /dev/fd, /dev/stdin, /dev/stdout and /dev/stderr.
//  6. Mount the /run tmpfs. The SSH agent folder /run/sandpit-ssh is thus
//     a folder in the /run tmpfs.
//  7. Bind docker/ of the read-write disk on BootConfig.DockerDir. Then
//     mount the shares in the sequence of their path depth (for example
//     /run/sandbox/source, then the workspace), and then bind shadow/<n>
//     of the read-write disk on each shadow folder. In a share, a mount
//     point must not be a symbolic link or be under one. In review mode
//     (BootConfig.Review), the review overlay takes the place of the
//     workspace share in this sequence (see below).
//  8. Copy config.json and ca.pem of the boot share into a tmpfs on
//     /.sandpit, with resolv.conf and hosts. Make /.sandpit read-only, and
//     bind resolv.conf and hosts on /etc/resolv.conf and /etc/hosts.
//
// Then sandpit-init sets the image environment of BootConfig.Env,
// configures the network card (netcfg_linux.go), listens on vsock port
// guestproto.VsockPort (vsock_linux.go), and runs as in the gVisor backend.
//
// In review mode, the host workspace is the read-only review share. It is
// the lower layer of an overlay, and the writes of the sandbox go to the
// upper layer on the read-write disk. Step 7 then does these steps:
//
//  1. Make guestproto.ReviewDir (mode 0700), and mount the review share at
//     guestproto.ReviewLowerDir before the other shares.
//  2. At the depth of BootReview.Path in the sequence of the shares, make
//     review/upper and review/work on the read-write disk. A new upper
//     folder gets the owner and the mode of the root of the lower layer.
//  3. Remove the entries of the prune list (guestproto.ReviewPruneName in
//     the boot share) from the upper layer with overlay.Prune. Then write
//     the list of the entries that stay (guestproto.ReviewBootName in
//     guestproto.ReviewDir) for the daemon.
//  4. Mount the overlay at BootReview.Path with overlay.MountOptions and
//     the "trusted.overlay." attributes.
//  5. Bind review/upper read-only at guestproto.ReviewUpperDir for the
//     guest agent (review.go).
//
// The shares in the workspace come after the overlay, and the shadow
// folders come after all shares. Thus their mount points are in the merged
// view (in the upper layer), never in the host workspace. The unmount of
// the read-write disk from /.sandpit does not stop the overlay, because
// overlayfs keeps its own reference to the upper folder. A bad prune list
// or a failed prune does not stop the boot: stage 0 logs the problem, and
// the upper layer keeps its entries, so that the user can still see the
// changes.
//
// Stage 0 of a builder VM makes an ext4 file system with no journal on the
// new disk and mounts it on /mnt/target. It does not change the root.
// sandpit-init then serves only guestproto.OpDiskBuild (diskbuild.go). With
// BootConfig.BaseSerial, the new disk is a layers disk: stage 0 also mounts
// the base disk read-only, and an overlay with the base disk as the lower
// folder and upper/ of the new disk as the upper folder. The layers go into
// this overlay, so the kernel writes the whiteouts, the opaque folders and
// the copies of changed files in the format that the overlay of a sandbox
// reads later.
//
// Stage 0 of an export VM (guestproto.BootModeExport) is in
// vminit_export_linux.go. sandpit-init then serves only
// guestproto.OpLayerExport (layerexport.go).
//
// When the network card sends its frames over vsock
// (guestproto.NetTransportVsock), startNetBridge (netbridge_linux.go)
// configures the network in place of configureNet.
//
// sandpit-init must not end as PID 1 of a VM, because the kernel then
// stops with an error. At the end, and after an error of stage 0, it
// writes the file system data to the disks and powers the VM off.

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"
	"unsafe"

	"golang.org/x/sys/unix"

	"github.com/itbm-labs/sandpit/internal/guestproto"
	"github.com/itbm-labs/sandpit/internal/overlay"
)

// Names in the boot share. The daemon writes them (see guestproto).
const (
	bootConfigFile = "config.json"
	bootCAFile     = "ca.pem"
	bootResolvFile = "resolv.conf"
	bootHostsFile  = "hosts"
)

const (
	// stageDir is the staging tmpfs in the boot share.
	stageDir = "/mnt"
	// maxGuestConfig is the largest config.json, as in readConfig.
	maxGuestConfig = 16 << 20
	// maxBootFile is the largest ca.pem, resolv.conf and hosts.
	maxBootFile = 1 << 20
	// diskWait is how long stage 0 waits for the disks to show in sysfs.
	diskWait = 10 * time.Second
	// mkfsTimeout limits a run of mke2fs.
	mkfsTimeout = 10 * time.Minute
	// vmAnswerWait is how long the shutdown call waits for the daemon to
	// close the stream before the VM powers off.
	vmAnswerWait = 2 * time.Second
	// sbProbeBytes is the start of a disk that stage 0 reads to find a
	// file system. It has the ext4 superblock.
	sbProbeBytes = 64 << 10
	// ext4MagicOffset is the offset of the ext4 magic number: the
	// superblock starts at 1024, and s_magic is at 0x38 in it.
	ext4MagicOffset = 1024 + 0x38
)

// isVMBoot tells if sandpit-init starts a microVM: root has a boot
// configuration and no gVisor guest folder. In the gVisor backend, the
// guest folder with ConfigPath is always there, so a template with a file
// /vm.json does not start the VM mode.
func isVMBoot(root string) bool {
	if _, err := os.Lstat(filepath.Join(root, guestproto.BootConfigPath)); err != nil {
		return false
	}
	_, err := os.Lstat(filepath.Join(root, guestproto.ConfigPath))
	return errors.Is(err, fs.ErrNotExist)
}

// runVM runs sandpit-init as PID 1 of a microVM. It powers the VM off at
// the end, so it does not return.
func runVM(o options, args []string) int {
	log := newLogger(o.stderr)
	if len(args) > 0 {
		// The kernel gives the words of its command line that it does not
		// know to init as arguments.
		log.printf("ignored %d arguments from the kernel command line", len(args))
	}
	return bootVM(o, newVMBoot(log, "/"), vmHooks{
		listen:    func() (net.Listener, error) { return listenVsock(guestproto.VsockPort) },
		network:   configureNet,
		netBridge: startNetBridge,
		setEnv:    replaceEnv,
		powerOff:  func() { powerOff(log) },

		keepShadows: (*vmBoot).keepShadows,
	})
}

// vmHooks are the parts of the VM mode after stage 0 that tests replace.
type vmHooks struct {
	// listen makes the listener of the agent.
	listen func() (net.Listener, error)
	// network configures the network card.
	network func(guestproto.NetConfig) error
	// netBridge configures the network for Ethernet frames over vsock
	// (guestproto.NetTransportVsock), in place of network.
	netBridge func(guestproto.NetConfig) error
	// setEnv replaces the environment of the process.
	setEnv func([]string)
	// keepShadows starts the shadow keeper (shadowkeep_linux.go).
	keepShadows func(*vmBoot)
	// powerOff powers the VM off. In a VM, it does not return.
	powerOff func()
}

// bootVM runs stage 0, then the agent, and then powers the VM off.
func bootVM(o options, s *vmBoot, h vmHooks) int {
	r, err := s.stage0()
	if err != nil {
		s.log.printf("stage 0: %v", err)
		h.powerOff()
		return 1
	}
	h.setEnv(r.env)
	if h.keepShadows != nil && r.build == nil && r.export == nil {
		h.keepShadows(s)
	}
	network := h.network
	if r.net.Transport == guestproto.NetTransportVsock {
		network = h.netBridge
	}
	if network == nil {
		s.log.printf("configure the network: no network bridge for the transport %s", r.net.Transport)
	} else if err := network(r.net); err != nil {
		// The agent still serves exec calls, so that the problem can be
		// examined.
		s.log.printf("configure the network: %v", err)
	}
	ln, err := h.listen()
	if err != nil {
		s.log.printf("listen on vsock port %d: %v", guestproto.VsockPort, err)
		h.powerOff()
		return 1
	}
	s.log.printf("listening on vsock port %d", guestproto.VsockPort)
	o.vm = true
	o.listener = ln
	o.build = r.build
	o.export = r.export
	o.rwDisk = r.rwDisk
	if r.build == nil && r.export == nil {
		o.root = sysRoot(s.root)
		o.configPath = s.rootPath(guestproto.ConfigPath)
	} else {
		o.root = sysRoot(s.boot)
	}
	code := run(o)
	h.powerOff()
	return code
}

// replaceEnv makes env the environment of sandpit-init. The guest agent
// uses its own environment as the image environment.
func replaceEnv(env []string) {
	os.Clearenv()
	for _, kv := range env {
		if k, v, ok := strings.Cut(kv, "="); ok {
			_ = os.Setenv(k, v)
		}
	}
}

// powerOff writes the file system data to the disks and powers the VM
// off. It does not return: when the power off fails, it waits forever,
// because PID 1 must not end.
func powerOff(log *logger) {
	unix.Sync()
	log.printf("powering the VM off")
	if err := unix.Reboot(powerOffCmd(runtime.GOARCH, hasACPI())); err != nil {
		log.printf("power off: %v", err)
	}
	for {
		time.Sleep(time.Hour)
	}
}

// powerOffCmd returns the reboot command that ends the VM. An x86-64
// guest with no ACPI cannot power off: the kernel halts the CPUs, and the
// VMM does not stop. libkrun gives an x86-64 guest no ACPI. There, the
// guest restarts through the keyboard controller (reboot=k on the kernel
// command line of libkrun), and libkrun then ends the VMM process. An
// Arm64 guest powers off through PSCI.
func powerOffCmd(goarch string, acpi bool) int {
	if goarch == "amd64" && !acpi {
		return unix.LINUX_REBOOT_CMD_RESTART
	}
	return unix.LINUX_REBOOT_CMD_POWER_OFF
}

// hasACPI tells if the kernel uses ACPI: only then does it make
// /sys/firmware/acpi.
func hasACPI() bool {
	_, err := os.Stat("/sys/firmware/acpi")
	return err == nil
}

// vmSys are the system calls of stage 0. Tests replace them.
type vmSys struct {
	mount   func(source, target, fstype string, flags uintptr, data string) error
	unmount func(target string, flags int) error
	// switchRoot makes newRoot the root folder, and removes the old root
	// from the mount tree.
	switchRoot func(newRoot string) error
	// run runs a program with a time limit and returns its output.
	run func(timeout time.Duration, prog string, args ...string) ([]byte, error)
	// mounted tells if a folder is a mount point.
	mounted func(path string) bool
	chown   func(path string, uid, gid int) error
	// ownedByRoot tells if a file belongs to the user and group root.
	ownedByRoot func(fi fs.FileInfo) bool
	// resize gives the mounted ext4 file system at dir the size of blocks
	// blocks.
	resize func(dir string, blocks uint64) error
}

func realVMSys() vmSys {
	return vmSys{
		mount:      unix.Mount,
		unmount:    unix.Unmount,
		switchRoot: pivotRoot,
		run:        runProgram,
		mounted:    isMountPoint,
		chown:      os.Lchown,
		ownedByRoot: func(fi fs.FileInfo) bool {
			st, ok := fi.Sys().(*syscall.Stat_t)
			return ok && st.Uid == 0 && st.Gid == 0
		},
		resize: resizeExt4,
	}
}

// ext4ResizeFS is EXT4_IOC_RESIZE_FS, _IOW('f', 16, __u64). The kernel
// makes a mounted ext4 file system larger with it.
const ext4ResizeFS = 0x40086610

func resizeExt4(dir string, blocks uint64) error {
	f, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer f.Close()
	if _, _, errno := unix.Syscall(unix.SYS_IOCTL, f.Fd(), ext4ResizeFS, uintptr(unsafe.Pointer(&blocks))); errno != 0 {
		return errno
	}
	return nil
}

// vmBoot is the state of stage 0.
type vmBoot struct {
	log *logger
	sys vmSys
	// boot is the root folder of the boot share: "/" in the VM.
	boot string
	// sysBlock is the sysfs folder of the block devices. Empty means
	// /sys/block in the boot share.
	sysBlock string
	// root is the root folder of the sandbox after the switch: "/" in the
	// VM.
	root string
	// diskWait is how long stage 0 waits for the disks.
	diskWait time.Duration

	cfg   *guestproto.BootConfig
	files bootFiles
	// uid and gid are the owner of a new shadow folder and of the shares
	// with Share.AgentOwner: the agent user, or the image user of an sbx@1
	// kit (setImageUser).
	uid, gid int
	// imageUser is the user of the image config of an sbx@1 kit, or nil.
	imageUser *string
	// reviewOwned tells that the files of the review share belong to uid
	// and gid (mountShare).
	reviewOwned bool
	// prune is the prune list of the review overlay. It is nil when the
	// sandbox is not in review mode, or when no entry is to be pruned.
	prune []guestproto.ReviewPrune
	// rwDisk is the open root folder of the read-write disk.
	rwDisk *os.File
}

// bootFiles are the files of the boot share that stage 0 copies.
type bootFiles struct {
	config, ca, resolv, hosts []byte
}

// vmReady is the result of stage 0.
type vmReady struct {
	// build is the target disk of a builder VM. It is nil for a sandbox.
	build *buildTarget
	// export is the disk of an export VM. It is nil for a sandbox.
	export *exportTarget
	env    []string
	net    guestproto.NetConfig
	// rwDisk is the open root folder of the read-write disk of a sandbox,
	// or nil. The mount is not in the mount tree of the guest.
	rwDisk *os.File
}

func newVMBoot(log *logger, boot string) *vmBoot {
	return &vmBoot{log: log, sys: realVMSys(), boot: boot, root: "/", diskWait: diskWait}
}

func (s *vmBoot) bootPath(p string) string { return filepath.Join(s.boot, p) }
func (s *vmBoot) rootPath(p string) string { return filepath.Join(s.root, p) }

// devPath is the path of a disk device before the switch of the root.
func (s *vmBoot) devPath(name string) string { return s.bootPath("/dev/" + name) }

// mnt mounts a file system and gives an error with the target.
func (s *vmBoot) mnt(source, target, fstype string, flags uintptr, data string) error {
	if err := s.sys.mount(source, target, fstype, flags, data); err != nil {
		return fmt.Errorf("mount %s on %s: %w", fstype, target, err)
	}
	return nil
}

// bind binds source on target. With ro, it then makes the bind read-only.
func (s *vmBoot) bind(source, target string, ro bool) error {
	if err := s.sys.mount(source, target, "", unix.MS_BIND, ""); err != nil {
		return fmt.Errorf("bind %s on %s: %w", source, target, err)
	}
	if ro {
		if err := s.sys.mount("", target, "", unix.MS_BIND|unix.MS_REMOUNT|unix.MS_RDONLY, ""); err != nil {
			return fmt.Errorf("make %s read-only: %w", target, err)
		}
	}
	return nil
}

// stage0 makes the root file system of the VM. See the comment at the
// top of this file.
func (s *vmBoot) stage0() (*vmReady, error) {
	if err := s.readBoot(); err != nil {
		return nil, err
	}
	s.log.printf("stage 0: boot mode %s", s.cfg.Mode)
	if err := s.mountEarly(); err != nil {
		return nil, err
	}
	serials := []string{s.cfg.RWSerial}
	for _, sn := range []string{s.cfg.BaseSerial, s.cfg.LayersSerial} {
		if sn != "" {
			serials = append(serials, sn)
		}
	}
	disks, err := s.findDisks(serials)
	if err != nil {
		return nil, err
	}
	if s.cfg.Mode == guestproto.BootModeBuild {
		t, err := s.stageBuild(disks[s.cfg.RWSerial], disks[s.cfg.BaseSerial])
		if err != nil {
			return nil, err
		}
		return &vmReady{build: t}, nil
	}
	if s.cfg.Mode == guestproto.BootModeExport {
		t, err := s.stageExport(disks[s.cfg.RWSerial])
		if err != nil {
			return nil, err
		}
		return &vmReady{export: t}, nil
	}
	if err := s.stageSandbox(disks[s.cfg.BaseSerial], disks[s.cfg.LayersSerial], disks[s.cfg.RWSerial]); err != nil {
		return nil, err
	}
	return &vmReady{env: slices.Clone(s.cfg.Env), net: s.cfg.Net, rwDisk: s.rwDisk}, nil
}

// readBoot reads the boot configuration and the files of the boot share.
func (s *vmBoot) readBoot() error {
	data, err := readFileMax(s.bootPath(guestproto.BootConfigPath), guestproto.MaxBootConfig)
	if err != nil {
		return err
	}
	if s.cfg, err = guestproto.ParseBootConfig(data); err != nil {
		return err
	}
	if s.cfg.Mode == guestproto.BootModeBuild || s.cfg.Mode == guestproto.BootModeExport {
		// A builder VM and an export VM have no guest configuration.
		return nil
	}
	if s.files.config, err = readFileMax(s.bootPath(bootConfigFile), maxGuestConfig); err != nil {
		return err
	}
	var cfg guestproto.Config
	if err := json.Unmarshal(s.files.config, &cfg); err != nil {
		return fmt.Errorf("parse %s of the boot share: %w", bootConfigFile, err)
	}
	s.uid, s.gid = agentOwner(cfg)
	if cfg.Kit != nil && cfg.Kit.ImageUser {
		s.imageUser = &cfg.Kit.User
	}
	for _, f := range []struct {
		name string
		dst  *[]byte
	}{{bootCAFile, &s.files.ca}, {bootResolvFile, &s.files.resolv}, {bootHostsFile, &s.files.hosts}} {
		data, err := readFileMax(s.bootPath(f.name), maxBootFile)
		if errors.Is(err, fs.ErrNotExist) {
			continue // the guest agent logs a missing CA certificate
		}
		if err != nil {
			return err
		}
		*f.dst = data
	}
	if s.cfg.Review != nil {
		// The boot share leaves the mount tree at the switch of the
		// root, so stage 0 reads the prune list now.
		s.prune = s.readPrune()
	}
	return nil
}

// readPrune reads the prune list of the review overlay from the boot share,
// with the limits of guestproto.ReadReviewPrune. A missing list prunes no
// entries. A bad list is logged and prunes no entries: the sandbox then
// starts with all its changes, so that the user can still see them.
func (s *vmBoot) readPrune() []guestproto.ReviewPrune {
	list, err := guestproto.ReadReviewPrune(s.bootPath(guestproto.ReviewPruneName))
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return nil
	case err != nil:
		s.log.printf("stage 0: read the prune list of the review overlay: %v; stage 0 prunes no entries", err)
		return nil
	}
	return list
}

// agentOwner returns the UID and GID of the agent user, with the defaults
// of configDefaults.
func agentOwner(cfg guestproto.Config) (int, int) {
	if cfg.AgentUser == "root" {
		return 0, 0
	}
	uid, gid := cfg.AgentUID, cfg.AgentGID
	if uid <= 0 {
		uid = defaultAgentID
	}
	if gid <= 0 {
		gid = uid
	}
	return uid, gid
}

// setImageUser finds the image user of an sbx@1 kit in the new root, and
// gives the shares and the shadow folders to it: that user runs the
// workload, and not the agent user of the config (agent.kitBootUser). The
// switch of the root is done, so a link in /etc cannot leave the new root.
// On an error the agent user stays the owner. The guest agent then reports
// the same error for the kit.
func (s *vmBoot) setImageUser() {
	if s.imageUser == nil {
		return
	}
	u, err := findImageUser(s.rootPath, *s.imageUser)
	if err != nil {
		s.log.printf("stage 0: find the owner of the shares: %v; the shares belong to the agent user", err)
		return
	}
	s.uid, s.gid = u.UID, u.GID
}

// readFileMax reads a file and refuses a file larger than limit bytes.
func readFileMax(p string, limit int64) ([]byte, error) {
	data, err := readLimited(p, limit+1)
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > limit {
		return nil, fmt.Errorf("%s is larger than %d bytes", p, limit)
	}
	return data, nil
}

// mountEarly mounts /proc, /sys and /dev in the boot share. The kernel can
// mount /dev itself (CONFIG_DEVTMPFS_MOUNT).
func (s *vmBoot) mountEarly() error {
	for _, m := range []struct {
		fstype, dir string
		flags       uintptr
		data        string
	}{
		{"proc", "/proc", unix.MS_NOSUID | unix.MS_NODEV | unix.MS_NOEXEC, ""},
		{"sysfs", "/sys", unix.MS_NOSUID | unix.MS_NODEV | unix.MS_NOEXEC, ""},
		{"devtmpfs", "/dev", unix.MS_NOSUID, "mode=0755"},
	} {
		dir := s.bootPath(m.dir)
		if s.sys.mounted(dir) {
			continue
		}
		if err := s.mnt(m.fstype, dir, m.fstype, m.flags, m.data); err != nil {
			return err
		}
	}
	return nil
}

// findDisks returns the device name of each serial. It waits up to
// s.diskWait for a disk that is not there yet.
func (s *vmBoot) findDisks(serials []string) (map[string]string, error) {
	dir := s.sysBlock
	if dir == "" {
		dir = s.bootPath("/sys/block")
	}
	deadline := time.Now().Add(s.diskWait)
	for {
		found, err := scanDisks(dir, serials)
		if err != nil {
			return nil, err
		}
		if len(found) == len(serials) {
			return found, nil
		}
		if !time.Now().Before(deadline) {
			for _, sn := range serials {
				if _, ok := found[sn]; !ok {
					return nil, fmt.Errorf("no disk has the serial %s", sn)
				}
			}
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// scanDisks reads the serial of each block device in dir, the sysfs
// folder /sys/block. It returns the device name of each wanted serial.
// Two disks with the same wanted serial are an error.
func scanDisks(dir string, serials []string) (map[string]string, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, fmt.Errorf("list the disks: %w", err)
	}
	found := map[string]string{}
	for _, e := range entries {
		name := e.Name()
		if !isDiskName(name) {
			continue
		}
		data, err := readLimited(filepath.Join(dir, name, "serial"), 256)
		if err != nil {
			continue // not a virtio-blk disk, for example a loop device
		}
		sn := strings.TrimRight(string(data), "\x00\n\r\t ")
		if !slices.Contains(serials, sn) {
			continue
		}
		if other, ok := found[sn]; ok {
			return nil, fmt.Errorf("the disks %s and %s have the same serial %s", other, name, sn)
		}
		found[sn] = name
	}
	return found, nil
}

// isDiskName tells if name is a safe device name: a-z, 0-9 and '-'.
func isDiskName(name string) bool {
	if name == "" || len(name) > 32 {
		return false
	}
	for _, r := range name {
		if !(r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || r == '-') {
			return false
		}
	}
	return true
}

// diskState is what stage 0 finds at the start of a disk.
type diskState int

const (
	diskEmpty diskState = iota // all zero: a new sparse image
	diskExt4                   // an ext4 (or ext2, ext3) file system
	diskOther                  // other data
)

func (d diskState) String() string {
	switch d {
	case diskEmpty:
		return "empty"
	case diskExt4:
		return "ext4"
	}
	return "unknown data"
}

// probeDisk reads the start of a disk device.
func probeDisk(dev string) (diskState, error) {
	f, err := os.Open(dev)
	if err != nil {
		return diskOther, err
	}
	defer f.Close()
	buf := make([]byte, sbProbeBytes)
	n, err := io.ReadFull(f, buf)
	if err != nil && !errors.Is(err, io.ErrUnexpectedEOF) && !errors.Is(err, io.EOF) {
		return diskOther, fmt.Errorf("read %s: %w", dev, err)
	}
	buf = buf[:n]
	if len(buf) >= ext4MagicOffset+2 && buf[ext4MagicOffset] == 0x53 && buf[ext4MagicOffset+1] == 0xef {
		return diskExt4, nil
	}
	if len(bytes.Trim(buf, "\x00")) == 0 {
		return diskEmpty, nil
	}
	return diskOther, nil
}

// mkfs makes an ext4 file system on a disk. empty tells that the disk is
// all zero, so that mke2fs need not write zeros to the inode tables and
// the journal. A sparse image on the host then stays small.
func (s *vmBoot) mkfs(dev, label string, empty, journal bool) error {
	ext := "nodiscard"
	if empty {
		ext += ",assume_storage_prezeroed=1"
	}
	args := []string{"-q", "-F", "-t", "ext4", "-m", "0", "-L", label, "-E", ext}
	if !journal {
		// A base disk is read-only after the build, so it needs no
		// journal. More inodes fit the many small files of an image.
		args = append(args, "-O", "^has_journal", "-i", "8192")
	}
	args = append(args, dev)
	prog := s.bootPath(guestproto.BootMke2fsPath)
	s.log.printf("stage 0: making the file system of %s", filepath.Base(dev))
	if out, err := s.sys.run(mkfsTimeout, prog, args...); err != nil {
		return fmt.Errorf("mke2fs on %s: %w: %s", filepath.Base(dev), err, bytes.TrimSpace(out))
	}
	return nil
}

// layersUpper is the folder of a layers disk with the changes of its layers,
// in the format of the upper layer of overlayfs.
const layersUpper = "upper"

// stageBuild formats and mounts the new disk of a builder VM. With a base
// disk, the new disk is a layers disk above it.
func (s *vmBoot) stageBuild(disk, baseDisk string) (*buildTarget, error) {
	dev := s.devPath(disk)
	st, err := probeDisk(dev)
	if err != nil {
		return nil, err
	}
	label := "sandpit-base"
	if baseDisk != "" {
		label = "sandpit-layers"
	}
	if err := s.mkfs(dev, label, st == diskEmpty, false); err != nil {
		return nil, err
	}
	stage := s.bootPath(stageDir)
	if err := s.mnt("tmpfs", stage, "tmpfs", unix.MS_NOSUID|unix.MS_NODEV, "mode=0755"); err != nil {
		return nil, err
	}
	target := filepath.Join(stage, "target")
	if err := os.Mkdir(target, 0o755); err != nil {
		return nil, err
	}
	if err := s.mnt(dev, target, "ext4", 0, ""); err != nil {
		return nil, err
	}
	// Images have no lost+found folder.
	_ = os.Remove(filepath.Join(target, "lost+found"))
	t := &buildTarget{
		dir: target,
		finish: func() error {
			unix.Sync()
			// A read-only remount writes the clean state of the file
			// system, as an unmount does.
			if err := s.sys.mount("", target, "", unix.MS_REMOUNT|unix.MS_RDONLY, ""); err != nil {
				return fmt.Errorf("make the disk read-only: %w", err)
			}
			return nil
		},
	}
	if baseDisk == "" {
		return t, nil
	}
	merged, unmount, err := s.mountLayers(baseDisk, target)
	if err != nil {
		return nil, err
	}
	readOnly := t.finish
	t.dir, t.finish = merged, func() error {
		if err := unmount(); err != nil {
			return err
		}
		return readOnly()
	}
	return t, nil
}

// mountLayers mounts the base disk, and an overlay with the new layers disk
// at target above it. It returns the merged view, and a function that
// unmounts the overlay and leaves only the changes on the layers disk.
func (s *vmBoot) mountLayers(baseDisk, target string) (merged string, unmount func() error, err error) {
	stage := s.bootPath(stageDir)
	base := filepath.Join(stage, "base")
	merged = filepath.Join(stage, "merged")
	for _, d := range []string{base, merged} {
		if err := os.Mkdir(d, 0o755); err != nil {
			return "", nil, err
		}
	}
	if err := s.mnt(s.devPath(baseDisk), base, "ext4", unix.MS_RDONLY, ""); err != nil {
		return "", nil, err
	}
	upper, work := filepath.Join(target, layersUpper), filepath.Join(target, "work")
	if err := s.makeUpper(base, upper); err != nil {
		return "", nil, err
	}
	if err := os.Mkdir(work, 0o700); err != nil {
		return "", nil, err
	}
	// The options stop overlayfs from keeping a file partly on the base
	// disk (redirect_dir, metacopy) and from an index of the base disk,
	// because a sandbox mounts the disks in another overlay.
	opts := "lowerdir=" + base + ",upperdir=" + upper + ",workdir=" + work + ",redirect_dir=nofollow,metacopy=off,index=off"
	if err := s.mnt("overlay", merged, "overlay", 0, opts); err != nil {
		return "", nil, err
	}
	return merged, func() error {
		if err := s.sys.unmount(merged, 0); err != nil {
			return fmt.Errorf("unmount the layers: %w", err)
		}
		if err := os.RemoveAll(work); err != nil {
			return fmt.Errorf("remove the work folder of the layers: %w", err)
		}
		return nil
	}, nil
}

// stageSandbox makes the root file system of a sandbox and switches to it.
// layersDisk is empty when the base disk has all the layers of the template.
func (s *vmBoot) stageSandbox(baseDisk, layersDisk, rwDisk string) error {
	rwDev := s.devPath(rwDisk)
	st, err := probeDisk(rwDev)
	if err != nil {
		return err
	}
	switch st {
	case diskEmpty:
		if err := s.mkfs(rwDev, "sandpit-rw", true, true); err != nil {
			return err
		}
	case diskOther:
		// Never make a file system over data: the disk can be damaged.
		return errors.New("the read-write disk has data but no ext4 file system")
	}

	stage := s.bootPath(stageDir)
	if err := s.mnt("tmpfs", stage, "tmpfs", unix.MS_NOSUID|unix.MS_NODEV, "mode=0700"); err != nil {
		return err
	}
	base, rw, newRoot := filepath.Join(stage, "base"), filepath.Join(stage, "rw"), filepath.Join(stage, "root")
	for _, d := range []string{base, rw, newRoot} {
		if err := os.Mkdir(d, 0o755); err != nil {
			return err
		}
	}
	if err := s.mnt(s.devPath(baseDisk), base, "ext4", unix.MS_RDONLY, ""); err != nil {
		return err
	}
	// top is the topmost lower folder: its root folder gives the owner and
	// the mode of the root folder. lower are the lower folders, the topmost
	// one first.
	top, lower := base, base
	if layersDisk != "" {
		layers := filepath.Join(stage, "layers")
		if err := os.Mkdir(layers, 0o755); err != nil {
			return err
		}
		if err := s.mnt(s.devPath(layersDisk), layers, "ext4", unix.MS_RDONLY, ""); err != nil {
			return err
		}
		top = filepath.Join(layers, layersUpper)
		lower = top + ":" + base
	}
	if err := s.mnt(rwDev, rw, "ext4", 0, ""); err != nil {
		return err
	}
	if st == diskExt4 {
		s.growFS(rwDev, rw)
	}
	// For a checkpoint (freeze.go). The switch of the root removes the
	// mount from the mount tree, and this file still leads to it.
	if s.rwDisk, err = os.Open(rw); err != nil {
		return err
	}
	upper, work := filepath.Join(rw, "upper"), filepath.Join(rw, "work")
	if s.cfg.ResetRoot {
		if err := s.resetRoot(upper, work); err != nil {
			return err
		}
	}
	if err := s.makeUpper(top, upper); err != nil {
		return err
	}
	if err := os.MkdirAll(work, 0o700); err != nil {
		return err
	}
	opts := "lowerdir=" + lower + ",upperdir=" + upper + ",workdir=" + work
	if err := s.mnt("overlay", newRoot, "overlay", 0, opts); err != nil {
		return err
	}
	if err := s.sys.switchRoot(newRoot); err != nil {
		return fmt.Errorf("switch to the root file system: %w", err)
	}
	if err := s.mountSystem(); err != nil {
		return err
	}
	if err := s.mountData(rwDisk); err != nil {
		return err
	}
	return s.mountGuestDir()
}

// growFS makes the ext4 file system of the read-write disk dev, mounted at
// dir, larger when the host made the disk larger. A failure does not stop
// the boot: the sandbox then has the free space that it had before, and the
// next boot tries again.
func (s *vmBoot) growFS(dev, dir string) {
	now, max, err := ext4Blocks(dev)
	if err == nil {
		if max <= now {
			return
		}
		s.log.printf("stage 0: the disk is larger than its file system; making the file system larger, from %d to %d blocks", now, max)
		err = s.sys.resize(dir, max)
	}
	if err != nil {
		s.log.printf("stage 0: cannot make the file system of the disk larger: %v", err)
	}
}

// ext4Blocks returns the number of blocks of the ext4 file system on the
// disk dev, and the number of blocks that fit the disk.
func ext4Blocks(dev string) (now, max uint64, err error) {
	f, err := os.Open(dev)
	if err != nil {
		return 0, 0, err
	}
	defer f.Close()
	// The superblock: s_blocks_count_lo, s_log_block_size,
	// s_feature_incompat with the flag 64BIT, and s_blocks_count_hi.
	sb := make([]byte, 1024)
	if _, err := f.ReadAt(sb, 1024); err != nil {
		return 0, 0, fmt.Errorf("read the superblock: %w", err)
	}
	now = uint64(binary.LittleEndian.Uint32(sb[0x04:]))
	if binary.LittleEndian.Uint32(sb[0x60:])&0x80 != 0 {
		now |= uint64(binary.LittleEndian.Uint32(sb[0x150:])) << 32
	}
	shift := binary.LittleEndian.Uint32(sb[0x18:])
	if now == 0 || shift > 6 {
		return 0, 0, errors.New("the superblock is not valid")
	}
	// The size of a block device: the kernel seeks to its end.
	size, err := f.Seek(0, io.SeekEnd)
	if err != nil {
		return 0, 0, fmt.Errorf("get the size of the disk: %w", err)
	}
	return now, uint64(size) >> (10 + shift), nil
}

// resetRoot removes the upper and the work folder of the root overlay, for
// the first boot after a recreate. The folders have fixed names on the
// read-write disk, and os.RemoveAll does not follow symbolic links.
func (s *vmBoot) resetRoot(upper, work string) error {
	for _, dir := range []string{upper, work} {
		if err := os.RemoveAll(dir); err != nil {
			return fmt.Errorf("remove the changes to the root file system: %w", err)
		}
	}
	s.log.printf("stage 0: removed the changes to the root file system for the recreate; the other data of the disk stays")
	return nil
}

// makeUpper makes the upper folder of an overlay when it does not exist. It
// gets the mode and the owner of lower, the topmost lower folder, because
// the root folder of the overlay shows them.
func (s *vmBoot) makeUpper(lower, upper string) error {
	if _, err := os.Lstat(upper); err == nil {
		return nil
	}
	fi, err := os.Stat(lower)
	if err != nil {
		return err
	}
	if err := os.Mkdir(upper, fi.Mode().Perm()); err != nil {
		return err
	}
	if st, ok := fi.Sys().(*syscall.Stat_t); ok {
		if err := s.sys.chown(upper, int(st.Uid), int(st.Gid)); err != nil {
			return err
		}
	}
	return os.Chmod(upper, fi.Mode().Perm())
}

// mountSystem mounts the system file systems in the new root. The shm,
// mqueue and cgroup2 mounts are optional: a failure is logged.
func (s *vmBoot) mountSystem() error {
	const (
		nsd  = unix.MS_NOSUID | unix.MS_NODEV
		nsde = nsd | unix.MS_NOEXEC
	)
	for _, m := range []struct {
		fstype, source, dir string
		flags               uintptr
		data                string
		optional            bool
	}{
		{"proc", "proc", "/proc", nsde, "", false},
		{"sysfs", "sysfs", "/sys", nsde, "", false},
		{"devtmpfs", "devtmpfs", "/dev", unix.MS_NOSUID, "mode=0755", false},
		{"devpts", "devpts", "/dev/pts", unix.MS_NOSUID | unix.MS_NOEXEC, "newinstance,ptmxmode=0666,mode=0620,gid=5", false},
		{"tmpfs", "shm", "/dev/shm", nsd, "mode=1777", true},
		{"mqueue", "mqueue", "/dev/mqueue", nsde, "", true},
		{"cgroup2", "cgroup2", "/sys/fs/cgroup", nsde | unix.MS_RELATIME, "", true},
	} {
		dir := s.rootPath(m.dir)
		err := os.MkdirAll(dir, 0o755)
		if err == nil {
			err = s.mnt(m.source, dir, m.fstype, m.flags, m.data)
		}
		if err != nil {
			if !m.optional {
				return err
			}
			s.log.printf("stage 0: %v", err)
		}
	}
	s.makeDevLinks()
	return nil
}

// devLinks are the symbolic links of /dev that devtmpfs does not make. The
// gVisor backend has them too. For example, bash uses /dev/fd for "<(...)",
// and scripts write to /dev/stderr.
var devLinks = [][2]string{
	{"fd", "/proc/self/fd"},
	{"stdin", "/proc/self/fd/0"},
	{"stdout", "/proc/self/fd/1"},
	{"stderr", "/proc/self/fd/2"},
}

// makeDevLinks makes the links of devLinks in /dev of the new root. It
// keeps an item that is there. An error is logged.
func (s *vmBoot) makeDevLinks() {
	for _, l := range devLinks {
		p := s.rootPath("/dev/" + l[0])
		if err := os.Symlink(l[1], p); err != nil && !errors.Is(err, fs.ErrExist) {
			s.log.printf("stage 0: make the link %s: %v", p, err)
		}
	}
}

// mountData mounts the data folders: /run, the Docker folder, the shares
// (with the review overlay in review mode) and the shadow folders and
// files, in that sequence. The Docker folder, the shadow folders and the upper layer of
// the review overlay are on the read-write disk. Stage 0 mounts that disk
// on /.sandpit for a short time to bind them, before /.sandpit gets its
// own tmpfs. No other process runs yet.
func (s *vmBoot) mountData(rwDisk string) error {
	cfg := s.cfg
	s.setImageUser()
	run := s.rootPath("/run")
	if err := os.MkdirAll(run, 0o755); err != nil {
		return err
	}
	if err := s.mnt("tmpfs", run, "tmpfs", unix.MS_NOSUID|unix.MS_NODEV, "mode=0755"); err != nil {
		return err
	}
	tmp := s.rootPath(guestproto.GuestDir)
	needRW := cfg.DockerDir != "" || len(cfg.Shadows) > 0 || cfg.Review != nil
	if needRW {
		if err := os.MkdirAll(tmp, 0o755); err != nil {
			return err
		}
		if err := s.mnt(s.rootPath("/dev/"+rwDisk), tmp, "ext4", 0, ""); err != nil {
			return err
		}
	}
	if cfg.DockerDir != "" {
		src := filepath.Join(tmp, "docker")
		if err := mkdirNew(src, 0o710); err != nil {
			return err
		}
		dst := s.rootPath(cfg.DockerDir)
		if err := os.MkdirAll(dst, 0o710); err != nil {
			return err
		}
		if err := s.bind(src, dst, false); err != nil {
			return err
		}
	}
	if cfg.Review != nil {
		// Only root can see the lower and the upper layer.
		dir := s.rootPath(guestproto.ReviewDir)
		if err := os.Mkdir(dir, 0o700); err != nil {
			return err
		}
		if err := os.Chmod(dir, 0o700); err != nil {
			return err
		}
	}
	for _, m := range s.dataMounts() {
		if m.review {
			if err := s.mountReview(tmp); err != nil {
				return err
			}
			continue
		}
		sh := m.share
		dst := s.rootPath(sh.Path)
		if err := s.mountPoint(sh.Path); err != nil {
			return err
		}
		var flags uintptr
		if sh.ReadOnly {
			flags = unix.MS_RDONLY
		}
		owned, err := s.mountShare(sh, dst, flags)
		if err != nil {
			return err
		}
		if cfg.Review != nil && sh.Tag == cfg.Review.Share {
			s.reviewOwned = owned
		}
	}
	for _, sd := range byDepth(cfg.Shadows, func(sd guestproto.Shadow) string { return sd.GuestPath }) {
		src := filepath.Join(tmp, "shadow", strconv.Itoa(sd.Index))
		if err := s.makeShadowData(src, sd.File); err != nil {
			return err
		}
		dst := s.rootPath(sd.GuestPath)
		mountPoint := s.mountPoint
		if sd.File {
			mountPoint = s.mountPointFile
		}
		if err := mountPoint(sd.GuestPath); err != nil {
			return err
		}
		if err := s.bind(src, dst, false); err != nil {
			return err
		}
	}
	if needRW {
		if err := s.sys.unmount(tmp, 0); err != nil {
			return fmt.Errorf("unmount the read-write disk from %s: %w", tmp, err)
		}
	}
	return nil
}

// mountShare mounts the share sh on dst. With Share.AgentOwner, all files of
// the share belong to the agent user, or to the image user of an sbx@1 kit
// (setImageUser). A guest kernel without the options uid= and gid= (a
// kernel of the user, see microvm.kernel_path) refuses them. Stage 0 then
// mounts the share without them. owned tells that the options apply.
func (s *vmBoot) mountShare(sh guestproto.Share, dst string, flags uintptr) (owned bool, err error) {
	if sh.AgentOwner {
		err := s.mnt(sh.Tag, dst, "virtiofs", flags, fmt.Sprintf("uid=%d,gid=%d", s.uid, s.gid))
		if !errors.Is(err, unix.EINVAL) {
			return err == nil, err
		}
		s.log.printf("stage 0: the guest kernel cannot set the owner of the share %s; files can show a wrong owner", sh.Path)
	}
	return false, s.mnt(sh.Tag, dst, "virtiofs", flags, "")
}

// dataMount is one mount of mountData: a share, or the review overlay.
type dataMount struct {
	path string
	// share is the share. It is not set for the review overlay.
	share guestproto.Share
	// review tells that the mount is the review overlay at path.
	review bool
}

// dataMounts returns the shares and the review overlay in the sequence of
// their mounts. The review share comes first, because the review overlay
// needs it. The others follow in the sequence of their path depth, so that
// a folder is mounted before the folders in it.
func (s *vmBoot) dataMounts() []dataMount {
	rc := s.cfg.Review
	var first, rest []dataMount
	for _, sh := range s.cfg.Shares {
		m := dataMount{path: sh.Path, share: sh}
		if rc != nil && sh.Tag == rc.Share {
			first = append(first, m)
			continue
		}
		rest = append(rest, m)
	}
	if rc != nil {
		rest = append(rest, dataMount{path: rc.Path, review: true})
	}
	return append(first, byDepth(rest, func(m dataMount) string { return m.path })...)
}

// mountReview mounts the review overlay at BootReview.Path. The lower layer
// is the review share at guestproto.ReviewLowerDir. The upper and the work
// folder are review/upper and review/work on the read-write disk, which is
// now mounted at rw. See the comment at the top of this file.
func (s *vmBoot) mountReview(rw string) error {
	rc := s.cfg.Review
	lower, err := unix.Open(s.rootPath(guestproto.ReviewLowerDir), unix.O_PATH|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return fmt.Errorf("open the lower layer of the review overlay: %w", err)
	}
	defer unix.Close(lower)
	upper, work, err := s.makeReviewDirs(rw, lower)
	if err != nil {
		return err
	}
	if len(s.prune) > 0 {
		n, err := overlay.Prune(upper, lower, s.prune, false)
		if err != nil {
			s.log.printf("stage 0: prune the review overlay: %v; %d of %d entries were removed", err, n, len(s.prune))
		} else {
			s.log.printf("stage 0: pruned %d of %d entries of the review overlay", n, len(s.prune))
		}
	}
	// ReviewDir is new at each boot, so there is no old list to remove.
	if err := overlay.WriteBootList(context.Background(), upper, s.rootPath(guestproto.ReviewDir), guestproto.ReviewBootName, false); err != nil {
		s.log.printf("stage 0: write the list of the review overlay: %v", err)
	}
	if err := s.mountPoint(rc.Path); err != nil {
		return err
	}
	opts := overlay.MountOptions(lower, upper, work, false)
	if err := s.mnt("overlay", s.rootPath(rc.Path), "overlay", unix.MS_NOSUID|unix.MS_NODEV, opts); err != nil {
		return err
	}
	view := s.rootPath(guestproto.ReviewUpperDir)
	if err := mkdirNew(view, 0o700); err != nil {
		return err
	}
	return s.bind(upper, view, true)
}

// makeReviewDirs makes review/, review/upper and review/work on the
// read-write disk at rw when they do not exist, and returns the upper and
// the work folder. A new upper folder gets the owner and the mode of the
// root folder of the lower layer, because the root folder of the overlay
// shows them. An entry there that is not a folder, for example a symbolic
// link, is an error.
//
// A sandbox of an earlier version can have an upper folder that belongs to
// root, because the files of a vz share belonged to root there. The agent
// user could then not write to the root folder of the workspace. The upper
// folder gets the owner of the lower layer when Share.AgentOwner applies.
func (s *vmBoot) makeReviewDirs(rw string, lower int) (string, string, error) {
	dir := filepath.Join(rw, "review")
	upper, work := filepath.Join(dir, "upper"), filepath.Join(dir, "work")
	if err := rwDiskDir(dir, 0o700); err != nil {
		return "", "", err
	}
	fi, err := os.Lstat(upper)
	if errors.Is(err, fs.ErrNotExist) {
		var st unix.Stat_t
		if err := unix.Fstat(lower, &st); err != nil {
			return "", "", fmt.Errorf("stat the lower layer of the review overlay: %w", err)
		}
		mode := st.Mode & 0o7777
		if err := unix.Mkdir(upper, mode); err != nil {
			return "", "", &fs.PathError{Op: "mkdir", Path: upper, Err: err}
		}
		if err := s.sys.chown(upper, int(st.Uid), int(st.Gid)); err != nil {
			return "", "", err
		}
		if err := unix.Chmod(upper, mode); err != nil {
			return "", "", &fs.PathError{Op: "chmod", Path: upper, Err: err}
		}
	}
	if err := rwDiskDir(upper, 0o755); err != nil {
		return "", "", err
	}
	if fi != nil && s.reviewOwned && s.sys.ownedByRoot(fi) {
		if err := s.sys.chown(upper, s.uid, s.gid); err != nil {
			return "", "", err
		}
	}
	if err := rwDiskDir(work, 0o700); err != nil {
		return "", "", err
	}
	return upper, work, nil
}

// rwDiskDir makes the folder p with mode perm when it does not exist. An
// entry p that is not a folder, for example a symbolic link, is an error.
func rwDiskDir(p string, perm fs.FileMode) error {
	if err := mkdirNew(p, perm); err != nil {
		return err
	}
	fi, err := os.Lstat(p)
	if err != nil {
		return err
	}
	if !fi.IsDir() {
		return fmt.Errorf("%s on the read-write disk is not a folder", p)
	}
	return nil
}

// mountPoint makes the folder of a share or a shadow folder at the guest
// path p. When p is in a share, the folders under the share come from the
// workspace, and the workspace is untrusted. A symbolic link there could
// move the mount to another guest path, so mountPoint refuses a link and a
// file there. The gVisor backend also refuses a link out of the workspace.
// The merged view of the review overlay is the workspace too, so it counts
// as a share. The folders that are not in a share come from the template.
func (s *vmBoot) mountPoint(p string) error {
	share := s.shareOf(p)
	if share == "" {
		return os.MkdirAll(s.rootPath(p), 0o755)
	}
	// A new folder in the merged view goes into the upper layer. It gets
	// the owner of its parent folder, so that the agent user can still
	// write next to the mount point, as in the host workspace.
	inReview := s.cfg.Review != nil && share == s.cfg.Review.Path
	dir := s.rootPath(share)
	for _, name := range strings.Split(strings.TrimPrefix(p, share+"/"), "/") {
		parent := dir
		dir = filepath.Join(dir, name)
		fi, err := os.Lstat(dir)
		switch {
		case errors.Is(err, fs.ErrNotExist):
			if err := os.Mkdir(dir, 0o755); err != nil {
				return err
			}
			if inReview {
				if err := s.chownLike(dir, parent); err != nil {
					return err
				}
			}
		case err != nil:
			return err
		case !fi.IsDir():
			return fmt.Errorf("the mount point %s: %s is a symbolic link or a file in the share %s", p, dir, share)
		}
	}
	return nil
}

// mountPointFile makes the empty file of a shadow file at the guest path p,
// when it does not exist. The rules are those of mountPoint.
func (s *vmBoot) mountPointFile(p string) error {
	parent := filepath.Dir(p)
	if share := s.shareOf(p); share != parent {
		if err := s.mountPoint(parent); err != nil {
			return err
		}
	}
	target := s.rootPath(p)
	fi, err := os.Lstat(target)
	if err == nil {
		if fi.IsDir() || fi.Mode()&fs.ModeSymlink != 0 {
			return fmt.Errorf("the mount point %s is a symbolic link or a folder, not a file", p)
		}
		return nil
	}
	if !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	f, err := os.OpenFile(target, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	if s.cfg.Review != nil && s.shareOf(p) == s.cfg.Review.Path {
		return s.chownLike(target, s.rootPath(parent))
	}
	return nil
}

// makeShadowData makes the folder or the empty file with the data of a
// shadow at src on the read-write disk, when it does not exist. The agent
// user owns it.
func (s *vmBoot) makeShadowData(src string, file bool) error {
	if err := os.MkdirAll(filepath.Dir(src), 0o755); err != nil {
		return err
	}
	fi, err := os.Lstat(src)
	if err == nil {
		if fi.IsDir() == file {
			return fmt.Errorf("%s on the read-write disk has the wrong type for its shadow", src)
		}
		return nil
	}
	if !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	if file {
		err = os.WriteFile(src, nil, 0o644)
	} else {
		err = os.Mkdir(src, 0o755)
	}
	if err != nil {
		return err
	}
	return s.sys.chown(src, s.uid, s.gid)
}

// shareOf returns the path of the share that the guest path p is in, or "".
// The merged view of the review overlay counts as a share.
func (s *vmBoot) shareOf(p string) string {
	share := ""
	within := func(base string) {
		if strings.HasPrefix(p, base+"/") && len(base) > len(share) {
			share = base
		}
	}
	for _, sh := range s.cfg.Shares {
		within(sh.Path)
	}
	if s.cfg.Review != nil {
		within(s.cfg.Review.Path)
	}
	return share
}

// chownLike gives the folder or the file p the owner of the folder ref.
func (s *vmBoot) chownLike(p, ref string) error {
	fi, err := os.Lstat(ref)
	if err != nil {
		return err
	}
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok {
		return nil
	}
	return s.sys.chown(p, int(st.Uid), int(st.Gid))
}

// mkdirNew makes a folder with mode perm when it does not exist.
func mkdirNew(p string, perm fs.FileMode) error {
	if err := os.Mkdir(p, perm); err != nil && !errors.Is(err, fs.ErrExist) {
		return err
	}
	return nil
}

// byDepth returns the items sorted by the depth of their path, shallow
// first. Items of the same depth keep their sequence. A folder is thus
// mounted before the folders in it.
func byDepth[T any](items []T, path func(T) string) []T {
	out := slices.Clone(items)
	slices.SortStableFunc(out, func(a, b T) int {
		return strings.Count(path(a), "/") - strings.Count(path(b), "/")
	})
	return out
}

// mountGuestDir mounts the tmpfs on /.sandpit with the files of the boot
// share, makes it read-only, and binds resolv.conf and hosts on /etc.
func (s *vmBoot) mountGuestDir() error {
	dir := s.rootPath(guestproto.GuestDir)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	const flags = unix.MS_NOSUID | unix.MS_NODEV | unix.MS_NOEXEC
	if err := s.mnt("tmpfs", dir, "tmpfs", flags, "mode=0755"); err != nil {
		return err
	}
	files := []struct {
		name string
		data []byte
	}{
		{bootConfigFile, s.files.config},
		{bootCAFile, s.files.ca},
		{bootResolvFile, s.files.resolv},
		{bootHostsFile, s.files.hosts},
	}
	for _, f := range files {
		if f.data == nil {
			continue
		}
		p := filepath.Join(dir, f.name)
		if err := os.WriteFile(p, f.data, 0o644); err != nil {
			return err
		}
		if err := os.Chmod(p, 0o644); err != nil {
			return err
		}
	}
	if err := s.sys.mount("", dir, "", unix.MS_REMOUNT|unix.MS_RDONLY|flags, ""); err != nil {
		return fmt.Errorf("make %s read-only: %w", guestproto.GuestDir, err)
	}
	for _, f := range []struct {
		data     []byte
		name, at string
	}{
		{s.files.resolv, bootResolvFile, "/etc/resolv.conf"},
		{s.files.hosts, bootHostsFile, "/etc/hosts"},
	} {
		if f.data == nil {
			continue
		}
		dst := s.rootPath(f.at)
		if err := fileMountPoint(dst); err != nil {
			return fmt.Errorf("make the mount point %s: %w", f.at, err)
		}
		if err := s.bind(filepath.Join(dir, f.name), dst, true); err != nil {
			return err
		}
	}
	return nil
}

// fileMountPoint makes sure that p is a regular file, so that a file can
// be bound on it. It replaces a symbolic link or another special file
// with an empty file. A link such as /etc/resolv.conf of systemd-resolved
// points into /run, which is empty now.
func fileMountPoint(p string) error {
	fi, err := os.Lstat(p)
	switch {
	case err == nil && fi.Mode().IsRegular():
		return nil
	case err == nil:
		if err := os.Remove(p); err != nil {
			return err
		}
	case !errors.Is(err, fs.ErrNotExist):
		return err
	}
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		return err
	}
	f, err := os.OpenFile(p, os.O_CREATE|os.O_EXCL|os.O_WRONLY|unix.O_NOFOLLOW, 0o644)
	if err != nil {
		return err
	}
	return f.Close()
}

// pivotRoot makes newRoot the root folder with pivot_root, and removes the
// old root and all the mounts in it from the mount tree. It uses the
// pivot_root(".", ".") method, so that the new root needs no folder for
// the old root.
func pivotRoot(newRoot string) error {
	oldFD, err := unix.Open("/", unix.O_DIRECTORY|unix.O_RDONLY|unix.O_CLOEXEC, 0)
	if err != nil {
		return os.NewSyscallError("open /", err)
	}
	defer unix.Close(oldFD)
	newFD, err := unix.Open(newRoot, unix.O_DIRECTORY|unix.O_RDONLY|unix.O_CLOEXEC, 0)
	if err != nil {
		return os.NewSyscallError("open "+newRoot, err)
	}
	defer unix.Close(newFD)
	if err := unix.Fchdir(newFD); err != nil {
		return os.NewSyscallError("fchdir", err)
	}
	if err := unix.PivotRoot(".", "."); err != nil {
		return os.NewSyscallError("pivot_root", err)
	}
	// The old root is now on top of the new root. Remove it.
	if err := unix.Fchdir(oldFD); err != nil {
		return os.NewSyscallError("fchdir", err)
	}
	if err := unix.Mount("", ".", "", unix.MS_SLAVE|unix.MS_REC, ""); err != nil {
		return os.NewSyscallError("mount", err)
	}
	if err := unix.Unmount(".", unix.MNT_DETACH); err != nil {
		return os.NewSyscallError("umount", err)
	}
	return unix.Chdir("/")
}

// isMountPoint tells if p is a mount point: its device is not the device
// of its parent folder.
func isMountPoint(p string) bool {
	var st, parent unix.Stat_t
	if unix.Lstat(p, &st) != nil || unix.Lstat(filepath.Join(p, ".."), &parent) != nil {
		return false
	}
	return st.Dev != parent.Dev
}

// runProgram runs a program with an empty environment and returns the
// first 64 KiB of its output. Stage 0 runs before the reaper of the agent
// starts, so os/exec can wait for the process.
func runProgram(timeout time.Duration, prog string, args ...string) ([]byte, error) {
	cmd := exec.Command(prog, args...)
	cmd.Env = []string{}
	cmd.Dir = "/"
	out := &capWriter{max: 64 << 10}
	cmd.Stdout, cmd.Stderr = out, out
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	select {
	case err := <-done:
		return out.buf.Bytes(), err
	case <-time.After(timeout):
		_ = cmd.Process.Kill()
		<-done
		return out.buf.Bytes(), fmt.Errorf("%s did not end in %v", filepath.Base(prog), timeout)
	}
}

// capWriter keeps the first max bytes that it gets.
type capWriter struct {
	buf bytes.Buffer
	max int
}

func (w *capWriter) Write(p []byte) (int, error) {
	if room := w.max - w.buf.Len(); room > 0 {
		w.buf.Write(p[:min(len(p), room)])
	}
	return len(p), nil
}
