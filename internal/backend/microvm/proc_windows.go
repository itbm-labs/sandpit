package microvm

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"

	"github.com/itbm-labs/sandpit/internal/backend/helperproc"
	"github.com/itbm-labs/sandpit/internal/vmm/vmmconf"
	"github.com/itbm-labs/sandpit/internal/winjail"
)

// On Windows, the VMM is OpenVMM on the Windows Hypervisor Platform (WHP).
// The helper is "sandpit-vmm openvmm --config vmm.json" (package
// vmm/openvmm), and it starts openvmm.exe as its child process. The driver
// starts the helper with winjail.Start:
//
//   - The token of the helper is a restricted token with no privileges and
//     no Administrators group.
//   - The helper is in a new job object. The job limits the memory (the
//     guest memory and winjail.MemoryHeadroom) and the number of processes
//     (the helper and openvmm.exe), and it ends all its processes when it
//     closes.
//   - The helper of a sandbox gets the only handle to its job, so it runs
//     on when the daemon stops, and openvmm.exe ends with the helper. The
//     daemon keeps the job of a builder VM, so a builder VM ends with the
//     daemon.
//   - With the setting microvm.windows_appcontainer, the helper of a
//     sandbox also runs in an AppContainer with no capabilities (see
//     prepareJail).
//
// The helper gets no variable from the environment of the daemon: winjail
// gives it only SYSTEMROOT and the value of its job handle.

// helperKind is the kind of helper of this driver on Windows: the Backend
// of its hello, and the Kind of its vmm.json.
const helperKind = vmmconf.KindOpenVMM

// backendName is the backend name of the driver on Windows.
const backendName = NameOpenVMM

// helperCommand is the subcommand of sandpit-vmm that runs the helper of
// one microVM.
const helperCommand = "openvmm"

// vmmProgram is the file name of the sandpit-vmm binary.
const vmmProgram = "sandpit-vmm.exe"

// Names in <LibDir>\guest\<arch>: the uncompressed guest kernel of each
// architecture.
const (
	kernelAMD64 = "vmlinux"
	kernelARM64 = "Image"
)

// openVMMProgram is the file name of the OpenVMM program.
const openVMMProgram = "openvmm.exe"

// startHelperProcess starts sandpit-vmm with args in a new jail (see the
// comment at the top of this file). The output goes to logf. With build,
// the helper is a builder VM: the daemon keeps its job, so the helper ends
// with the daemon.
func startHelperProcess(vmmPath string, args []string, logf *os.File, build bool, jail helperJail) (helperProc, error) {
	p, err := winjail.Start(winjail.Config{
		Exe:          vmmPath,
		Args:         args,
		Stdout:       logf,
		Stderr:       logf,
		MemoryLimit:  winjail.JobMemory(uint64(max(jail.memoryMiB, 0)) << 20),
		KillOnClose:  true,
		PassJob:      !build,
		AppContainer: jail.appContainer,
	})
	if err != nil {
		return helperProc{}, err
	}
	return helperProc{pid: p.Pid(), wait: p.Wait}, nil
}

// probeMemoryMiB is the guest memory of the test VM of the probe. The job
// of the probe gets this memory and winjail.MemoryHeadroom.
const probeMemoryMiB = 512

