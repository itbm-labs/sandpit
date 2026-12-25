package microvm

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"hash"
	"io"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/itbm-labs/sandpit/internal/guestproto"
	"github.com/itbm-labs/sandpit/internal/helperproto"
	"github.com/itbm-labs/sandpit/internal/vmm/vmmconf"
	"github.com/itbm-labs/sandpit/internal/vmm/vmspec"
)

// The test binary is also a fake sandpit-vmm. With envFakeMode set, it
// acts as "sandpit-vmm krun --config <vmm.json>" or as "sandpit-vmm probe
// --krun": it serves helper.sock and a fake guest agent on the agent
// socket, as the libkrun helper and the guest of a real VM do.
const (
	// envFakeMode selects the fake helper and its mode (see fakeHelper).
	envFakeMode = "SANDPIT_MICROVM_TEST_HELPER"
	// envFakeOffFile is the file that the fake helper writes when its VM
	// powers off in modeSlowOff.
	envFakeOffFile = "SANDPIT_MICROVM_TEST_OFF"
	// envFakeNoLock makes the fake helper take no lock of the data folder,
	// as the helper of an earlier version.
	envFakeNoLock = "SANDPIT_MICROVM_TEST_NO_LOCK"
	// envFakeProbe is the output of the fake probe.
	envFakeProbe = "SANDPIT_MICROVM_TEST_PROBE"
)

// Modes of the fake helper.
const (
	modeSandbox      = "sandbox"       // a sandbox VM
	modeHang         = "hang"          // the guest does not power off after a shutdown
	modeSlowOff      = "slow-off"      // the agent ends at a shutdown, and the VM powers off later
	modeWrongBackend = "wrong-backend" // the hello tells a gVisor helper
	modeAbort        = "abort"         // the helper writes raw text and aborts
	modeBuild        = "build"         // a builder VM
	modeBuildFail    = "build-fail"    // a builder VM that refuses the layers
	modeBuildNoDisk  = "build-nodisk"  // a builder VM with no disk-build feature
	modeBuildEarly   = "build-early"   // a builder VM that tells OK after the first layer
	modeProbe        = "probe"         // the probe prints envFakeProbe
	modeProbeFail    = "probe-fail"    // the probe fails
	modeIdle         = "idle"          // the helper only waits
)

func TestMain(m *testing.M) {
	if mode := os.Getenv(envFakeMode); mode != "" {
		os.Exit(fakeHelper(mode, os.Args[1:]))
	}
	// The fake helper needs no new namespaces.
	helperSysProcAttr = func(bool) *syscall.SysProcAttr { return &syscall.SysProcAttr{Setsid: true} }
	os.Exit(m.Run())
}

// setMode makes the driver start the fake helper in mode.
func setMode(t *testing.T, mode string, extra ...string) {
	t.Helper()
	old := helperEnv
	helperEnv = append(append(slices.Clone(old), envFakeMode+"="+mode), extra...)
	t.Cleanup(func() { helperEnv = old })
}

