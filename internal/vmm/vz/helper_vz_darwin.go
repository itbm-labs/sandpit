//go:build darwin && cgo

package vz

/*
#cgo LDFLAGS: -framework Security -framework CoreFoundation
#include <CoreFoundation/CoreFoundation.h>
#include <Security/Security.h>

// sandpitHasVirtualizationEntitlement returns 1 when this process has the
// com.apple.security.virtualization entitlement with the value true, 0
// when it does not, and -1 when it cannot tell.
static int sandpitHasVirtualizationEntitlement(void) {
	SecTaskRef task = SecTaskCreateFromSelf(kCFAllocatorDefault);
	if (task == NULL) {
		return -1;
	}
	CFTypeRef v = SecTaskCopyValueForEntitlement(task, CFSTR("com.apple.security.virtualization"), NULL);
	CFRelease(task);
	if (v == NULL) {
		return 0;
	}
	int ok = CFGetTypeID(v) == CFBooleanGetTypeID() && CFBooleanGetValue((CFBooleanRef)v);
	CFRelease(v);
	return ok;
}
*/
import "C"

import (
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"runtime"
	"strconv"
	"strings"
	"sync"

	vz "github.com/Code-Hex/vz/v3"
	"golang.org/x/sys/unix"

	"github.com/itbm-labs/sandpit/internal/vmm/vmmconf"
)

// The binding of the helper to Virtualization.framework, through
// github.com/Code-Hex/vz. The program needs the entitlement
// com.apple.security.virtualization (packaging/macos/vz.entitlements).

// minMacOS is the oldest major version of macOS that the helper supports.
// macOS 13 has the MTU setting of the file-handle network attachment, and
// macOS 12.3 has the serial numbers of virtio-blk devices.
const minMacOS = 13

func platformRun(cfg *vmmconf.Config, log *slog.Logger, out io.Writer, opts runOptions) int {
	if err := checkHost(); err != nil {
		log.Error("cannot start the helper", "err", err)
		return 1
	}
	return newHelper(cfg, log, out, vzHypervisor{}, applySeatbelt, opts).run()
}

func platformProbe(dir, kernel string) (vmmconf.VZProbeResult, error) {
	p := prober{hv: vzHypervisor{}, jail: applySeatbelt, version: macOSVersion, host: checkHost}
	return p.run(dir, kernel), nil
}

// macOSVersion returns the version of macOS, for example "15.1".
func macOSVersion() (string, error) { return unix.Sysctl("kern.osproductversion") }

// checkHost checks that this host and program can run a VM: a Mac with
// Apple silicon, macOS 13 or later, and the entitlement of the program.
// Virtualization.framework on Intel Macs needs another kernel format, so
// the helper supports only Apple silicon.
func checkHost() error {
	if runtime.GOARCH != "arm64" {
		return fmt.Errorf("the vz backend needs a Mac with Apple silicon (arm64); this sandpit-vmm is for %s", runtime.GOARCH)
	}
	v, err := macOSVersion()
	if err != nil {
		return fmt.Errorf("read the version of macOS: %w", err)
	}
	major, err := strconv.Atoi(strings.SplitN(v, ".", 2)[0])
	if err != nil || major < minMacOS {
		return fmt.Errorf("the vz backend needs macOS %d or later; this is macOS %s", minMacOS, cleanLine([]byte(v)))
	}
	switch C.sandpitHasVirtualizationEntitlement() {
	case 1:
		return nil
	case 0:
		return errors.New("sandpit-vmm does not have the com.apple.security.virtualization entitlement; " +
			"sign it with packaging/macos/vz.entitlements, or install the complete Sandpit release")
	default:
		return errors.New("cannot read the entitlements of sandpit-vmm")
	}
}

// vzHypervisor is the hypervisor of Virtualization.framework.
type vzHypervisor struct{}

func (vzHypervisor) Validate(c *vmConfig) error {
	_, err := configure(c)
	return err
}

func (vzHypervisor) Start(c *vmConfig) (machine, error) {
	cfg, err := configure(c)
	if err != nil {
		return nil, err
	}
	vm, err := vz.NewVirtualMachine(cfg)
	if err != nil {
		return nil, fmt.Errorf("make the VM: %w", err)
	}
	m := &vzMachine{vm: vm, done: make(chan struct{})}
	go m.watch(vm.StateChangedNotify())
	if err := vm.Start(); err != nil {
		return nil, err
	}
	socks := vm.SocketDevices()
	if len(socks) != 1 {
		_ = vm.Stop()
		return nil, fmt.Errorf("the VM has %d vsock devices; it needs one", len(socks))
	}
	m.sock = socks[0]
	return m, nil
}