// runHelperCommand runs a short sandpit-vmm command (the probe) in a jail
// as startHelperProcess does, with the AppContainer profile appContainer
// when it is not empty. The daemon keeps the job, so the command and its
// children end with the daemon. It returns the standard output. It keeps
// at most 1 MiB of the output and 64 KiB of the error output. It ends the
// job when ctx ends.
func runHelperCommand(ctx context.Context, vmmPath, appContainer string, args ...string) ([]byte, error) {
	outR, outW, err := os.Pipe()
	if err != nil {
		return nil, err
	}
	errR, errW, err := os.Pipe()
	if err != nil {
		outR.Close()
		outW.Close()
		return nil, err
	}
	p, err := winjail.Start(winjail.Config{
		Exe:          vmmPath,
		Args:         args,
		Stdout:       outW,
		Stderr:       errW,
		MemoryLimit:  winjail.JobMemory(probeMemoryMiB << 20),
		KillOnClose:  true,
		AppContainer: appContainer,
	})
	// The process has its own copies of the write ends. When all
	// processes of the job end, the reads below end.
	outW.Close()
	errW.Close()
	if err != nil {
		outR.Close()
		errR.Close()
		return nil, err
	}
	var stdout, stderr bytes.Buffer
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		_, _ = io.Copy(&limitedBuffer{buf: &stdout, max: 1 << 20}, outR)
	}()
	go func() {
		defer wg.Done()
		_, _ = io.Copy(&limitedBuffer{buf: &stderr, max: 64 << 10}, errR)
	}()
	done := make(chan error, 1)
	go func() { done <- p.Wait() }()
	select {
	case err = <-done:
	case <-ctx.Done():
		// The daemon holds the job, so Kill ends all processes of the job.
		_ = p.Kill()
		<-done
		wg.Wait()
		outR.Close()
		errR.Close()
		return nil, ctx.Err()
	}
	wg.Wait()
	outR.Close()
	errR.Close()
	if err != nil {
		if msg := cleanText(strings.TrimSpace(stderr.String()), maxGuestText); msg != "" {
			return nil, fmt.Errorf("sandpit-vmm %s: %w: %s", args[0], err, msg)
		}
		return nil, fmt.Errorf("sandpit-vmm %s: %w", args[0], err)
	}
	return stdout.Bytes(), nil
}

// limitedBuffer keeps the first max bytes.
type limitedBuffer struct {
	buf *bytes.Buffer
	max int
}

func (l *limitedBuffer) Write(p []byte) (int, error) {
	if room := l.max - l.buf.Len(); room > 0 {
		l.buf.Write(p[:min(len(p), room)])
	}
	return len(p), nil
}

// isHelper tells if pid is a running "sandpit-vmm openvmm --config cfg"
// (see winjail.IsHelper).
func isHelper(pid int, cfg string) bool {
	return winjail.IsHelper(pid, winjail.HelperProgram, helperCommand, cfg)
}

// helperRunDir returns run, the runtime folder of sandbox id, when pid is
// its running helper, else "".
func helperRunDir(pid int, _, run string) string {
	if !isHelper(pid, filepath.Join(run, vmmconf.ConfigFile)) {
		return ""
	}
	return run
}

// dialSocket connects to the Unix socket p. It refuses a reparse point at
// p, and a peer of another user.
func dialSocket(ctx context.Context, p string) (net.Conn, error) {
	return helperproc.DialUnixNoFollow(ctx, p)
}

// killHelper ends the helper pid when its program is sandpit-vmm.exe. The
// job of the helper then closes, and Windows ends openvmm.exe too.
func killHelper(pid int) {
	if pid <= 0 {
		return
	}
	_ = winjail.Terminate(pid)
}

// initDir is the last folder in which findTools looks for sandpit-init:
// <LibDir>\guest\<arch>, with the guest tools of the release.
func (d *driver) initDir() string { return filepath.Join(d.libDir(), "guest", runtime.GOARCH) }

// setVMM sets openvmm.exe and the guest kernel in vm.
func (d *driver) setVMM(vm *vmmconf.VM) error {
	exe, err := d.findOpenVMM()
	if err != nil {
		return err
	}
	k, err := d.findKernel()
	if err != nil {
		return err
	}
	vm.OpenVMM, vm.Kernel = exe, k
	return nil
}