func fakeHelper(mode string, args []string) int {
	if len(args) > 0 && args[0] == "probe" {
		if mode == modeProbeFail {
			fmt.Fprint(os.Stderr, "probe failed \x1b[31mbadly\x1b[0m\n")
			return 1
		}
		fmt.Print(os.Getenv(envFakeProbe))
		return 0
	}
	if len(args) != 3 || args[0] != helperCommand || args[1] != "--config" {
		fmt.Fprintln(os.Stderr, "fake helper: bad arguments", args)
		return 2
	}
	if mode == modeIdle {
		time.Sleep(time.Minute)
		return 0
	}
	if mode == modeAbort {
		fmt.Fprint(os.Stderr, "thread 'main' panicked at \x1b[2J\x1b[31mboom\x1b[0m\x07\n\x00evil\u202etext\n")
		return 134
	}
	cfg, err := vmmconf.Load(args[2])
	if err != nil {
		fmt.Fprintln(os.Stderr, "fake helper:", err)
		return 3
	}
	data, err := os.ReadFile(filepath.Join(cfg.VM.BootDir, "vm.json"))
	if err != nil {
		fmt.Fprintln(os.Stderr, "fake helper:", err)
		return 3
	}
	boot, err := guestproto.ParseBootConfig(data)
	if err != nil {
		fmt.Fprintln(os.Stderr, "fake helper:", err)
		return 3
	}
	build := mode == modeBuild || mode == modeBuildFail || mode == modeBuildNoDisk || mode == modeBuildEarly
	if err := checkFakeConfig(cfg, boot, build); err != nil {
		fmt.Fprintln(os.Stderr, "fake helper:", err)
		return 3
	}
	if os.Getenv(envFakeNoLock) == "" {
		// The lock stays until the process ends.
		lock, err := vmmconf.LockData(cfg.DataDir)
		if err != nil {
			fmt.Fprintln(os.Stderr, "fake helper:", err)
			return 3
		}
		defer lock.Close()
	}
	if err := vmmconf.WriteFileAtomic(cfg.Path(vmmconf.PIDFile), []byte(strconv.Itoa(os.Getpid())+"\n"), 0o600); err != nil {
		fmt.Fprintln(os.Stderr, "fake helper:", err)
		return 3
	}
	hl, err := net.Listen("unix", cfg.Path(vmmconf.SocketFile))
	if err != nil {
		fmt.Fprintln(os.Stderr, "fake helper:", err)
		return 3
	}
	backendName := cfg.Kind
	if mode == modeWrongBackend {
		backendName = "gvisor"
	}
	go serveFakeHelper(hl, helperproto.Hello{SandboxID: cfg.SandboxID, HelperPID: os.Getpid(), Backend: backendName,
		Features: []string{helperproto.FeatureVM}})
	gl, err := net.Listen("unix", cfg.AgentSocketPath())
	if err != nil {
		fmt.Fprintln(os.Stderr, "fake helper:", err)
		return 3
	}
	g := &fakeGuest{mode: mode, build: build}
	if build {
		g.disk = cfg.VM.Disks[0].Path
	}
	fmt.Fprintln(os.Stderr, "console: fake guest ready")
	for {
		conn, err := gl.Accept()
		if err != nil {
			return 4
		}
		if g.off.Load() {
			conn.Close() // libkrun does this when no agent listens in the guest
			continue
		}
		go func() { _ = guestproto.Serve(conn, g) }()
	}
}

// checkFakeConfig checks vmm.json and vm.json of the driver.
func checkFakeConfig(cfg *vmmconf.Config, boot *guestproto.BootConfig, build bool) error {
	vm := cfg.VM
	if cfg.Kind != vmmconf.KindLibkrun || vm == nil {
		return fmt.Errorf("vmm.json is not for a libkrun helper")
	}
	// Each disk after the first ones is read-only, and stage 0 gets its
	// serial.
	extra := func(disks []vmspec.Disk, serial string) bool {
		if serial == "" {
			return len(disks) == 0
		}
		return len(disks) == 1 && disks[0].ReadOnly && disks[0].ID == serial
	}
	if build {
		switch {
		case vm.CPUs != builderCPUs() || vm.MemoryMiB != builderMemoryMiB:
			return fmt.Errorf("the builder VM has %d CPUs and %d MiB", vm.CPUs, vm.MemoryMiB)
		case vm.MAC != "" || len(vm.Shares) != 0:
			return errors.New("the builder VM has a network card or shares")
		case len(vm.Disks) < 1 || vm.Disks[0].ReadOnly:
			return errors.New("the first disk of the builder VM is not a read-write disk")
		case boot.Mode != guestproto.BootModeBuild || boot.RWSerial != vm.Disks[0].ID:
			return errors.New("vm.json is not for a builder VM")
		case !extra(vm.Disks[1:], boot.BaseSerial):
			return errors.New("the builder VM has another base disk than vm.json, or can write to it")
		}
		return nil
	}
	switch {
	case vm.MAC != guestMAC || boot.Net.MAC != guestMAC:
		return errors.New("the sandbox VM has the wrong network card")
	case len(vm.Disks) < 2 || !vm.Disks[0].ReadOnly || vm.Disks[1].ReadOnly:
		return errors.New("the sandbox VM does not have a read-only and a read-write disk")
	case vm.Disks[0].ID != boot.BaseSerial || vm.Disks[1].ID != boot.RWSerial:
		return errors.New("the disk serials of vm.json and vmm.json are not the same")
	case !extra(vm.Disks[2:], boot.LayersSerial):
		return errors.New("the sandbox VM has another layers disk than vm.json, or can write to it")
	case boot.Mode != guestproto.BootModeSandbox:
		return errors.New("vm.json is not for a sandbox")
	case len(vm.Shares) != len(boot.Shares):
		return errors.New("vm.json and vmm.json have other shares")
	}
	for i := range vm.Shares {
		if vm.Shares[i].Tag != boot.Shares[i].Tag || vm.Shares[i].ReadOnly != boot.Shares[i].ReadOnly {
			return fmt.Errorf("share %d of vm.json and vmm.json is not the same", i)
		}
	}
	return nil
}