// configure makes the configuration of the VM of c and validates it. The
// VM has these devices:
//
//   - the boot share (virtio-fs, tag bootTag, read-only) and the shares;
//   - the disks (virtio-blk), with the disk ID as the serial number;
//   - the network card (virtio-net on the file-handle attachment), when
//     the VM has one;
//   - the console (virtio console, hvc0) on ConsoleIn and ConsoleOut;
//   - one vsock device, a random number source and a memory balloon.
//
// The VM has no graphics, no keyboard, no audio and no other network.
func configure(c *vmConfig) (*vz.VirtualMachineConfiguration, error) {
	v := c.VM
	if v == nil || v.Kernel == "" {
		return nil, errors.New("the VM has no guest kernel")
	}
	boot, err := vz.NewLinuxBootLoader(v.Kernel, vz.WithCommandLine(c.CommandLine))
	if err != nil {
		return nil, fmt.Errorf("the guest kernel: %w", err)
	}
	cpus := uint(v.CPUs)
	if lo, hi := vz.VirtualMachineConfigurationMinimumAllowedCPUCount(), vz.VirtualMachineConfigurationMaximumAllowedCPUCount(); cpus < lo || cpus > hi {
		return nil, fmt.Errorf("the VM has %d CPUs; this Mac allows %d to %d", cpus, lo, hi)
	}
	mem := uint64(v.MemoryMiB) << 20
	if lo, hi := vz.VirtualMachineConfigurationMinimumAllowedMemorySize(), vz.VirtualMachineConfigurationMaximumAllowedMemorySize(); mem < lo || mem > hi {
		return nil, fmt.Errorf("the VM has %d MiB of memory; this Mac allows %d to %d MiB", v.MemoryMiB, lo>>20, hi>>20)
	}
	cfg, err := vz.NewVirtualMachineConfiguration(boot, cpus, mem)
	if err != nil {
		return nil, err
	}

	var disks []vz.StorageDeviceConfiguration
	for _, d := range v.Disks {
		// The VMM writes the data of the guest with fsync, as libkrun
		// does on Linux.
		att, err := vz.NewDiskImageStorageDeviceAttachmentWithCacheAndSync(d.Path, d.ReadOnly,
			vz.DiskImageCachingModeAutomatic, vz.DiskImageSynchronizationModeFsync)
		if err != nil {
			return nil, fmt.Errorf("the disk %s: %w", d.ID, err)
		}
		blk, err := vz.NewVirtioBlockDeviceConfiguration(att)
		if err != nil {
			return nil, fmt.Errorf("the disk %s: %w", d.ID, err)
		}
		if err := blk.SetBlockDeviceIdentifier(d.ID); err != nil {
			return nil, fmt.Errorf("the serial number of the disk %s: %w", d.ID, err)
		}
		disks = append(disks, blk)
	}
	cfg.SetStorageDevicesVirtualMachineConfiguration(disks)

	shares := make([]vz.DirectorySharingDeviceConfiguration, 0, len(v.Shares)+1)
	addShare := func(tag, path string, readOnly bool) error {
		dir, err := vz.NewSharedDirectory(path, readOnly)
		if err != nil {
			return err
		}
		share, err := vz.NewSingleDirectoryShare(dir)
		if err != nil {
			return err
		}
		dev, err := vz.NewVirtioFileSystemDeviceConfiguration(tag)
		if err != nil {
			return err
		}
		dev.SetDirectoryShare(share)
		shares = append(shares, dev)
		return nil
	}
	if err := addShare(bootTag, v.BootDir, true); err != nil {
		return nil, fmt.Errorf("the boot share %s: %w", v.BootDir, err)
	}
	for _, s := range v.Shares {
		if err := addShare(s.Tag, s.Path, s.ReadOnly); err != nil {
			return nil, fmt.Errorf("the share %s: %w", s.Path, err)
		}
	}
	cfg.SetDirectorySharingDevicesVirtualMachineConfiguration(shares)

	if v.Net != nil {
		if c.Net == nil {
			return nil, errors.New("the VM has a network card but no socket")
		}
		att, err := vz.NewFileHandleNetworkDeviceAttachment(c.Net)
		if err != nil {
			return nil, fmt.Errorf("the network card: %w", err)
		}
		if c.MTU != 0 && c.MTU != 1500 {
			if err := att.SetMaximumTransmissionUnit(c.MTU); err != nil {
				return nil, fmt.Errorf("the MTU of the network card: %w", err)
			}
		}
		dev, err := vz.NewVirtioNetworkDeviceConfiguration(att)
		if err != nil {
			return nil, fmt.Errorf("the network card: %w", err)
		}
		mac, err := vz.NewMACAddress(v.Net.HardwareAddr())
		if err != nil {
			return nil, fmt.Errorf("the MAC of the network card: %w", err)
		}
		dev.SetMACAddress(mac)
		cfg.SetNetworkDevicesVirtualMachineConfiguration([]*vz.VirtioNetworkDeviceConfiguration{dev})
	}

	if c.ConsoleIn == nil || c.ConsoleOut == nil {
		return nil, errors.New("the VM has no console files")
	}
	serial, err := vz.NewFileHandleSerialPortAttachment(c.ConsoleIn, c.ConsoleOut)
	if err != nil {
		return nil, fmt.Errorf("the console: %w", err)
	}
	console, err := vz.NewVirtioConsoleDeviceSerialPortConfiguration(serial)
	if err != nil {
		return nil, fmt.Errorf("the console: %w", err)
	}
	cfg.SetSerialPortsVirtualMachineConfiguration([]*vz.VirtioConsoleDeviceSerialPortConfiguration{console})

	sock, err := vz.NewVirtioSocketDeviceConfiguration()
	if err != nil {
		return nil, fmt.Errorf("the vsock device: %w", err)
	}
	cfg.SetSocketDevicesVirtualMachineConfiguration([]vz.SocketDeviceConfiguration{sock})
	entropy, err := vz.NewVirtioEntropyDeviceConfiguration()
	if err != nil {
		return nil, fmt.Errorf("the random number source: %w", err)
	}
	cfg.SetEntropyDevicesVirtualMachineConfiguration([]*vz.VirtioEntropyDeviceConfiguration{entropy})
	balloon, err := vz.NewVirtioTraditionalMemoryBalloonDeviceConfiguration()
	if err != nil {
		return nil, fmt.Errorf("the memory balloon: %w", err)
	}
	cfg.SetMemoryBalloonDevicesVirtualMachineConfiguration([]vz.MemoryBalloonDeviceConfiguration{balloon})

	ok, err := cfg.Validate()
	if err != nil {
		return nil, fmt.Errorf("Virtualization.framework refuses the VM configuration: %w", err)
	}
	if !ok {
		return nil, errors.New("Virtualization.framework refuses the VM configuration")
	}
	return cfg, nil
}

