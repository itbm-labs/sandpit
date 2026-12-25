// Package vmmconf is the configuration file of the sandbox helper
// (vmm.json). The driver writes it, and the helper reads it. Config.Kind
// selects the helper:
//
//   - KindGVisor (or an empty Kind): "sandpit-vmm gvisor". The gVisor
//     driver (package backend/gvisor) writes the file.
//   - KindLibkrun: "sandpit-vmm krun", the helper of one libkrun microVM
//     on Linux. The file has a VM section (see VM).
//   - KindVZ: "sandpit-vmm vz", the helper of one Virtualization.framework
//     microVM on macOS. The file has a VM section with the guest kernel.
//   - KindOpenVMM: "sandpit-vmm openvmm", the helper of one OpenVMM microVM
//     on Windows. The file has a VM section with the guest kernel and the
//     path of openvmm.exe.
//
// The file names in the runtime folder of a sandbox are also here, so that
// the driver and the helper use the same names.
package vmmconf

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/itbm-labs/sandpit/internal/backend"
	"github.com/itbm-labs/sandpit/internal/backend/mountpoint"
	"github.com/itbm-labs/sandpit/internal/guestproto"
	"github.com/itbm-labs/sandpit/internal/nsexec"
	"github.com/itbm-labs/sandpit/internal/userns"
)

// Version is the version of the file format.
const Version = 1

// The environment protocol between the driver and sandpit-vmm. The driver
// sets EnvSync=1 when it gives the child a sync pipe on fd 3: the child
// waits for one byte with the value 1 on it before it does any work. The
// driver writes the byte after it wrote the user namespace maps. A child
// with no capabilities then executes itself again with EnvStage=2.
const (
	EnvSync  = nsexec.EnvSync
	EnvStage = nsexec.EnvStage
)

// EnvExitWithParent=1 tells a vz helper to stop its VM and end when the
// daemon ends. The macOS driver sets it for a builder VM: macOS has no
// parent death signal. It is in the environment and not on the command
// line, so that the command line of each helper stays "sandpit-vmm vz
// --config <vmm.json>".
const EnvExitWithParent = "SANDPIT_VMM_EXIT_WITH_PARENT"

// Names in the runtime folder of a sandbox (<runtime>/sb/<id>).
const (
	ConfigFile  = "vmm.json"
	LogFile     = "vmm.log"
	PIDFile     = "helper.pid"
	GuestPIDs   = "guest.pid"
	SocketFile  = "helper.sock"
	GuestDir    = "guest"
	AgentSocket = "agent.sock"
	RunscDir    = "runsc"
	BundleDir   = "bundle"
	RootfsDir   = "rootfs"
)

// Names in GuestDir of an OpenVMM microVM. openvmm.exe listens on them:
// ConsoleSocket is the guest console (--virtio-console listen=), and
// VsockSocket is the hybrid vsock socket (--virtio-vsock-path).
const (
	ConsoleSocket = "console.sock"
	VsockSocket   = "vsock.sock"
)

// Names in the data folder of a sandbox (<data>/sandboxes/<id>).
const (
	UpperDir      = "upper"
	WorkDir       = "work"
	DockerDir     = "docker"
	ShadowDir     = "shadow"
	GuestFilesDir = "guest-files"
	// LockFile is the lock of the running helper (LockData). It has the
	// PID of the helper.
	LockFile = "helper.lock"
)

// StageDir is the folder in the data folder with the stage mounts of a
// gVisor sandbox. StageDir/<i> is the mount point of the stage of Mounts[i]
// (Config.StagePath). It is not in the runtime folder, because the helper
// keeps its access to that folder after its jail.
const StageDir = "stage"

// ExitDiskFull is the exit code of a sandpit-vmm command that failed because
// the disk has no free space. The driver cannot see the kind of an error in
// the error text, and the user needs another hint for this one.
const ExitDiskFull = 5

// ReviewDir is the folder of the review overlay of a gVisor sandbox. In
// the data folder, ReviewDir/UpperDir is the upper layer and
// ReviewDir/WorkDir is the work folder of overlayfs. In the runtime folder,
// ReviewDir is the mount point of the merged view.
const ReviewDir = "review"

// PidsLimit is the process limit of a sandbox: the pids limit of runsc with
// root, and the TasksMax of the systemd scope of a rootless sandbox.
const PidsLimit = 4096

// Names in the guest-files folder.
const (
	GuestConfigFile = "config.json"
	CACertFile      = "ca.pem"
	ResolvConfFile  = "resolv.conf"
	HostsFile       = "hosts"
	InitMountPoint  = "bin/sandpit-init"
)

