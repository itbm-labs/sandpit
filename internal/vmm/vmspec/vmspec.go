// Package vmspec is the description of one microVM. The daemon fills a VM
// and gives it to the VMM helper in its configuration file (vmm.json of
// "sandpit-vmm krun --config", "sandpit-vmm vz --config" or "sandpit-vmm
// openvmm --config"). The helper gives the VM to the VMM binding.
//
// One description serves all three VMMs: libkrun on Linux (package
// vmm/krun), Virtualization.framework on macOS (package vmm/vz) and
// openvmm.exe on Windows (package vmm/openvmm, which turns the description
// into the command line of openvmm.exe). Only these binding packages make
// VMM calls. A change of a VMM API thus changes one package.
//
// A VM has these parts:
//
//   - The boot folder. The guest sees it as its root file system at boot.
//     The VMM always shows it read-only.
//   - The guest init (sandpit-init). On libkrun, the guest sees it as
//     /init.krun in the boot folder.
//   - Disks: the read-only base disk of the template, the read-only disk
//     with the layers above it (optional), and the read-write disk of the
//     sandbox. The guest finds each disk by its ID, which is the
//     virtio-blk serial number.
//   - Shares: host folders, for example the workspace, through virtio-fs.
//   - The agent channel: one vsock port. The VMM listens on a Unix socket
//     on the host and sends each connection to the guest agent.
//   - The network card (optional). It is attached to the user-space
//     network stack of the helper through a SOCK_DGRAM Unix socket. On
//     OpenVMM, the guest has no network card in the VMM: the guest sends
//     its Ethernet frames over a vsock stream to the network stack (see
//     Net.Stream).
//   - The console (optional).
//
// The description has no setting for a network path that does not go
// through the gateway. The binding turns off every such path of the VMM,
// for example the TSI network of libkrun.
//
// The description has no secrets. Validate checks only the form of the
// values. It does not look at the host file system. The binding checks the
// files before it starts the VM.
package vmspec

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net"
	"path/filepath"
	"strings"
	"unicode/utf8"

	"github.com/itbm-labs/sandpit/internal/gateway/netconf"
)

// Limits of a description.
const (
	// MaxCPUs is the largest number of virtual CPUs. libkrun takes the
	// number as an 8-bit value.
	MaxCPUs = 255
	// MinMemoryMiB and MaxMemoryMiB are the limits of the guest memory, in
	// MiB. The minimum is the minimum memory of a sandbox.
	MinMemoryMiB = 64
	MaxMemoryMiB = 1 << 20
	// MaxDisks is the largest number of disks.
	MaxDisks = 8
	// MaxShares is the largest number of shared folders.
	MaxShares = 64
	// MaxDiskIDLen is the largest length of a disk ID. The virtio-blk
	// serial number has 20 bytes.
	MaxDiskIDLen = 20
	// MaxTagLen is the largest length of a virtio-fs tag (36 bytes in the
	// virtio specification).
	MaxTagLen = 36
	// MaxSocketPath is the largest length of a Unix socket path. It fits
	// the socket address on Linux (108 bytes) and macOS (104 bytes), with
	// the terminating zero byte.
	MaxSocketPath = 103
	// MaxPath is the largest length of a path (PATH_MAX on Linux).
	MaxPath = 4096
	// MaxDescriptionBytes is the largest JSON text that Parse reads.
	MaxDescriptionBytes = 1 << 20
	// MinFD is the smallest file descriptor that a description can give.
	// Descriptors 0, 1 and 2 are the standard streams of the helper.
	MinFD = 3
	// vsockPortAny is VMADDR_PORT_ANY. It is not a real port.
	vsockPortAny = math.MaxUint32
)

