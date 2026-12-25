//go:build unix || windows

// Package microvm is the microVM backend: each sandbox is one virtual
// machine with its own guest kernel. On Linux, the virtual machine monitor
// (VMM) is libkrun on KVM (the backend libkrun). On macOS, it is
// Virtualization.framework (the backend vz): the helper is "sandpit-vmm vz
// --config vmm.json" with a Seatbelt profile, and it boots the guest
// kernel of the release (LibDir/Image). On Windows, it is OpenVMM on the
// Windows Hypervisor Platform (the backend openvmm): the helper is
// "sandpit-vmm openvmm --config vmm.json" in a job object with a
// restricted token, and it starts openvmm.exe (see package vmm/openvmm and
// proc_windows.go). The rest of the driver is the same on all systems.
//
// Each sandbox has one jailed helper process. On Linux, it is "sandpit-vmm
// krun --config vmm.json" in an empty network namespace. The helper holds
// the VMM, the user-space network stack and helper.sock. The network card
// of the guest is attached to that network stack, so all guest traffic goes
// to the gateway of the daemon. The TSI network of libkrun is always off.
//
// A sandbox has two or three disks:
//
//   - The base disk of the template (Image.BaseDisk). It is read-only, and
//     all sandboxes of the template share it. The template store makes it
//     with a builder VM of this driver (BuildDisk).
//   - The layers disk of the template (Image.LayersDisk), when the base
//     disk has only the lower layers of the template. It is also read-only
//     and shared, and it has the changes of the other layers. A builder VM
//     makes it too (BuildLayersDisk).
//   - disk.img in the data folder of the sandbox. It is read-write.
//     Prepare makes it as a sparse, all-zero file of Resources.DiskBytes.
//     The guest makes the ext4 file system on the first boot. The size of
//     this device is the disk limit: when the disk is full, the guest gets
//     ENOSPC and the sandbox continues to run.
//
// The guest-files folder of the sandbox is the boot share. The guest sees
// it read-only as its root file system at boot. The driver writes these
// items into it: vm.json (guestproto.BootConfig), config.json, ca.pem,
// resolv.conf, hosts, bin/mke2fs and the empty folders dev, proc, sys and
// mnt. Each mount of the Spec becomes a virtio-fs share. The shadow
// folders are on the read-write disk.
//
// In review mode, Mounts[0] has Review set. Its share is read-only on the
// host side too, so the guest cannot write to the host workspace. The guest
// mounts the share at guestproto.ReviewLowerDir, and stage 0 of
// sandpit-init mounts an overlay at the destination of the mount: the share
// is the lower layer, and review/upper on the read-write disk is the upper
// layer (guestproto.BootReview). The driver writes the prune list
// (Spec.ReviewPrune) into the boot share as guestproto.ReviewPruneName, and
// sets Config.Review for the guest agent. The upper layer is in the disk
// image, so the driver cannot read it when the sandbox is stopped: it does
// not implement backend.ReviewReader.
//
// The guest agent listens on vsock port guestproto.VsockPort. Each
// connection to the agent socket in the runtime folder goes to that port.
// On Linux, libkrun makes this socket; on macOS, the vz helper makes it.
// Docker Engine in the guest is a full dockerd with its own netfilter
// rules, so the driver gives no Docker flags.
package microvm

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"net"
	"net/netip"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/hashicorp/yamux"

	"github.com/itbm-labs/sandpit/internal/backend"
	"github.com/itbm-labs/sandpit/internal/backend/helperproc"
	"github.com/itbm-labs/sandpit/internal/config"
	"github.com/itbm-labs/sandpit/internal/gateway/netconf"
	"github.com/itbm-labs/sandpit/internal/guestproto"
	"github.com/itbm-labs/sandpit/internal/helperproto"
	"github.com/itbm-labs/sandpit/internal/paths"
	"github.com/itbm-labs/sandpit/internal/realpath"
	"github.com/itbm-labs/sandpit/internal/templates"
	"github.com/itbm-labs/sandpit/internal/userns"
	"github.com/itbm-labs/sandpit/internal/vmm/vmmconf"
	"github.com/itbm-labs/sandpit/internal/vmm/vmspec"
)

// Name is the backend name of the libkrun driver.
const Name = "libkrun"

// NameVZ is the backend name of the driver on macOS, where the VMM is
// Virtualization.framework.
const NameVZ = "vz"

// NameOpenVMM is the backend name of the driver on Windows, where the VMM
// is OpenVMM.
const NameOpenVMM = "openvmm"

// Options configure the driver.
type Options struct {
	Paths paths.Paths
	// Settings returns the current settings. The driver reads
	// microvm.libkrun_path and microvm.kernel_path, and on Windows also
	// microvm.openvmm_path and microvm.windows_appcontainer.
	Settings func() config.Settings
	// VMMPath is the sandpit-vmm binary. Empty means the binary next to the
	// running executable, then PATH, then /usr/lib/sandpit/sandpit-vmm. On
	// Windows, the name is sandpit-vmm.exe, and the last place is LibDir.
	VMMPath string
	// InitPath is the static sandpit-init binary for the guest. Empty means
	// the same search as VMMPath. On Windows, the last place is
	// <LibDir>\guest\<arch>.
	InitPath string
	// LibDir is the folder of the VMM libraries and of the guest tools of
	// the release. Empty means /usr/lib/sandpit.
	LibDir string
	// Mke2fsPath is the static mke2fs for the guest. Empty means
	// <LibDir>/guest/<arch>/mke2fs, where <arch> is the Go name of the host
	// architecture, for example amd64.
	Mke2fsPath string
	// Logger gets the warnings of the driver. Nil means no log.
	Logger *slog.Logger
}

// New returns the microVM driver. The driver also implements
// backend.DiskImager, backend.DiskStacker, backend.DeviceDiskLimit,
// backend.DiskGrower, backend.ChangeExporter, templates.DiskBuilder and
// templates.LayersDiskBuilder.
func New(opts Options) (backend.Driver, error) { return newDriver(opts) }

var (
	_ backend.Driver              = (*driver)(nil)
	_ backend.DiskImager          = (*driver)(nil)
	_ backend.DiskStacker         = (*driver)(nil)
	_ backend.DeviceDiskLimit     = (*driver)(nil)
	_ backend.DiskGrower          = (*driver)(nil)
	_ templates.DiskBuilder       = (*driver)(nil)
	_ templates.LayersDiskBuilder = (*driver)(nil)
)

// Timeouts of the driver. Variables, so that tests can change them.
var (
	startTimeout      = 60 * time.Second
	readyPollInterval = 100 * time.Millisecond
	powerOffTimeout   = 10 * time.Second
	killTimeout       = 10 * time.Second
	unlockTimeout     = 10 * time.Second
	logTailBytes      = 4 << 10
)

// helperEnv is the environment of sandpit-vmm. The helper must have no
// secrets, so it gets nothing from the environment of the daemon. A
// variable, so that tests can add to it.
var helperEnv = []string{"PATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin"}