func serveFakeHelper(ln net.Listener, hello helperproto.Hello) {
	for {
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		go func() {
			sess, err := helperproto.Server(conn, hello)
			if err != nil {
				conn.Close()
				return
			}
			defer sess.Close()
			for {
				hdr, st, err := sess.Accept()
				if err != nil {
					return
				}
				if hdr.Type != helperproto.TypeControl {
					st.Close()
					continue
				}
				var req helperproto.ControlRequest
				if helperproto.ReadJSON(st, &req) == nil {
					_ = helperproto.WriteJSON(st, helperproto.ControlResponse{OK: true, State: "running"})
				}
				st.Close()
			}
		}()
	}
}

// fakeGuest is the guest agent of the fake helper.
type fakeGuest struct {
	mode  string
	build bool
	disk  string
	// off tells that the agent took a shutdown in modeSlowOff.
	off atomic.Bool
}

func (g *fakeGuest) Serve(req guestproto.Request, st net.Conn) {
	defer st.Close()
	switch req.Op {
	case guestproto.OpHello, guestproto.OpHealth:
		resp := guestproto.Response{OK: true, Version: guestproto.Version, Agent: "fake"}
		if g.build && g.mode != modeBuildNoDisk {
			resp.Features = []string{guestproto.FeatureDiskBuild}
		}
		_ = guestproto.WriteJSON(st, resp)
	case guestproto.OpShutdown:
		_ = guestproto.WriteJSON(st, guestproto.Response{OK: true})
		if g.mode == modeHang {
			return
		}
		if g.mode == modeSlowOff {
			g.off.Store(true)
			go func() {
				time.Sleep(700 * time.Millisecond)
				_ = os.WriteFile(os.Getenv(envFakeOffFile), []byte("off\n"), 0o600)
				os.Exit(0)
			}()
			return
		}
		// The VM powers off: libkrun ends the process at once.
		go func() {
			time.Sleep(50 * time.Millisecond)
			os.Exit(0)
		}()
	case guestproto.OpDiskBuild:
		g.diskBuild(req, st)
	default:
		_ = guestproto.WriteJSON(st, guestproto.Response{Error: "unknown operation"})
	}
}

// diskBuild reads the layers and writes the hex SHA-256 of all their bytes
// at the start of the disk, as a stand-in for the file system.
func (g *fakeGuest) diskBuild(req guestproto.Request, st net.Conn) {
	if !g.build {
		_ = guestproto.WriteJSON(st, guestproto.Response{Error: "not a builder VM"})
		return
	}
	_ = guestproto.WriteJSON(st, guestproto.Response{OK: true})
	var h hash.Hash = sha256.New()
	if g.mode == modeBuildEarly && len(req.Layers) > 1 {
		// A bad guest: it tells OK before it has all the layers, and then
		// reads no more.
		if _, err := io.CopyN(h, st, req.Layers[0].Size); err == nil {
			_ = guestproto.WriteJSON(st, guestproto.Response{OK: true})
		}
		return
	}
	for _, l := range req.Layers {
		if _, err := io.CopyN(h, st, l.Size); err != nil {
			_ = guestproto.WriteJSON(st, guestproto.Response{Error: "short layer: " + err.Error()})
			return
		}
	}
	if g.mode == modeBuildFail {
		_ = guestproto.WriteJSON(st, guestproto.Response{Error: "unpack: \x1b[2Jbad\x07 layer\u202e \x00end"})
		_, _ = io.Copy(io.Discard, st)
		return
	}
	f, err := os.OpenFile(g.disk, os.O_WRONLY, 0)
	if err == nil {
		_, err = f.WriteAt([]byte(hex.EncodeToString(h.Sum(nil))), 0)
		if cerr := f.Close(); err == nil {
			err = cerr
		}
	}
	if err != nil {
		_ = guestproto.WriteJSON(st, guestproto.Response{Error: err.Error()})
		return
	}
	_ = guestproto.WriteJSON(st, guestproto.Response{OK: true})
	_, _ = io.Copy(io.Discard, st)
}