// VM is the description of one microVM.
type VM struct {
	// CPUs is the number of virtual CPUs, 1 to MaxCPUs.
	CPUs int `json:"cpus"`
	// MemoryMiB is the guest memory in MiB, MinMemoryMiB to MaxMemoryMiB.
	MemoryMiB int `json:"memory_mib"`
	// BootDir is the host folder that the guest sees as its root file
	// system at boot: the guest-files folder of the sandbox. The VMM shows
	// it read-only.
	BootDir string `json:"boot_dir"`
	// InitPath is the host path of sandpit-init. libkrun shows it as
	// /init.krun in the boot folder, and the kernel starts it as PID 1.
	// The libkrun binding needs it. On macOS the init is in BootDir.
	InitPath string `json:"init_path,omitempty"`
	// Disks are the block devices, in the order that the guest sees them.
	Disks []Disk `json:"disks,omitempty"`
	// Shares are the host folders that the guest mounts with virtio-fs.
	Shares []Share `json:"shares,omitempty"`
	// Agent is the vsock channel to the guest agent.
	Agent Agent `json:"agent"`
	// Net is the network card. Nil means no network card, for example in
	// the builder VM. The VM then has no network at all.
	Net *Net `json:"net,omitempty"`
	// Console is where the guest console output goes.
	Console Console `json:"console,omitzero"`
	// Libkrun is the absolute path of libkrun.so.1 (Linux).
	Libkrun string `json:"libkrun,omitempty"`
	// Libkrunfw is the absolute path of libkrunfw.so.5 (Linux). This
	// library holds the guest kernel.
	Libkrunfw string `json:"libkrunfw,omitempty"`
	// Kernel is the absolute path of the uncompressed guest kernel image
	// (macOS and Windows). The libkrun binding refuses it, because libkrun
	// takes the kernel from libkrunfw.
	Kernel string `json:"kernel,omitempty"`
}

// Disk is a raw disk image. The VMM never probes the image format, so a
// guest cannot change how the host opens the file.
type Disk struct {
	// ID is the block ID. The guest sees it as the virtio-blk serial
	// number. It has 1 to MaxDiskIDLen characters: a-z, 0-9, '-' and '_'.
	ID string `json:"id"`
	// Path is the absolute host path of the image file.
	Path string `json:"path"`
	// ReadOnly makes the guest unable to write the disk.
	ReadOnly bool `json:"read_only,omitempty"`
}

// Share is a host folder that the guest mounts with virtio-fs.
type Share struct {
	// Tag is the virtio-fs tag that the guest mounts. It has 1 to
	// MaxTagLen characters: A-Z, a-z, 0-9, '.', '-' and '_'.
	Tag string `json:"tag"`
	// Path is the absolute host path of the folder.
	Path string `json:"path"`
	// ReadOnly makes the guest unable to change the folder.
	ReadOnly bool `json:"read_only,omitempty"`
}

// Agent is the vsock channel to the guest agent.
type Agent struct {
	// Port is the guest vsock port on which the guest agent listens.
	Port uint32 `json:"port"`
	// Socket is the absolute host path of the Unix socket. The VMM makes
	// the socket and listens on it. It sends each connection to Port in
	// the guest. The socket must not exist when the VM starts.
	Socket string `json:"socket"`
}

// Net is the network card of the guest. Give FD or Path, not both, or
// set Stream and give neither.
type Net struct {
	// FD is a file descriptor of the helper: a connected SOCK_DGRAM Unix
	// socket. Each datagram is one Ethernet frame. 0 means no descriptor.
	FD int `json:"fd,omitempty"`
	// Path is the absolute path of a SOCK_DGRAM Unix socket on which the
	// network stack listens. With a path, libkrun 1.19 binds its own
	// socket in the temporary folder ($TMPDIR or /tmp), so the helper
	// gives FD where it can.
	Path string `json:"path,omitempty"`
	// Stream tells that the VMM has no network card for the guest. The
	// guest makes its own network device and sends its Ethernet frames
	// over a vsock stream to guestproto.NetVsockPort, one frame after
	// another with a 2-byte length before each frame (see
	// guestproto.WriteNetFrame). The helper connects to that port and
	// gives the connection to its network stack. The OpenVMM helper uses
	// this, because OpenVMM has no network card that sends all frames to
	// one peer. A stream network card has no FD and no Path.
	Stream bool `json:"stream,omitempty"`
	// MAC is the link address of the guest, in the lower-case form
	// "5a:94:ef:e4:0c:de". It must be a unicast address, and it must not
	// be the gateway address.
	MAC string `json:"mac"`
}

// HardwareAddr returns the parsed MAC. Call it only after Validate.
func (n *Net) HardwareAddr() net.HardwareAddr {
	hw, _ := net.ParseMAC(n.MAC)
	return hw
}