const (
	// libDir holds the binaries and libraries of a package install.
	libDir = "/usr/lib/sandpit"
	// diskFile is the read-write disk in the data folder of a sandbox.
	diskFile = "disk.img"
	// guestMAC is the link address of the guest network card.
	guestMAC = "5a:94:ef:e4:0c:de"
	// dockerDir is the guest folder of the dockerd data. Stage 0 puts it
	// on the read-write disk.
	dockerDir = "/var/lib/docker"
	// shareTagPrefix and the index of the mount give the virtio-fs tag of
	// a share, for example "m0".
	shareTagPrefix = "m"
	// diskAlign is the unit of the size of a read-write disk.
	diskAlign int64 = 1 << 20
	// minDiskBytes is the smallest read-write disk.
	minDiskBytes int64 = 64 << 20
	// maxMke2fsBytes limits the mke2fs program that the driver copies.
	maxMke2fsBytes int64 = 64 << 20
	// maxGuestText limits a text of the guest in an error message.
	maxGuestText = 512
	// maxLogLine limits one line of a log tail in an error message.
	maxLogLine = 1024
)

// systemPaths are the guest paths that a share or a shadow folder must not
// cover and must not be in. Stage 0 or the guest agent mounts their own
// file systems there, or makes their own folders. It is the list of
// guestproto.ParseBootConfig, with the SSH agent, BROWSER, review and kit
// folders.
var systemPaths = []string{"/proc", "/sys", "/dev", guestproto.GuestDir, "/run/sandpit", guestproto.SSHAgentSocketDir, guestproto.BrowserSocketDir, guestproto.ReviewDir, guestproto.KitDir, "/etc/resolv.conf", "/etc/hosts"}

// errWrongHelper tells that the helper socket belongs to another helper:
// another sandbox, or another kind of helper. Start does not wait for it.
var errWrongHelper = errors.New("wrong helper")

// errUnsafeRun tells that another user can change the runtime folder of a
// helper (helperproc.Helper.RuntimeDir), so Stop does not use its sockets.
var errUnsafeRun = errors.New("another user can change the runtime folder of the helper")

type driver struct {
	opts     Options
	settings func() config.Settings
	log      *slog.Logger

	mu       sync.Mutex
	locks    map[string]*sync.Mutex
	children map[string]*child
	// builds are the IDs of the builder VMs that run now.
	builds map[string]bool
}

// child is a helper that this driver started. The driver reaps it.
type child struct {
	pid  int
	done chan struct{}
	// err is the result of the wait. It is set before done closes.
	err error
}

// stopped returns the reason of the exit of c, for an error message.
func (c *child) stopped() error {
	if c.err != nil {
		return fmt.Errorf("the helper stopped: %w", c.err)
	}
	return errors.New("the helper stopped")
}

// kill kills the helper c and all processes of its session, and waits up
// to killTimeout for its end. It tells if the helper ended. It sends no
// signal when the driver already reaped the helper: its PID can then
// belong to another process.
func (c *child) kill() bool {
	select {
	case <-c.done:
		return true
	default:
	}
	killHelper(c.pid)
	select {
	case <-c.done:
		return true
	case <-time.After(killTimeout):
		return false
	}
}

// helperProc is a helper process that startHelperProcess started.
type helperProc struct {
	pid int
	// wait waits for the end of the process and frees its resources.
	wait func() error
}

// helperJail are the settings of the jail of one helper that are not in
// vmm.json. Only Windows uses them (see proc_windows.go): the memory of
// the guest gives the memory limit of the job object, and appContainer is
// the AppContainer profile of the sandbox, or empty for none.
type helperJail struct {
	memoryMiB    int
	appContainer string
}

func newDriver(opts Options) (*driver, error) {
	if opts.Paths.DataDir == "" || opts.Paths.RuntimeDir == "" {
		return nil, errors.New("microvm: the data and runtime folders are not set")
	}
	d := &driver{opts: opts, locks: map[string]*sync.Mutex{}, children: map[string]*child{}, builds: map[string]bool{}}
	d.settings = opts.Settings
	if d.settings == nil {
		d.settings = config.Defaults
	}
	d.log = opts.Logger
	if d.log == nil {
		d.log = slog.New(slog.DiscardHandler)
	}
	return d, nil
}

func (d *driver) Name() string { return backendName }

// UsesBaseDisk implements backend.DiskImager.
func (d *driver) UsesBaseDisk() bool { return true }

// StacksDisks implements backend.DiskStacker.
func (d *driver) StacksDisks(mounts int) bool { return stacksDisks(helperKind, runtime.GOARCH, mounts) }

const (
	// krunX86Devices is the number of virtio devices of a libkrun VM on
	// x86-64: libkrun gives each one an interrupt from 5 to 15.
	krunX86Devices = 11
	// krunFixedDevices are the devices of each sandbox with a layers disk:
	// the boot share, the vsock, the random numbers, the balloon, the
	// console, the network card and three disks.
	krunFixedDevices = 9
)

// stacksDisks tells if a VM of the helper kind on arch has a device for the
// layers disk when it has mounts shares.
func stacksDisks(kind, arch string, mounts int) bool {
	return kind != vmmconf.KindLibkrun || arch != "amd64" || krunFixedDevices+mounts <= krunX86Devices
}

// DeviceDiskLimit implements backend.DeviceDiskLimit: the disk limit is
// the size of disk.img.
func (d *driver) DeviceDiskLimit() bool { return true }

// GrowsDisk implements backend.DiskGrower: Prepare makes disk.img larger,
// and stage 0 of the guest makes the file system larger.
func (d *driver) GrowsDisk() bool { return true }

// lock lets only one Start, Stop or Remove of a sandbox run at a time.
func (d *driver) lock(id string) func() {
	d.mu.Lock()
	l, ok := d.locks[id]
	if !ok {
		l = &sync.Mutex{}
		d.locks[id] = l
	}
	d.mu.Unlock()
	l.Lock()
	return l.Unlock
}

func (d *driver) dirs(id string) (data, run string, err error) {
	if !vmmconf.ValidID(id) {
		return "", "", fmt.Errorf("bad sandbox ID %q", cleanText(id, 64))
	}
	return d.opts.Paths.SandboxDataDir(id), d.opts.Paths.SandboxRuntimeDir(id), nil
}