// ProbeResult is the output of "sandpit-vmm probe", one JSON object.
type ProbeResult struct {
	// Caps tells if the process has CAP_SYS_ADMIN in its namespace.
	Caps bool `json:"caps"`
	// TAP, Overlay, Mounts and Jail are error texts, or empty.
	TAP     string `json:"tap,omitempty"`
	Overlay string `json:"overlay,omitempty"`
	Mounts  string `json:"mounts,omitempty"`
	Jail    string `json:"jail,omitempty"`
	// LandlockABI is the Landlock ABI version of the kernel, 0 when the
	// kernel has no Landlock. With no Landlock, only seccomp restricts
	// the helper.
	LandlockABI int `json:"landlock_abi"`
}

// OK tells if all checks passed.
func (r ProbeResult) OK() bool {
	return r.Caps && r.TAP == "" && r.Overlay == "" && r.Mounts == "" && r.Jail == ""
}

// Runsc is the runsc part of the configuration.
type Runsc struct {
	// Path is the absolute path of the runsc binary.
	Path string `json:"path"`
	// Platform is the gVisor platform, for example "systrap".
	Platform string `json:"platform"`
	// ExtraFlags are added to the runsc command, before "run".
	ExtraFlags []string `json:"extra_flags,omitempty"`
}

// Config is the content of vmm.json.
type Config struct {
	Version   int    `json:"version"`
	SandboxID string `json:"sandbox_id"`
	// Hostname is the guest host name.
	Hostname string `json:"hostname"`
	// RuntimeDir is <runtime>/sb/<id>.
	RuntimeDir string `json:"runtime_dir"`
	// DataDir is <data>/sandboxes/<id>.
	DataDir string `json:"data_dir"`
	// LowerDirs are the folders of the template root file system, the lower
	// overlay layers. The lowest folder comes first.
	LowerDirs []string `json:"lower_dirs"`
	// InitPath is the host sandpit-init binary.
	InitPath string `json:"init_path"`
	Runsc    Runsc  `json:"runsc"`
	// Plan is the user namespace plan. Plan.Rootless tells the mode.
	Plan userns.Plan `json:"plan"`
	// Mounts are the workspace and the extra mounts, primary first.
	Mounts  []backend.Mount  `json:"mounts,omitempty"`
	Shadows []backend.Shadow `json:"shadows,omitempty"`
	Docker  bool             `json:"docker"`
	// Resources are the limits.
	Resources backend.Resources `json:"resources"`
	// NoCgroups tells runsc not to use cgroups, so that it applies no
	// limits. The rootless mode always works so. The driver sets it with
	// root when the cgroup v2 file system is not writable.
	NoCgroups bool `json:"no_cgroups,omitempty"`
	// Env is the image environment, KEY=VALUE.
	Env []string `json:"env,omitempty"`
	// AgentUID and AgentGID are the guest IDs of the agent user. The shadow
	// folders and the shadow files belong to this user.
	AgentUID int `json:"agent_uid"`
	AgentGID int `json:"agent_gid"`
	// MTU is the MTU of the guest link. 0 means netconf.MTU.
	MTU int `json:"mtu,omitempty"`
	// Kind is the kind of helper: KindGVisor, KindLibkrun, KindVZ or
	// KindOpenVMM. Empty means KindGVisor, so that an old vmm.json
	// stays valid.
	Kind string `json:"kind,omitempty"`
	// VM is the microVM of a KindLibkrun, KindVZ or KindOpenVMM helper. A
	// gVisor helper has no VM section.
	VM *VM `json:"vm,omitempty"`
	// Review is the review overlay of the workspace. Nil means no review
	// mode. Only a gVisor helper can have it. Mounts does not hold the
	// workspace of a sandbox in review mode.
	Review *Review `json:"review,omitempty"`
	// Backend is the backend name that a gVisor helper sends in its hello
	// (helperproto.Hello.Backend). Empty means no backend name, as for
	// the built-in gVisor driver. A driver plug-in that runs the gVisor
	// helper sets its plug-in name: 1 to 32 lower-case letters, digits
	// and "-", and the first character is a letter.
	Backend string `json:"backend,omitempty"`
}

// Review is the review overlay of a gVisor sandbox. The helper mounts an
// overlay with Lower as the lower layer and <data>/review/upper as the
// upper layer at <runtime>/review, and runsc binds that merged view at
// Target. The helper always mounts it with the "user.overlay." attributes
// (userxattr), also with root, so that the guest agent can read them.
type Review struct {
	// Lower is the host workspace, the lower layer. The guest cannot
	// write to it.
	Lower string `json:"lower"`
	// Target is the guest path of the merged view, normally the same path
	// as the workspace on the host.
	Target string `json:"target"`
}