// Console is where the guest console output goes. The output is guest
// data: the helper must limit its size before it writes it to a file.
type Console struct {
	// FD is a file descriptor of the helper that gets the console output,
	// for example the write end of a pipe. 0 means no console device.
	FD int `json:"fd,omitempty"`
	// Log is the absolute path of the log file. The helper copies the
	// console output into it, with a size limit. The binding does not use
	// it.
	Log string `json:"log,omitempty"`
}

// Parse reads a description from JSON and validates it. It refuses unknown
// fields and data after the JSON object, so that a newer daemon cannot ask
// an older helper for a setting that the helper would then ignore.
func Parse(data []byte) (*VM, error) {
	if len(data) > MaxDescriptionBytes {
		return nil, fmt.Errorf("the VM description has %d bytes; the limit is %d", len(data), MaxDescriptionBytes)
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	var vm VM
	if err := dec.Decode(&vm); err != nil {
		return nil, fmt.Errorf("read the VM description: %w", err)
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return nil, errors.New("read the VM description: data after the JSON object")
	}
	// An empty list and no list mean the same.
	if len(vm.Disks) == 0 {
		vm.Disks = nil
	}
	if len(vm.Shares) == 0 {
		vm.Shares = nil
	}
	if err := vm.Validate(); err != nil {
		return nil, err
	}
	return &vm, nil
}

// Marshal validates vm and returns its JSON text.
func (vm *VM) Marshal() ([]byte, error) {
	if err := vm.Validate(); err != nil {
		return nil, err
	}
	return json.MarshalIndent(vm, "", "  ")
}

// Validate checks the form of all values. It does not open files.
func (vm *VM) Validate() error {
	if vm.CPUs < 1 || vm.CPUs > MaxCPUs {
		return fmt.Errorf("the VM has %d CPUs; give 1 to %d", vm.CPUs, MaxCPUs)
	}
	if vm.MemoryMiB < MinMemoryMiB || vm.MemoryMiB > MaxMemoryMiB {
		return fmt.Errorf("the VM has %d MiB of memory; give %d to %d MiB", vm.MemoryMiB, MinMemoryMiB, MaxMemoryMiB)
	}
	if err := checkPath("boot_dir", vm.BootDir); err != nil {
		return err
	}
	for _, p := range []struct{ what, path string }{
		{"init_path", vm.InitPath}, {"libkrun", vm.Libkrun},
		{"libkrunfw", vm.Libkrunfw}, {"kernel", vm.Kernel},
	} {
		if p.path == "" {
			continue
		}
		if err := checkPath(p.what, p.path); err != nil {
			return err
		}
	}
	if err := vm.validateDisks(); err != nil {
		return err
	}
	if err := vm.validateShares(); err != nil {
		return err
	}
	if err := vm.Agent.validate(); err != nil {
		return err
	}
	if vm.Net != nil {
		if err := vm.Net.validate(); err != nil {
			return err
		}
	}
	if err := vm.Console.validate(); err != nil {
		return err
	}
	// The VMM takes each descriptor and closes it. One descriptor for two
	// devices would be closed two times.
	if vm.Net != nil && vm.Net.FD != 0 && vm.Net.FD == vm.Console.FD {
		return fmt.Errorf("net.fd and console.fd are the same descriptor %d; give two descriptors", vm.Net.FD)
	}
	return nil
}

func (vm *VM) validateDisks() error {
	if len(vm.Disks) > MaxDisks {
		return fmt.Errorf("the VM has %d disks; the limit is %d", len(vm.Disks), MaxDisks)
	}
	ids := make(map[string]bool, len(vm.Disks))
	paths := make(map[string]bool, len(vm.Disks))
	for i, d := range vm.Disks {
		if !validName(d.ID, MaxDiskIDLen, false) {
			return fmt.Errorf("disks[%d]: bad ID %q; use 1 to %d characters: a-z, 0-9, '-' and '_'", i, d.ID, MaxDiskIDLen)
		}
		if ids[d.ID] {
			return fmt.Errorf("disks[%d]: the ID %q is used two times", i, d.ID)
		}
		ids[d.ID] = true
		if err := checkPath(fmt.Sprintf("disks[%d].path", i), d.Path); err != nil {
			return err
		}
		// Two devices on one image file can damage the file system.
		if paths[d.Path] {
			return fmt.Errorf("disks[%d]: the image %q is used two times", i, d.Path)
		}
		paths[d.Path] = true
	}
	return nil
}

func (vm *VM) validateShares() error {
	if len(vm.Shares) > MaxShares {
		return fmt.Errorf("the VM has %d shares; the limit is %d", len(vm.Shares), MaxShares)
	}
	tags := make(map[string]bool, len(vm.Shares))
	for i, s := range vm.Shares {
		if !validName(s.Tag, MaxTagLen, true) {
			return fmt.Errorf("shares[%d]: bad tag %q; use 1 to %d characters: A-Z, a-z, 0-9, '.', '-' and '_'", i, s.Tag, MaxTagLen)
		}
		if tags[s.Tag] {
			return fmt.Errorf("shares[%d]: the tag %q is used two times", i, s.Tag)
		}
		tags[s.Tag] = true
		if err := checkPath(fmt.Sprintf("shares[%d].path", i), s.Path); err != nil {
			return err
		}
	}
	return nil
}

func (a *Agent) validate() error {
	if a.Port == 0 || a.Port == vsockPortAny {
		return fmt.Errorf("bad agent vsock port %d", a.Port)
	}
	return checkSocketPath("agent.socket", a.Socket)
}

func (n *Net) validate() error {
	switch {
	case n.Stream && (n.FD != 0 || n.Path != ""):
		return errors.New("net: a stream network card has no fd and no path")
	case n.Stream:
	case n.FD != 0 && n.Path != "":
		return errors.New("net: give fd or path, not both")
	case n.FD != 0:
		if err := checkFD("net.fd", n.FD); err != nil {
			return err
		}
	case n.Path != "":
		if err := checkSocketPath("net.path", n.Path); err != nil {
			return err
		}
	default:
		return errors.New("net: give fd or path, or set stream")
	}
	hw, err := net.ParseMAC(n.MAC)
	if err != nil || len(hw) != 6 || hw.String() != n.MAC {
		return fmt.Errorf("net: bad MAC %q; use the form 5a:94:ef:e4:0c:de", n.MAC)
	}
	if hw[0]&1 != 0 {
		return fmt.Errorf("net: the MAC %s is a multicast address", n.MAC)
	}
	if bytes.Equal(hw, make([]byte, 6)) {
		return errors.New("net: the MAC is zero")
	}
	if n.MAC == netconf.GatewayMAC {
		return fmt.Errorf("net: the MAC %s is the gateway address", n.MAC)
	}
	return nil
}

func (c *Console) validate() error {
	if c.FD != 0 {
		if err := checkFD("console.fd", c.FD); err != nil {
			return err
		}
	}
	if c.Log != "" {
		return checkPath("console.log", c.Log)
	}
	return nil
}

func checkFD(what string, fd int) error {
	if fd < MinFD || fd > math.MaxInt32 {
		return fmt.Errorf("%s: bad file descriptor %d; give %d or more", what, fd, MinFD)
	}
	return nil
}

// checkPath makes sure that p is an absolute, clean path that a C function
// can take. The path must be valid UTF-8: the JSON text cannot keep other
// bytes, and libkrun refuses a path that is not UTF-8.
func checkPath(what, p string) error {
	switch {
	case p == "":
		return fmt.Errorf("%s is empty", what)
	case len(p) > MaxPath:
		return fmt.Errorf("%s has more than %d bytes", what, MaxPath)
	case strings.IndexByte(p, 0) >= 0:
		return fmt.Errorf("%s has a zero byte", what)
	case !utf8.ValidString(p):
		return fmt.Errorf("%s %q is not valid UTF-8", what, p)
	case !filepath.IsAbs(p) || filepath.Clean(p) != p:
		return fmt.Errorf("%s %q is not an absolute clean path", what, p)
	}
	return nil
}

func checkSocketPath(what, p string) error {
	if err := checkPath(what, p); err != nil {
		return err
	}
	if len(p) > MaxSocketPath {
		return fmt.Errorf("%s %q has more than %d bytes, which is too long for a Unix socket", what, p, MaxSocketPath)
	}
	return nil
}

// validName checks a disk ID (tag false) or a share tag (tag true).
func validName(s string, max int, tag bool) bool {
	if s == "" || len(s) > max {
		return false
	}
	for _, c := range s {
		switch {
		case c >= 'a' && c <= 'z', c >= '0' && c <= '9', c == '-', c == '_':
		case tag && (c >= 'A' && c <= 'Z' || c == '.'):
		default:
			return false
		}
	}
	return true
}