// checkSpec checks the parts of spec that the driver uses, and returns the
// data and runtime folders. The guest paths follow the rules of
// guestproto.ParseBootConfig, so that the guest does not refuse the boot
// configuration.
func (d *driver) checkSpec(spec *backend.Spec) (data, run string, err error) {
	if spec == nil {
		return "", "", errors.New("no sandbox spec")
	}
	data, run, err = d.dirs(spec.ID)
	if err != nil {
		return "", "", err
	}
	if spec.DataDir != "" && filepath.Clean(spec.DataDir) != data {
		return "", "", fmt.Errorf("the data folder must be %s, not %s", data, spec.DataDir)
	}
	if spec.RuntimeDir != "" && filepath.Clean(spec.RuntimeDir) != run {
		return "", "", fmt.Errorf("the runtime folder must be %s, not %s", run, spec.RuntimeDir)
	}
	if !validName(spec.Name) {
		return "", "", fmt.Errorf("bad sandbox name %q", cleanText(spec.Name, 64))
	}
	if len(spec.Mounts) > vmspec.MaxShares {
		return "", "", fmt.Errorf("the sandbox has %d mounts; a microVM has at most %d", len(spec.Mounts), vmspec.MaxShares)
	}
	if len(spec.Shadows) > guestproto.MaxBootShadows {
		return "", "", fmt.Errorf("the sandbox has %d shadow folders; a microVM has at most %d", len(spec.Shadows), guestproto.MaxBootShadows)
	}
	seen := map[string]string{}
	for i, m := range spec.Mounts {
		what := fmt.Sprintf("mount %d (%s to %s)", i, m.Source, m.Destination)
		if !filepath.IsAbs(m.Source) || !guestAbsClean(m.Destination) || m.Destination == "/" {
			return "", "", fmt.Errorf("%s needs absolute paths, and the destination cannot be /", what)
		}
		if helperKind == vmmconf.KindOpenVMM && strings.ContainsRune(m.Source, ',') {
			// OpenVMM splits the value of --virtio-fs at each comma.
			return "", "", fmt.Errorf("%s: the %s backend cannot share a folder with a comma in its path", what, backendName)
		}
		if err := checkGuestPath(m.Destination); err != nil {
			return "", "", fmt.Errorf("%s: %w", what, err)
		}
		if spec.Docker && within(dockerDir, m.Destination) {
			return "", "", fmt.Errorf("%s would hide the Docker folder %s of the sandbox", what, dockerDir)
		}
		if other, ok := seen[m.Destination]; ok {
			return "", "", fmt.Errorf("%s has the same guest path as %s", what, other)
		}
		seen[m.Destination] = what
		if m.Review {
			// The guest needs the lower layer of the review overlay as
			// a read-only share, and has one review overlay at most.
			if i != 0 {
				return "", "", fmt.Errorf("%s: only the first mount can be the lower layer of the review overlay", what)
			}
			if !m.ReadOnly {
				return "", "", fmt.Errorf("%s is the lower layer of the review overlay, so it must be read-only", what)
			}
		}
	}
	if len(spec.ReviewPrune) > 0 {
		if _, ok := reviewMount(spec); !ok {
			return "", "", errors.New("the sandbox has a prune list but no review overlay")
		}
	}
	folders := map[int]bool{}
	for i, s := range spec.Shadows {
		what := fmt.Sprintf("shadow folder %d (%s)", i, s.GuestPath)
		if s.Index < 0 || s.Index >= guestproto.MaxBootShadows || folders[s.Index] {
			return "", "", fmt.Errorf("%s: bad folder number %d", what, s.Index)
		}
		folders[s.Index] = true
		if !guestAbsClean(s.GuestPath) || s.GuestPath == "/" {
			return "", "", fmt.Errorf("%s: bad guest path", what)
		}
		if err := checkGuestPath(s.GuestPath); err != nil {
			return "", "", fmt.Errorf("%s: %w", what, err)
		}
		if spec.Docker && within(dockerDir, s.GuestPath) {
			return "", "", fmt.Errorf("%s would hide the Docker folder %s of the sandbox", what, dockerDir)
		}
		if other, ok := seen[s.GuestPath]; ok {
			return "", "", fmt.Errorf("%s has the same guest path as %s", what, other)
		}
		seen[s.GuestPath] = what
	}
	return data, run, nil
}

// checkGuestPath refuses a guest path at, in or over a system path.
func checkGuestPath(p string) error {
	for _, sp := range systemPaths {
		if within(p, sp) || within(sp, p) {
			return fmt.Errorf("the guest path covers the system path %s", sp)
		}
	}
	return nil
}

// within tells if p is base or a path in base. Both are clean and absolute.
func within(p, base string) bool {
	return p == base || strings.HasPrefix(p, base+"/")
}

// isAbsClean tells if the host path p is absolute and clean.
func isAbsClean(p string) bool { return filepath.IsAbs(p) && filepath.Clean(p) == p }

// guestAbsClean tells if the guest path p is an absolute and clean slash
// path. The guest is Linux on each host, so the rules of package path
// apply, also on Windows.
func guestAbsClean(p string) bool { return path.IsAbs(p) && path.Clean(p) == p }

// validName accepts the sandbox names of the manager: 1 to 63 letters,
// digits, hyphens and periods. The name becomes the guest host name.
func validName(n string) bool {
	if n == "" || len(n) > 63 {
		return false
	}
	for _, c := range n {
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '-' || c == '.') {
			return false
		}
	}
	return true
}

// Prepare makes the data folder of a new sandbox, the guest-files folder
// and the sparse read-write disk. It makes a disk that is smaller than the
// disk limit larger, and never changes the data of a disk.
func (d *driver) Prepare(ctx context.Context, spec *backend.Spec) error {
	data, _, err := d.checkSpec(spec)
	if err != nil {
		return err
	}
	return prepareData(data, spec)
}

// prepareData makes the data folder, the guest-files folder and disk.img.
func prepareData(data string, spec *backend.Spec) error {
	if err := os.MkdirAll(data, 0o700); err != nil {
		return err
	}
	if err := os.Chmod(data, 0o700); err != nil {
		return err
	}
	if err := ensureDir(filepath.Join(data, vmmconf.GuestFilesDir), 0o755); err != nil {
		return err
	}
	return makeDisk(filepath.Join(data, diskFile), diskBytes(spec.Resources.DiskBytes))
}

// ensureDir makes the folder p when it does not exist. An entry p that is
// not a real folder, for example a symbolic link, is an error.
func ensureDir(p string, perm os.FileMode) error {
	if err := os.Mkdir(p, perm); err != nil && !errors.Is(err, fs.ErrExist) {
		return err
	}
	fi, err := os.Lstat(p)
	if err != nil {
		return err
	}
	if !fi.IsDir() {
		return fmt.Errorf("%s is not a folder", p)
	}
	return nil
}

// cpus returns the number of virtual CPUs for the limit n.
func cpus(n int) int {
	if n <= 0 {
		n = config.Defaults().Resources.CPUs
	}
	return min(max(n, 1), vmspec.MaxCPUs)
}

// memoryMiB returns the guest memory in MiB for the limit n in bytes.
func memoryMiB(n int64) int {
	if n <= 0 {
		n = int64(config.Defaults().Resources.Memory)
	}
	return int(min(max(n>>20, vmspec.MinMemoryMiB), vmspec.MaxMemoryMiB))
}

// diskBytes returns the size of the read-write disk for the limit n in
// bytes: n rounded down to a full MiB, and at least minDiskBytes. The
// default limit applies when n is 0.
func diskBytes(n int64) int64 {
	if n <= 0 {
		n = int64(config.Defaults().Resources.Disk)
	}
	return max(n/diskAlign*diskAlign, minDiskBytes)
}

// shareTag returns the virtio-fs tag of mount i.
func shareTag(i int) string { return shareTagPrefix + strconv.Itoa(i) }

// reviewMount returns the mount of spec that is the lower layer of the
// review overlay. checkSpec makes sure that only Mounts[0] can be one.
func reviewMount(spec *backend.Spec) (backend.Mount, bool) {
	for _, m := range spec.Mounts {
		if m.Review {
			return m, true
		}
	}
	return backend.Mount{}, false
}

// bootConfig returns the boot configuration of the sandbox of spec for the
// helper of this system (see bootConfigFor).
func bootConfig(spec *backend.Spec) *guestproto.BootConfig { return bootConfigFor(spec, helperKind) }