// Path returns the name in the runtime folder.
func (c *Config) Path(name string) string { return filepath.Join(c.RuntimeDir, name) }

// DataPath returns the name in the data folder.
func (c *Config) DataPath(name string) string { return filepath.Join(c.DataDir, name) }

// ValidID tells if id is a sandbox ID: 12 lower-case hex digits.
func ValidID(id string) bool {
	if len(id) != 12 {
		return false
	}
	for _, c := range id {
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f') {
			return false
		}
	}
	return true
}

// StagePath returns the stage of Mounts[i], or "" when no shadow is in that
// mount. The stage is a shared mount of the source folder. The helper puts
// the shadows on it before runsc binds it, and the shadow keeper puts them
// there again when the host replaces their paths (internal/cover).
func (c *Config) StagePath(i int) string {
	for _, s := range c.Shadows {
		if c.ShadowMount(s.GuestPath) == i {
			return c.DataPath(filepath.Join(StageDir, strconv.Itoa(i)))
		}
	}
	return ""
}

// ShadowMount returns the index of the mount that the guest path p of a
// shadow is in, or -1. A shadow in the merged view of the review overlay
// has none: the overlay keeps a file while something is mounted on it, so a
// change of the host does not remove the mount.
func (c *Config) ShadowMount(p string) int {
	i := mountpoint.Find(c.Mounts, p)
	if r := c.Review; r != nil && strings.HasPrefix(p, r.Target+"/") && (i < 0 || len(r.Target) > len(c.Mounts[i].Destination)) {
		return -1
	}
	return i
}

func absClean(what, p string) error {
	if p == "" {
		return fmt.Errorf("%s is empty", what)
	}
	if !filepath.IsAbs(p) || filepath.Clean(p) != p {
		return fmt.Errorf("%s %q is not an absolute clean path", what, p)
	}
	return nil
}

// Validate checks the configuration. The checks depend on Kind.
func (c *Config) Validate() error {
	if c.Version != Version {
		return fmt.Errorf("vmm.json version %d, want %d", c.Version, Version)
	}
	if !ValidID(c.SandboxID) {
		return fmt.Errorf("bad sandbox ID %q", c.SandboxID)
	}
	if c.Review != nil && c.Kind != "" && c.Kind != KindGVisor {
		return fmt.Errorf("a %s helper has no review section", c.Kind)
	}
	switch c.Kind {
	case "", KindGVisor:
		return c.validateGVisor()
	case KindLibkrun:
		return c.validateLibkrun()
	case KindVZ:
		return c.validateVZ()
	case KindOpenVMM:
		return c.validateOpenVMM()
	default:
		return fmt.Errorf("unknown helper kind %q; use %q, %q, %q or %q", c.Kind, KindGVisor, KindLibkrun, KindVZ, KindOpenVMM)
	}
}

// validateGVisor checks the configuration of a gVisor helper.
func (c *Config) validateGVisor() error {
	if c.VM != nil {
		return errors.New("a gVisor helper has no vm section")
	}
	if c.Hostname == "" || len(c.Hostname) > 63 {
		return fmt.Errorf("bad host name %q", c.Hostname)
	}
	for _, p := range []struct{ what, path string }{
		{"runtime_dir", c.RuntimeDir}, {"data_dir", c.DataDir},
		{"init_path", c.InitPath}, {"runsc.path", c.Runsc.Path},
	} {
		if err := absClean(p.what, p.path); err != nil {
			return err
		}
	}
	if len(c.LowerDirs) == 0 || len(c.LowerDirs) > MaxLowerDirs {
		return fmt.Errorf("lower_dirs has %d folders; the limit is 1 to %d", len(c.LowerDirs), MaxLowerDirs)
	}
	for i, p := range c.LowerDirs {
		if err := absClean(fmt.Sprintf("lower_dirs[%d]", i), p); err != nil {
			return err
		}
	}
	// The overlay mount options cannot carry these characters.
	for _, p := range append([]string{c.DataDir}, c.LowerDirs...) {
		if strings.ContainsAny(p, ",:\\") {
			return fmt.Errorf("the path %q has a comma, a colon or a backslash; overlayfs cannot use it", p)
		}
	}
	if c.Runsc.Platform == "" {
		return errors.New("runsc.platform is empty")
	}
	for i, m := range c.Mounts {
		if err := absClean(fmt.Sprintf("mounts[%d].source", i), m.Source); err != nil {
			return err
		}
		if err := absClean(fmt.Sprintf("mounts[%d].destination", i), m.Destination); err != nil {
			return err
		}
		if m.Destination == "/" {
			return fmt.Errorf("mounts[%d]: the destination cannot be /", i)
		}
	}
	for i, s := range c.Shadows {
		if err := absClean(fmt.Sprintf("shadows[%d].guest_path", i), s.GuestPath); err != nil {
			return err
		}
		if err := absClean(fmt.Sprintf("shadows[%d].host_dir", i), s.HostDir); err != nil {
			return err
		}
		// The helper changes the owner of the shadow, so it must be in the
		// data folder of the sandbox.
		if !strings.HasPrefix(s.HostDir, c.DataDir+"/") {
			return fmt.Errorf("shadows[%d].host_dir %q is not inside the data folder", i, s.HostDir)
		}
	}
	if c.MTU != 0 && (c.MTU < 576 || c.MTU > 65535) {
		return fmt.Errorf("bad MTU %d", c.MTU)
	}
	if c.AgentUID < 0 || c.AgentGID < 0 {
		return errors.New("negative agent ID")
	}
	if c.Backend != "" && !validBackend(c.Backend) {
		return errors.New("bad backend name; use 1 to 32 lower-case letters, digits and \"-\", with a letter first")
	}
	return c.validateReview()
}