// findOpenVMM finds openvmm.exe: the setting microvm.openvmm_path, else
// the folder of the daemon, PATH and LibDir. It returns the real path.
func (d *driver) findOpenVMM() (string, error) {
	if p := d.settings().MicroVM.OpenVMMPath; p != "" {
		real, err := realExecutable(p)
		if err != nil {
			return "", fmt.Errorf("%s at %s (the setting microvm.openvmm_path): %w", openVMMProgram, p, err)
		}
		return real, nil
	}
	p, err := findBinary(openVMMProgram, "", d.libDir())
	if err != nil {
		return "", fmt.Errorf("%w; install the complete Sandpit release, or set microvm.openvmm_path", err)
	}
	return p, nil
}

// kernelName returns the name of the guest kernel of the host
// architecture in <LibDir>\guest\<arch>.
func kernelName() string {
	if runtime.GOARCH == "arm64" {
		return kernelARM64
	}
	return kernelAMD64
}

// findKernel finds the guest kernel: the setting microvm.kernel_path, else
// <LibDir>\guest\<arch>\vmlinux (x64) or Image (Arm64). It returns the real
// path.
func (d *driver) findKernel() (string, error) {
	return findLib("the guest kernel ("+kernelName()+")", d.settings().MicroVM.KernelPath,
		filepath.Join(d.initDir(), kernelName()), "microvm.kernel_path")
}

// findLib returns the real path of the file of the setting, else of the
// default file def.
func findLib(what, setting, def, key string) (string, error) {
	p := setting
	if p == "" {
		p = def
	}
	real, err := realFile(p)
	switch {
	case err == nil:
		return real, nil
	case setting != "":
		return "", fmt.Errorf("%s at %s (the setting %s): %w", what, setting, key, err)
	default:
		return "", fmt.Errorf("%s is not installed: %w; install the complete Sandpit release, or set %s", what, err, key)
	}
}

// AppContainer mode.
//
// With the setting microvm.windows_appcontainer, the helper of a sandbox
// and openvmm.exe also run in the AppContainer profile of the sandbox
// (winjail.ProfileName), with no capabilities. An AppContainer process can
// open only the files that give access to its SID or to all application
// packages. So before each start, prepareJail gives the SID access to the
// files of the VM: the runtime folder, the boot share, the disks (the base
// disk read-only) and the host folders of the shares. The release files
// (sandpit-vmm.exe, openvmm.exe, the guest kernel and sandpit-init) must be
// in a folder that all application packages can read, for example the
// Program Files folder of the installer. The builder VM gets no
// AppContainer.
//
// prepareJail records the profile and each path in appContainerFile in
// the data folder of the sandbox. The helper cannot write to the data
// folder itself. Remove takes back the grants of the record and removes
// the profile.

// appContainerFile is the record of the AppContainer grants of a sandbox,
// in its data folder.
const appContainerFile = "appcontainer.json"

// maxAppContainerFile limits the record that removeJail reads.
const maxAppContainerFile = 1 << 20

// aclMu lets only one change of an access list run at a time: two grants
// to the same workspace must not overwrite each other.
var aclMu sync.Mutex

// jailRecord is the content of appContainerFile.
type jailRecord struct {
	Profile string   `json:"profile"`
	SID     string   `json:"sid"`
	Paths   []string `json:"paths"`
}

// grant is one access of the AppContainer of a sandbox.
type grant struct {
	path  string
	write bool
}