// bootConfigFor returns the boot configuration of the sandbox of spec for
// a helper of the kind kind. Each mount is a share with the tag of its
// index, and each shadow folder is shadow/<index> on the read-write disk.
// The share of a review mount is read-only at guestproto.ReviewLowerDir,
// and BootConfig.Review puts the overlay at the destination of the mount.
// OpenVMM gives the guest no network card, so for vmmconf.KindOpenVMM the
// network goes over vsock (guestproto.NetTransportVsock): sandpit-init
// makes the network card as a TAP device. The virtio-fs server of
// Virtualization.framework reports no useful owner of a file, so for
// vmmconf.KindVZ all files of the shares belong to the agent user.
func bootConfigFor(spec *backend.Spec, kind string) *guestproto.BootConfig {
	b := &guestproto.BootConfig{
		Mode:       guestproto.BootModeSandbox,
		BaseSerial: guestproto.DiskSerialBase,
		RWSerial:   guestproto.DiskSerialRW,
		Shares:     make([]guestproto.Share, 0, len(spec.Mounts)),
		Shadows:    make([]guestproto.Shadow, 0, len(spec.Shadows)),
		Net: guestproto.NetConfig{
			MAC:     guestMAC,
			Address: netip.PrefixFrom(netconf.GuestIP, netconf.GuestPrefixLen).String(),
			Gateway: netconf.GatewayIP.String(),
			MTU:     netconf.MTU,
		},
		Env: slices.Clone(spec.Image.Env),
	}
	if spec.Image.LayersDisk != "" {
		b.LayersSerial = guestproto.DiskSerialLayers
	}
	if kind == vmmconf.KindOpenVMM {
		b.Net.Transport = guestproto.NetTransportVsock
	}
	if spec.Docker {
		b.DockerDir = dockerDir
	}
	for i, m := range spec.Mounts {
		sh := guestproto.Share{
			Tag: shareTag(i), Path: m.Destination, ReadOnly: m.ReadOnly,
			AgentOwner: kind == vmmconf.KindVZ,
		}
		if m.Review {
			sh.Path, sh.ReadOnly = guestproto.ReviewLowerDir, true
			b.Review = &guestproto.BootReview{Share: sh.Tag, Path: m.Destination}
		}
		b.Shares = append(b.Shares, sh)
	}
	for _, s := range spec.Shadows {
		b.Shadows = append(b.Shadows, guestproto.Shadow{Index: s.Index, GuestPath: s.GuestPath})
	}
	return b
}

// guestConfig returns config.json of the sandbox of spec. The guest runs a
// full dockerd with its own netfilter rules on the read-write disk, so the
// driver adds no dockerd arguments, no source NAT rule and no legacy
// iptables programs. The guest agent adds only the flags of the registry
// mirror (Config.RegistryMirror). The review mount gives Config.Review:
// stage 0 mounts the overlay with "trusted.overlay." attributes, so
// UserXattr is false.
func guestConfig(spec *backend.Spec) guestproto.Config {
	g := spec.Guest
	if g.SandboxID == "" {
		g.SandboxID = spec.ID
	}
	if g.Name == "" {
		g.Name = spec.Name
	}
	if g.Hostname == "" {
		g.Hostname = spec.Name
	}
	g.Docker = spec.Docker
	g.DockerArgs = slices.Clone(g.DockerArgs)
	g.DockerSNAT = false
	g.DockerLegacyIPTables = false
	g.Review = nil
	if m, ok := reviewMount(spec); ok {
		g.Review = &guestproto.ReviewConfig{Path: m.Destination, Upper: guestproto.ReviewUpperDir}
	}
	return g
}

// hostsFile returns /etc/hosts of the guest. The registry mirror name
// (netconf.MirrorName) is a name of the gateway.
func hostsFile(name, hostname string) string {
	var b strings.Builder
	b.WriteString("127.0.0.1\tlocalhost\n")
	b.WriteString("::1\tlocalhost ip6-localhost ip6-loopback\n")
	b.WriteString(netconf.GatewayIP.String() + "\t" + netconf.GatewayName + " " + netconf.MirrorName + "\n")
	b.WriteString(netconf.HostServicesIP.String() + "\t" + netconf.HostName + " " + strings.Join(netconf.HostAliases[:], " ") + "\n")
	names := name
	if hostname != "" && hostname != name {
		names = hostname + " " + name
	}
	b.WriteString(netconf.GuestIP.String() + "\t" + names + "\n")
	return b.String()
}

// bootFile is one file of a boot share.
type bootFile struct {
	name string
	data []byte
}

// writeSandboxShare writes the boot share of a sandbox into dir: the boot
// configuration, the guest config, the CA certificate, resolv.conf, hosts
// and mke2fs. In review mode, it also writes the prune list
// (guestproto.ReviewPruneName), an empty JSON array when the spec has no
// items.
func writeSandboxShare(dir string, spec *backend.Spec, boot *guestproto.BootConfig, mke2fs string) error {
	g := guestConfig(spec)
	cfg, err := json.MarshalIndent(g, "", "  ")
	if err != nil {
		return err
	}
	files := []bootFile{
		{vmmconf.GuestConfigFile, append(cfg, '\n')},
		{vmmconf.CACertFile, spec.CACertPEM},
		{vmmconf.ResolvConfFile, []byte("nameserver " + netconf.GatewayIP.String() + "\n")},
		{vmmconf.HostsFile, []byte(hostsFile(spec.Name, g.Hostname))},
	}
	if _, ok := reviewMount(spec); ok {
		prune, err := guestproto.MarshalReviewPrune(spec.ReviewPrune)
		if err != nil {
			return fmt.Errorf("the prune list of the review overlay: %w", err)
		}
		files = append(files, bootFile{guestproto.ReviewPruneName, prune})
	}
	return writeBootShare(dir, boot, mke2fs, files)
}