// validBackend accepts a backend name of a driver plug-in: 1 to 32
// lower-case letters, digits and "-", and the first character is a
// letter.
func validBackend(s string) bool {
	if s == "" || len(s) > 32 || s[0] < 'a' || s[0] > 'z' {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !(c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '-') {
			return false
		}
	}
	return true
}

// validateReview checks the review section of a gVisor helper.
func (c *Config) validateReview() error {
	r := c.Review
	if r == nil {
		return nil
	}
	if err := absClean("review.lower", r.Lower); err != nil {
		return err
	}
	if err := absClean("review.target", r.Target); err != nil {
		return err
	}
	if r.Lower == "/" {
		return errors.New("review.lower cannot be /")
	}
	if r.Target == "/" {
		return errors.New("review.target cannot be /")
	}
	if strings.ContainsRune(r.Lower, 0) || strings.ContainsRune(r.Target, 0) {
		return errors.New("a review path has a NUL byte")
	}
	if r.Target == guestproto.ReviewDir || strings.HasPrefix(r.Target, guestproto.ReviewDir+"/") ||
		strings.HasPrefix(guestproto.ReviewDir, r.Target+"/") {
		return fmt.Errorf("review.target %q covers the review folder %s of the guest", r.Target, guestproto.ReviewDir)
	}
	for i, m := range c.Mounts {
		if m.Destination == r.Target {
			return fmt.Errorf("mounts[%d] has the guest path of the review overlay %s", i, r.Target)
		}
		if m.Review {
			return fmt.Errorf("mounts[%d] is a review mount; the review section takes its place", i)
		}
	}
	return nil
}

// Load reads and checks a configuration file.
func Load(path string) (*Config, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	c, err := parse(data)
	if err == nil {
		err = c.Validate()
	}
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", path, err)
	}
	return c, nil
}

// parse reads a configuration, and does not check it.
//
// After an update of Sandpit, the daemon of the version before runs until
// the user starts it again. It starts the new helper, but it writes the one
// folder of the template as lower_dir. So parse reads that key too.
func parse(data []byte) (*Config, error) {
	var f struct {
		Config
		LowerDir string `json:"lower_dir"`
	}
	if err := json.Unmarshal(data, &f); err != nil {
		return nil, err
	}
	c := &f.Config
	if len(c.LowerDirs) == 0 && f.LowerDir != "" {
		c.LowerDirs = []string{f.LowerDir}
	}
	return c, nil
}

// Write checks c and writes it to path with mode 0600. It replaces the file
// in one step.
func (c *Config) Write(path string) error {
	if err := c.Validate(); err != nil {
		return err
	}
	data, err := json.MarshalIndent(c, "", "  ")
	if err != nil {
		return err
	}
	return WriteFileAtomic(path, append(data, '\n'), 0o600)
}

// WriteFileAtomic writes data to a temporary file in the same folder and
// renames it to path.
func WriteFileAtomic(path string, data []byte, mode os.FileMode) error {
	f, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+".tmp*")
	if err != nil {
		return err
	}
	tmp := f.Name()
	if _, err := f.Write(data); err != nil {
		f.Close()
		os.Remove(tmp)
		return err
	}
	if err := f.Chmod(mode); err != nil {
		f.Close()
		os.Remove(tmp)
		return err
	}
	if err := f.Close(); err != nil {
		os.Remove(tmp)
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		os.Remove(tmp)
		return err
	}
	return nil
}