// prepareJail returns the jail settings of the helper of the sandbox id
// with the data folder data, the runtime folder run and the VM vm. In
// AppContainer mode, it makes the profile of the sandbox and gives its SID
// access to the files of the VM.
func (d *driver) prepareJail(id, data, run string, vm *vmmconf.VM) (helperJail, error) {
	j := helperJail{memoryMiB: vm.MemoryMiB}
	if !d.settings().WindowsAppContainerEnabled() {
		return j, nil
	}
	name, err := winjail.ProfileName(id)
	if err != nil {
		return j, err
	}
	sid, err := winjail.EnsureProfile(name)
	if err != nil {
		return j, err
	}
	grants := []grant{{run, true}, {vm.BootDir, true}}
	for _, disk := range vm.Disks {
		grants = append(grants, grant{disk.Path, !disk.ReadOnly})
	}
	for _, s := range vm.Shares {
		grants = append(grants, grant{s.Path, !s.ReadOnly})
	}
	aclMu.Lock()
	defer aclMu.Unlock()
	// Record the paths first, so that Remove takes back a grant also
	// when a later grant fails.
	rec, err := readJailRecord(data)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return j, err
	}
	if rec.Profile != name || rec.SID != sid {
		rec = jailRecord{Profile: name, SID: sid, Paths: rec.Paths}
	}
	for _, g := range grants {
		if !slices.Contains(rec.Paths, g.path) {
			rec.Paths = append(rec.Paths, g.path)
		}
	}
	if err := writeJailRecord(data, rec); err != nil {
		return j, err
	}
	for _, g := range grants {
		if err := winjail.Grant(g.path, sid, g.write); err != nil {
			return j, fmt.Errorf("give the AppContainer of the sandbox access to %s: %w", g.path, err)
		}
	}
	j.appContainer = name
	return j, nil
}

// appContainerSIDPrefix starts each AppContainer SID.
const appContainerSIDPrefix = "S-1-15-2-"

// removeJail takes back the AppContainer grants of the sandbox id with the
// data folder data, and removes its profile. A sandbox with no record
// never got a grant. A start can make the profile and fail before it
// writes the record, so in AppContainer mode removeJail also removes the
// profile of a sandbox with no record. A grant that cannot be taken back
// only gives a warning: the files of the sandbox go away, and the profile
// SID then belongs to no process.
//
// removeJail takes back only the grants of an AppContainer SID. With no
// AppContainer, the helper can write the record, and a record with the
// user SID must not take the access of the user away.
func (d *driver) removeJail(id, data string) error {
	aclMu.Lock()
	defer aclMu.Unlock()
	name, err := winjail.ProfileName(id)
	if err != nil {
		return err
	}
	rec, err := readJailRecord(data)
	if errors.Is(err, fs.ErrNotExist) {
		if !d.settings().WindowsAppContainerEnabled() {
			return nil
		}
		return winjail.DeleteProfile(name)
	}
	switch {
	case err != nil:
		d.log.Warn("cannot read the AppContainer record of the sandbox; its grants stay", "sandbox", id, "err", err)
	case rec.Profile != name || !strings.HasPrefix(rec.SID, appContainerSIDPrefix):
		d.log.Warn("the AppContainer record of the sandbox is not valid; its grants stay", "sandbox", id)
	default:
		for _, p := range rec.Paths {
			if !filepath.IsAbs(p) {
				continue
			}
			if err := winjail.Revoke(p, rec.SID); err != nil && !errors.Is(err, fs.ErrNotExist) {
				d.log.Warn("cannot take back an AppContainer grant", "sandbox", id, "path", p, "err", err)
			}
		}
	}
	if err := winjail.DeleteProfile(name); err != nil {
		return err
	}
	// Remove then removes the data folder with the record.
	return nil
}

// readJailRecord reads appContainerFile in the data folder data.
func readJailRecord(data string) (jailRecord, error) {
	var rec jailRecord
	f, err := openNoFollow(filepath.Join(data, appContainerFile))
	if err != nil {
		return rec, err
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, maxAppContainerFile+1))
	if err != nil {
		return rec, err
	}
	if len(b) > maxAppContainerFile {
		return rec, fmt.Errorf("%s is larger than %d bytes", appContainerFile, maxAppContainerFile)
	}
	if err := json.Unmarshal(b, &rec); err != nil {
		return jailRecord{}, fmt.Errorf("%s is not valid: %w", appContainerFile, err)
	}
	return rec, nil
}

// writeJailRecord writes appContainerFile in the data folder data in one
// step.
func writeJailRecord(data string, rec jailRecord) error {
	b, err := json.MarshalIndent(rec, "", "  ")
	if err != nil {
		return err
	}
	return vmmconf.WriteFileAtomic(filepath.Join(data, appContainerFile), append(b, '\n'), 0o600)
}