// writeBootShare writes a boot share into the folder dir: the boot
// configuration, the files, a copy of mke2fs, and the empty folders of
// guestproto.BootShareDirs. It replaces each file in one step. An entry
// that is not of the right type, for example a symbolic link in place of a
// folder, goes first.
func writeBootShare(dir string, boot *guestproto.BootConfig, mke2fs string, files []bootFile) error {
	if err := ensureDir(dir, 0o755); err != nil {
		return err
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer root.Close()
	mke2fsName := strings.TrimPrefix(guestproto.BootMke2fsPath, "/")
	for _, name := range append(guestproto.BootShareDirs(), path.Dir(mke2fsName)) {
		if err := vmmconf.MakeDir(root, name, 0o755); err != nil {
			return err
		}
		if err := root.Chmod(name, 0o755); err != nil {
			return err
		}
	}
	// Stage 0 mounts file systems on these folders, so they are empty.
	for _, name := range guestproto.BootShareDirs() {
		if err := vmmconf.ClearDir(root, name); err != nil {
			return err
		}
	}
	bc, err := json.MarshalIndent(boot, "", "  ")
	if err != nil {
		return err
	}
	files = append([]bootFile{{strings.TrimPrefix(guestproto.BootConfigPath, "/"), append(bc, '\n')}}, files...)
	for _, f := range files {
		if err := vmmconf.WriteFileAtomic(filepath.Join(dir, f.name), f.data, 0o644); err != nil {
			return err
		}
	}
	return copyFileAtomic(mke2fs, filepath.Join(dir, filepath.FromSlash(mke2fsName)), 0o755, maxMke2fsBytes)
}

// makeMountPoints makes the folder of each share and shadow folder that is
// in another share, in the host folder of that share, when it does not
// exist. Otherwise the guest would make it through virtio-fs, with a guest
// owner. The folders of the shares are untrusted, so the driver refuses a
// symbolic link or a file on the path, as stage 0 does. The driver never
// writes to the host folder of a review mount: stage 0 makes those mount
// points in the merged view of the overlay, so in the upper layer.
func makeMountPoints(spec *backend.Spec) error {
	targets := make([]string, 0, len(spec.Mounts)+len(spec.Shadows))
	for _, m := range spec.Mounts {
		targets = append(targets, m.Destination)
	}
	for _, s := range spec.Shadows {
		targets = append(targets, s.GuestPath)
	}
	for _, p := range targets {
		var best *backend.Mount
		for i := range spec.Mounts {
			m := &spec.Mounts[i]
			if strings.HasPrefix(p, m.Destination+"/") && (best == nil || len(m.Destination) > len(best.Destination)) {
				best = m
			}
		}
		if best == nil {
			continue // Not in a share: the folder comes from the template.
		}
		if best.Review {
			continue // In the review overlay: stage 0 makes the folder.
		}
		rel := strings.TrimPrefix(p, best.Destination+"/")
		if err := mkdirInRoot(best.Source, rel); err != nil {
			return fmt.Errorf("make the mount point %s: %w", p, err)
		}
	}
	return nil
}

// mkdirInRoot makes the folders of the relative path rel in base. It
// refuses an entry on the path that is not a folder, for example a
// symbolic link.
func mkdirInRoot(base, rel string) error {
	fi, err := os.Stat(base)
	if err != nil {
		return err
	}
	uid, gid, owned := fileOwner(fi)
	root, err := os.OpenRoot(base)
	if err != nil {
		return err
	}
	defer root.Close()
	cur := ""
	for _, part := range strings.Split(rel, "/") {
		cur = filepath.Join(cur, part)
		err := root.Mkdir(cur, 0o755)
		switch {
		case err == nil:
			if os.Geteuid() == 0 && owned {
				// A root daemon gives the folder the owner of the share.
				if err := root.Lchown(cur, uid, gid); err != nil {
					return err
				}
			}
		case errors.Is(err, fs.ErrExist):
			fi, err := root.Lstat(cur)
			if err != nil {
				return err
			}
			if !fi.IsDir() {
				return fmt.Errorf("%s exists and is not a folder", filepath.Join(base, cur))
			}
		default:
			return err
		}
	}
	return nil
}

// checkBaseDisk checks the base disk of a sandbox.
func checkBaseDisk(p string) error {
	if p == "" {
		return errors.New("the sandbox has no base disk; the daemon must make the base disk of the template first")
	}
	return checkTemplateDisk("base disk", p)
}

// checkTemplateDisk checks a disk file of a template.
func checkTemplateDisk(what, p string) error {
	if !isAbsClean(p) {
		return fmt.Errorf("the %s %q is not an absolute clean path", what, p)
	}
	fi, err := os.Stat(p)
	if err != nil {
		return fmt.Errorf("the %s: %w", what, err)
	}
	if !fi.Mode().IsRegular() || fi.Size() == 0 {
		return fmt.Errorf("the %s %s is not a disk image file", what, p)
	}
	return nil
}

// sandboxDisks returns the disks of the VM of spec: the base disk, the
// read-write disk rw, and the layers disk when the template has one.
func sandboxDisks(spec *backend.Spec, rw string) ([]vmspec.Disk, error) {
	if err := checkBaseDisk(spec.Image.BaseDisk); err != nil {
		return nil, err
	}
	disks := []vmspec.Disk{
		{ID: guestproto.DiskSerialBase, Path: spec.Image.BaseDisk, ReadOnly: true},
		{ID: guestproto.DiskSerialRW, Path: rw},
	}
	if p := spec.Image.LayersDisk; p != "" {
		if err := checkTemplateDisk("layers disk", p); err != nil {
			return nil, err
		}
		disks = append(disks, vmspec.Disk{ID: guestproto.DiskSerialLayers, Path: p, ReadOnly: true})
	}
	return disks, nil
}

// tools are the host files that a VM needs.
type tools struct {
	vmm, init, mke2fs string
}

// findTools finds sandpit-vmm, sandpit-init and mke2fs.
func (d *driver) findTools() (tools, error) {
	var t tools
	var err error
	if t.vmm, err = findBinary(vmmProgram, d.opts.VMMPath, d.libDir()); err != nil {
		return t, err
	}
	if t.init, err = findBinary("sandpit-init", d.opts.InitPath, d.initDir()); err != nil {
		return t, err
	}
	if t.mke2fs, err = d.findMke2fs(); err != nil {
		return t, err
	}
	return t, nil
}

func (d *driver) libDir() string {
	if d.opts.LibDir != "" {
		return d.opts.LibDir
	}
	return libDir
}

// findMke2fs finds the static mke2fs of the guest tools: Mke2fsPath, then
// <LibDir>/guest/<arch>/mke2fs.
func (d *driver) findMke2fs() (string, error) {
	p := d.opts.Mke2fsPath
	if p == "" {
		p = filepath.Join(d.libDir(), "guest", runtime.GOARCH, "mke2fs")
	}
	real, err := realFile(p)
	if err != nil {
		return "", fmt.Errorf("the static mke2fs of the guest tools is not installed: %w; install the complete Sandpit release", err)
	}
	return real, nil
}

// realFile returns the absolute real path of a regular file.
func realFile(p string) (string, error) {
	abs, err := filepath.Abs(p)
	if err != nil {
		return "", err
	}
	real, err := realpath.Eval(abs)
	if err != nil {
		return "", err
	}
	fi, err := os.Stat(real)
	if err != nil {
		return "", err
	}
	if !fi.Mode().IsRegular() {
		return "", fmt.Errorf("%s is not a regular file", real)
	}
	return real, nil
}

// realExecutable returns the absolute real path of an executable file.
func realExecutable(p string) (string, error) {
	real, err := realFile(p)
	if err != nil {
		return "", err
	}
	if fi, err := os.Stat(real); err != nil || !executable(fi) {
		return "", fmt.Errorf("%s is not an executable file", real)
	}
	return real, nil
}

// findBinary finds a Sandpit binary: the explicit path, then the folder of
// the running executable, then PATH, then lib.
func findBinary(name, explicit, lib string) (string, error) {
	if explicit != "" {
		p, err := realExecutable(explicit)
		if err != nil {
			return "", fmt.Errorf("%s: %w", name, err)
		}
		return p, nil
	}
	var candidates []string
	exe, exeErr := os.Executable()
	if exeErr == nil {
		candidates = append(candidates, filepath.Join(filepath.Dir(exe), name))
	}
	if p, err := exec.LookPath(name); err == nil {
		candidates = append(candidates, p)
	}
	candidates = append(candidates, filepath.Join(lib, name))
	for _, c := range candidates {
		if p, err := realExecutable(c); err == nil {
			return p, nil
		}
	}
	if exeErr != nil {
		exe = "the daemon"
	}
	return "", fmt.Errorf("%s is not installed: it is not next to %s, not in PATH and not in %s", name, exe, lib)
}

// helperConfig returns vmm.json of a helper with the VM vm.
func helperConfig(id, hostname, run, data, initPath string, vm *vmmconf.VM) *vmmconf.Config {
	return &vmmconf.Config{
		Version:    vmmconf.Version,
		Kind:       helperKind,
		SandboxID:  id,
		Hostname:   hostname,
		RuntimeDir: run,
		DataDir:    data,
		InitPath:   initPath,
		Plan:       userns.Plan{Rootless: os.Geteuid() != 0},
		VM:         vm,
	}
}

func (d *driver) Start(ctx context.Context, spec *backend.Spec) error {
	data, run, err := d.checkSpec(spec)
	if err != nil {
		return err
	}
	unlock := d.lock(spec.ID)
	defer unlock()
	if st, _ := d.status(spec.ID); st.State == backend.StateRunning {
		return fmt.Errorf("sandbox %s already runs", spec.ID)
	}
	if err := d.waitUnlocked(ctx, data); err != nil {
		return err
	}
	disks, err := sandboxDisks(spec, filepath.Join(data, diskFile))
	if err != nil {
		return err
	}
	for _, m := range spec.Mounts {
		fi, err := os.Stat(m.Source)
		if err != nil {
			return fmt.Errorf("mount source %s: %w", m.Source, err)
		}
		if !fi.IsDir() {
			return fmt.Errorf("mount source %s is not a folder; a microVM can share only folders", m.Source)
		}
	}
	t, err := d.findTools()
	if err != nil {
		return err
	}
	bootDir := filepath.Join(data, vmmconf.GuestFilesDir)
	shares := make([]vmspec.Share, 0, len(spec.Mounts))
	for i, m := range spec.Mounts {
		shares = append(shares, vmspec.Share{Tag: shareTag(i), Path: filepath.Clean(m.Source), ReadOnly: m.ReadOnly})
	}
	vm := &vmmconf.VM{
		CPUs:      cpus(spec.Resources.CPUs),
		MemoryMiB: memoryMiB(spec.Resources.MemoryBytes),
		BootDir:   bootDir,
		Disks:     disks,
		Shares:    shares,
		MAC:       guestMAC,
	}
	if err := d.setVMM(vm); err != nil {
		return err
	}
	boot := bootConfig(spec)
	reset, err := resetPending(data)
	if err != nil {
		return err
	}
	boot.ResetRoot = reset
	if err := boot.Validate(); err != nil {
		return fmt.Errorf("the boot configuration of the sandbox: %w", err)
	}

	if err := prepareData(data, spec); err != nil {
		return fmt.Errorf("prepare the sandbox disk: %w", err)
	}
	if err := os.MkdirAll(run, 0o700); err != nil {
		return err
	}
	if err := os.Chmod(run, 0o700); err != nil {
		return err
	}
	// The helper can write to the runtime folder, so the driver works in
	// it only through an os.Root: an entry there can be a link that a
	// helper which was taken over made.
	root, err := os.OpenRoot(run)
	if err != nil {
		return err
	}
	defer root.Close()
	if err := vmmconf.MakeDir(root, vmmconf.GuestDir, 0o700); err != nil {
		return err
	}
	removeRuntimeFiles(root)
	if err := writeSandboxShare(bootDir, spec, boot, t.mke2fs); err != nil {
		return fmt.Errorf("write the boot share: %w", err)
	}
	if err := makeMountPoints(spec); err != nil {
		return err
	}
	cfg := helperConfig(spec.ID, hostname(spec), run, data, t.init, vm)
	cfg.Docker = spec.Docker
	cfg.Resources = spec.Resources
	cfg.AgentUID, cfg.AgentGID = spec.Guest.AgentUID, spec.Guest.AgentGID
	cfgPath := filepath.Join(run, vmmconf.ConfigFile)
	if err := cfg.Write(cfgPath); err != nil {
		return fmt.Errorf("write %s: %w", cfgPath, err)
	}
	jail, err := d.prepareJail(spec.ID, data, run, vm)
	if err != nil {
		return fmt.Errorf("prepare the jail of the helper: %w", err)
	}
	logPath := filepath.Join(run, vmmconf.LogFile)
	logf, err := vmmconf.CreateLog(root, vmmconf.LogFile)
	if err != nil {
		return fmt.Errorf("make %s: %w", logPath, err)
	}
	c, err := d.startHelper(spec.ID, t.vmm, cfgPath, logf, false, jail)
	logf.Close()
	if err != nil {
		return fmt.Errorf("start the helper: %w%s", err, logTail(logPath))
	}
	if _, err := d.waitReady(ctx, run, spec.ID, c); err != nil {
		c.kill()
		d.cleanupStopped(run)
		return fmt.Errorf("start sandbox %s: %w%s", spec.ID, err, logTail(logPath))
	}
	if reset {
		// Stage 0 removed the old upper layer.
		if err := clearReset(data); err != nil {
			return fmt.Errorf("remove the mark of the root reset of sandbox %s: %w", spec.ID, err)
		}
	}
	return nil
}

func hostname(spec *backend.Spec) string {
	if spec.Guest.Hostname != "" && validName(spec.Guest.Hostname) {
		return spec.Guest.Hostname
	}
	return spec.Name
}

// startHelper starts "sandpit-vmm <helperCommand> --config cfgPath" (krun
// on Linux, vz on macOS, openvmm on Windows) in the jail jail, and keeps
// it as a child, so that the driver reaps it. With build, the helper is a
// builder VM: it dies with the daemon, and the driver does not list it as
// the helper of a sandbox.
func (d *driver) startHelper(id, vmmPath, cfgPath string, logf *os.File, build bool, jail helperJail) (*child, error) {
	p, err := startHelperProcess(vmmPath, []string{helperCommand, "--config", cfgPath}, logf, build, jail)
	if err != nil {
		return nil, err
	}
	c := &child{pid: p.pid, done: make(chan struct{})}
	if !build {
		d.mu.Lock()
		d.children[id] = c
		d.mu.Unlock()
	}
	go func() {
		c.err = p.wait()
		close(c.done)
		if build {
			return
		}
		d.mu.Lock()
		if d.children[id] == c {
			delete(d.children, id)
		}
		d.mu.Unlock()
	}()
	return c, nil
}

// waitReady waits until the helper socket in the runtime folder run
// answers Hello and the guest agent answers OpHello. It returns the hello
// answer of the guest agent. A helper of another sandbox or of another
// kind is an error at once.
func (d *driver) waitReady(ctx context.Context, run, id string, c *child) (guestproto.Response, error) {
	ctx, cancel := context.WithTimeout(ctx, startTimeout)
	defer cancel()
	helperOK := false
	var lastErr error
	tick := time.NewTicker(readyPollInterval)
	defer tick.Stop()
	for {
		if !helperOK {
			lastErr = d.pingHelper(ctx, run, id)
			if errors.Is(lastErr, errWrongHelper) {
				return guestproto.Response{}, lastErr
			}
			helperOK = lastErr == nil
		}
		if helperOK {
			hello, err := d.pingGuest(ctx, run)
			if err == nil {
				return hello, nil
			}
			lastErr = err
		}
		select {
		case <-c.done:
			return guestproto.Response{}, c.stopped()
		case <-ctx.Done():
			if errors.Is(ctx.Err(), context.Canceled) {
				return guestproto.Response{}, ctx.Err()
			}
			what := "the helper"
			if helperOK {
				what = "the guest agent"
			}
			if lastErr != nil {
				return guestproto.Response{}, fmt.Errorf("%s did not answer in time (%s)", what, cleanText(lastErr.Error(), maxGuestText))
			}
			return guestproto.Response{}, fmt.Errorf("%s did not answer in time", what)
		case <-tick.C:
		}
	}
}

// pingHelper checks the hello of the helper socket in run: it must be the
// libkrun helper of sandbox id.
func (d *driver) pingHelper(ctx context.Context, run, id string) error {
	conn, err := dialSocket(ctx, filepath.Join(run, vmmconf.SocketFile))
	if err != nil {
		return err
	}
	sess, hello, err := helperproto.Client(conn)
	if err != nil {
		conn.Close()
		return err
	}
	sess.Close()
	if hello.SandboxID != id {
		return fmt.Errorf("%w: the helper is for sandbox %q", errWrongHelper, cleanText(hello.SandboxID, 64))
	}
	if hello.Backend != helperKind {
		return fmt.Errorf("%w: the helper is a %q helper, not a %s helper; install sandpit-vmm of the same release as the daemon",
			errWrongHelper, cleanText(hello.Backend, 32), helperKind)
	}
	return nil
}

// pingGuest checks the hello of the guest agent socket in run, and
// returns the answer.
func (d *driver) pingGuest(ctx context.Context, run string) (guestproto.Response, error) {
	conn, err := dialSocket(ctx, agentSocket(run))
	if err != nil {
		return guestproto.Response{}, err
	}
	_ = conn.SetDeadline(time.Now().Add(5 * time.Second))
	c, hello, err := guestproto.NewClient(conn)
	if err != nil {
		return guestproto.Response{}, err
	}
	return hello, c.Close()
}

// agentSocket returns the guest agent socket in the runtime folder run.
// libkrun makes it and listens on it.
func agentSocket(run string) string {
	return filepath.Join(run, vmmconf.GuestDir, vmmconf.AgentSocket)
}

// Stop asks the guest agent to stop: the guest stops all its processes,
// writes its disks and powers the VM off, and libkrun then ends the
// helper. When the helper does not end, Stop kills it. libkrun has no call
// that stops the VM from the host, and the shutdown call of the helper
// only waits for the power off.
func (d *driver) Stop(ctx context.Context, id string, timeout time.Duration) error {
	_, run, err := d.dirs(id)
	if err != nil {
		return err
	}
	unlock := d.lock(id)
	defer unlock()
	h, _ := d.find(id)
	if h.PID == 0 {
		d.cleanupStopped(run)
		return nil
	}
	timeout = max(timeout, 0)
	pid := h.PID

	err = errUnsafeRun
	if h.RuntimeDir != "" {
		run = h.RuntimeDir
		err = d.shutdownGuest(ctx, run, timeout)
	}
	switch {
	case err == nil:
		if d.waitExit(ctx, id, pid, powerOffTimeout) {
			d.cleanupStopped(run)
			return nil
		}
		d.log.Warn("the VM did not power off after the shutdown; killing the helper", "sandbox", id)
	case !d.alive(id, pid):
		// The VM powered off during the call.
		d.cleanupStopped(run)
		return nil
	default:
		d.log.Warn("the guest agent did not take the shutdown; killing the helper", "sandbox", id, "err", cleanText(err.Error(), maxGuestText))
	}
	// A helper that ended gets no signal: its PID can belong to another
	// process.
	if d.alive(id, pid) {
		killHelper(pid)
	}
	if !d.waitExit(context.WithoutCancel(ctx), id, pid, killTimeout) {
		return fmt.Errorf("the helper of sandbox %s (process %d) did not stop", id, pid)
	}
	d.cleanupStopped(run)
	if ctx.Err() != nil {
		return ctx.Err()
	}
	return nil
}

// shutdownGuest sends OpShutdown to the guest agent in run, and waits for
// the answer. The guest stops its processes for up to timeout, and then it
// writes its disks, so the wait is timeout and powerOffTimeout, also when
// timeout is 0. The guest can power off before it answers; that is a
// success too.
func (d *driver) shutdownGuest(ctx context.Context, run string, timeout time.Duration) error {
	cctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	conn, err := dialSocket(cctx, agentSocket(run))
	if err != nil {
		return err
	}
	_ = conn.SetDeadline(time.Now().Add(5 * time.Second))
	c, _, err := guestproto.NewClient(conn)
	if connEnded(err) {
		// No agent listens any more: the manager sent OpShutdown before the
		// stop, and the guest now writes its disks and powers off. The wait
		// for the exit decides, so that Stop does not kill the VM in the
		// middle of a write.
		return nil
	}
	if err != nil {
		return err
	}
	defer c.Close()
	_ = conn.SetDeadline(time.Time{})
	done := make(chan error, 1)
	go func() {
		_, err := c.Call(guestproto.Request{Op: guestproto.OpShutdown, TimeoutMS: guestproto.ShutdownTimeoutMS(timeout)})
		done <- err
	}()
	select {
	case err := <-done:
		if err != nil && !errors.Is(err, net.ErrClosed) && !errors.Is(err, io.EOF) && !strings.Contains(err.Error(), "closed") && !strings.Contains(err.Error(), "EOF") {
			return err
		}
		return nil
	case <-time.After(timeout + powerOffTimeout):
		return nil // The wait for the exit decides.
	case <-ctx.Done():
		return ctx.Err()
	}
}

// connEnded tells if err, an error of guestproto.NewClient, says that the
// other side closed the connection. The close can come before, during or
// after the write of the hello request, and each case gives another error.
func connEnded(err error) bool {
	for _, e := range []error{io.EOF, io.ErrUnexpectedEOF, net.ErrClosed, yamux.ErrSessionShutdown, yamux.ErrStreamClosed, yamux.ErrConnectionReset} {
		if errors.Is(err, e) {
			return true
		}
	}
	var op *net.OpError // for example a broken pipe
	return errors.As(err, &op)
}

// waitExit waits until the helper process pid of sandbox id has stopped,
// up to timeout.
func (d *driver) waitExit(ctx context.Context, id string, pid int, timeout time.Duration) bool {
	deadline := time.NewTimer(timeout)
	defer deadline.Stop()
	tick := time.NewTicker(50 * time.Millisecond)
	defer tick.Stop()
	for {
		if !d.alive(id, pid) {
			return true
		}
		select {
		case <-deadline.C:
			return !d.alive(id, pid)
		case <-ctx.Done():
			return !d.alive(id, pid)
		case <-tick.C:
		}
	}
}

// alive tells if the helper pid of sandbox id still runs.
func (d *driver) alive(id string, pid int) bool { return d.runOf(id, pid) != "" }

// runOf returns the runtime folder of the running helper pid of sandbox
// id, or "" when pid is not a helper of it (see helperproc.Search).
func (d *driver) runOf(id string, pid int) string {
	_, run, err := d.dirs(id)
	if err != nil {
		return ""
	}
	d.mu.Lock()
	c := d.children[id]
	d.mu.Unlock()
	if c != nil && c.pid == pid {
		select {
		case <-c.done:
			return ""
		default:
			return run
		}
	}
	return helperRunDir(pid, id, run)
}

// find finds the running helper of sandbox id. An earlier daemon with
// another runtime folder can have started it.
func (d *driver) find(id string) (helperproc.Helper, error) {
	data, run, err := d.dirs(id)
	if err != nil {
		return helperproc.Helper{}, err
	}
	return helperproc.Search{
		RuntimeDir: run,
		DataDir:    data,
		Earlier:    d.opts.Paths.EarlierSandboxRuntimeDirs(id),
		RunOf:      func(pid int) string { return d.runOf(id, pid) },
	}.Find()
}

// waitUnlocked waits a short time until no process has the lock of the
// data folder data. A helper that ended a moment ago can still have it.
func (d *driver) waitUnlocked(ctx context.Context, data string) error {
	return vmmconf.WaitUnlocked(ctx, data, unlockTimeout)
}

// cleanupStopped removes the files that a stopped or killed helper leaves
// in the runtime folder run. libkrun ends the helper process with _exit
// when the guest powers off, so the helper does not remove them itself.
// The helper could write to the runtime folder, so cleanupStopped works
// below an os.Root and never follows a link out of the folder.
func (d *driver) cleanupStopped(run string) {
	root, err := os.OpenRoot(run)
	if err != nil {
		return
	}
	defer root.Close()
	removeRuntimeFiles(root)
}

// removeRuntimeFiles removes the files of the last helper from the runtime
// folder root.
func removeRuntimeFiles(root *os.Root) {
	for _, f := range []string{vmmconf.PIDFile, vmmconf.SocketFile, vmmconf.GuestDir + "/" + vmmconf.AgentSocket} {
		_ = root.Remove(f)
	}
}

// Remove deletes the data folder (with the read-write disk) and the
// runtime folder of a stopped sandbox. All the files of a microVM belong
// to the user of the daemon, so the daemon removes them itself.
func (d *driver) Remove(ctx context.Context, id string) error {
	data, run, err := d.dirs(id)
	if err != nil {
		return err
	}
	unlock := d.lock(id)
	defer unlock()
	if st, _ := d.status(id); st.State == backend.StateRunning {
		return fmt.Errorf("sandbox %s still runs; stop it first", id)
	}
	if err := d.waitUnlocked(ctx, data); err != nil {
		return err
	}
	if err := d.removeJail(id, data); err != nil {
		return fmt.Errorf("remove sandbox %s: %w", id, err)
	}
	for _, p := range append([]string{data, run}, d.opts.Paths.EarlierSandboxRuntimeDirs(id)...) {
		if err := os.RemoveAll(p); err != nil {
			return fmt.Errorf("remove sandbox %s: %w", id, err)
		}
	}
	return nil
}

func (d *driver) Status(ctx context.Context, id string) (backend.Status, error) {
	if _, _, err := d.dirs(id); err != nil {
		return backend.Status{}, err
	}
	return d.status(id)
}

// status finds the helper of sandbox id from its PID files. The CPU and
// memory limits are settings of the VM, so they always apply.
func (d *driver) status(id string) (backend.Status, error) {
	if _, _, err := d.dirs(id); err != nil {
		return backend.Status{}, err
	}
	h, err := d.find(id)
	switch {
	case err != nil:
		return backend.Status{State: backend.StateStopped}, nil
	case h.PID == 0:
		return backend.Status{State: backend.StateStopped, Message: "the helper is not running"}, nil
	}
	applied := true
	return backend.Status{State: backend.StateRunning, HelperPID: h.PID, StartedAt: h.Since, LimitsApplied: &applied, Unreachable: h.Lost}, nil
}

func (d *driver) DialHelper(ctx context.Context, id string) (net.Conn, error) {
	return d.dial(id, func(run string) (net.Conn, error) { return dialSocket(ctx, filepath.Join(run, vmmconf.SocketFile)) })
}

// DialGuest connects to the agent socket (of libkrun on Linux, of the vz
// helper on macOS), which sends the connection to the guest agent over
// vsock. The helper can write to the folder of the socket, so the dial
// does not follow a link.
func (d *driver) DialGuest(ctx context.Context, id string) (net.Conn, error) {
	return d.dial(id, func(run string) (net.Conn, error) { return dialSocket(ctx, agentSocket(run)) })
}

// dial connects to a socket of the helper of sandbox id with connect. run
// is the runtime folder of the sandbox. When that fails, it is the runtime
// folder that a helper of an earlier daemon uses.
func (d *driver) dial(id string, connect func(run string) (net.Conn, error)) (net.Conn, error) {
	_, run, err := d.dirs(id)
	if err != nil {
		return nil, err
	}
	conn, err := connect(run)
	if err == nil {
		return conn, nil
	}
	if h, _ := d.find(id); h.RuntimeDir != "" && h.RuntimeDir != run {
		if conn, err = connect(h.RuntimeDir); err == nil {
			return conn, nil
		}
	}
	return nil, fmt.Errorf("%w: %v", backend.ErrNotRunning, err)
}

// DiskUsage returns the disk space that the read-write disk uses on the
// host: the allocated blocks of the sparse file (st_blocks x 512 on Unix,
// the allocated clusters on Windows). The host never reads the disk image.
func (d *driver) DiskUsage(ctx context.Context, id string) (int64, error) {
	data, _, err := d.dirs(id)
	if err != nil {
		return 0, err
	}
	return diskUsage(filepath.Join(data, diskFile))
}

// UnpackLayers refuses: the host does not unpack the layers of a template
// for a microVM. A builder VM makes a base disk instead (BuildDisk).
func (d *driver) UnpackLayers(ctx context.Context, layers []string, dst string) error {
	return fmt.Errorf("the %s backend does not unpack templates on the host; it uses base disks that a builder VM makes", backendName)
}

// logTail returns the cleaned end of the helper log at p for an error
// message.
func logTail(p string) string { return cleanLogTail(helperproc.LogTail(p, logTailBytes)) }

// cleanLogTail makes the end of a helper log safe for an error message.
// The log holds guest console output, libkrun messages and the raw text of
// a Rust panic, so it is untrusted. Each line goes through cleanText, and
// empty lines go. Each line of the result starts with a new line.
func cleanLogTail(s string) string {
	var b strings.Builder
	for line := range strings.SplitSeq(s, "\n") {
		if c := cleanText(line, maxLogLine); c != "" {
			b.WriteByte('\n')
			b.WriteString(c)
		}
	}
	return b.String()
}

// cleanText makes text from the guest or from another program safe to
// show: it replaces control characters, bidi controls, line and paragraph
// separators and bad UTF-8 with spaces. It cuts the text to at most max
// bytes and then adds "..." to show the cut.
func cleanText(s string, max int) string {
	var b strings.Builder
	for len(s) > 0 {
		r, size := utf8.DecodeRuneInString(s)
		s = s[size:]
		if r == utf8.RuneError && size <= 1 || unicode.IsControl(r) || r == '\u2028' || r == '\u2029' ||
			unicode.Is(unicode.Bidi_Control, r) {
			r = ' '
		}
		if b.Len()+utf8.RuneLen(r) > max {
			b.WriteString("...")
			break
		}
		b.WriteRune(r)
	}
	return strings.TrimSpace(b.String())
}