// vzMachine is a VM of Virtualization.framework that runs.
type vzMachine struct {
	vm   *vz.VirtualMachine
	sock *vz.VirtioSocketDevice

	once sync.Once
	done chan struct{}
	err  error
}

// watch closes done when the VM stops. A stop is the end only after the
// VM started, because the first state of a VM is "stopped".
func (m *vzMachine) watch(states <-chan vz.VirtualMachineState) {
	started := false
	for st := range states {
		switch st {
		case vz.VirtualMachineStateStarting, vz.VirtualMachineStateRunning:
			started = true
		case vz.VirtualMachineStateStopped:
			if started {
				m.finish(nil)
				return
			}
		case vz.VirtualMachineStateError:
			m.finish(errors.New("Virtualization.framework stopped the VM with an error"))
			return
		}
	}
	m.finish(errors.New("the state of the VM is not known"))
}

func (m *vzMachine) finish(err error) {
	m.once.Do(func() {
		m.err = err
		close(m.done)
	})
}

func (m *vzMachine) Connect(port uint32) (net.Conn, error) {
	c, err := m.sock.Connect(port)
	if err != nil {
		return nil, err
	}
	return c, nil
}

func (m *vzMachine) RequestStop() error {
	if !m.vm.CanRequestStop() {
		return errors.New("the VM cannot take a stop request now")
	}
	_, err := m.vm.RequestStop()
	return err
}

func (m *vzMachine) Stop() error {
	if !m.vm.CanStop() {
		return errors.New("the VM cannot stop now")
	}
	return m.vm.Stop()
}

func (m *vzMachine) Done() <-chan struct{} { return m.done }

func (m *vzMachine) Err() error {
	<-m.done
	return m.err
}
