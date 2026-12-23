package daemon

import (
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"unsafe"

	"golang.org/x/sys/windows"

	"github.com/itbm-labs/sandpit/internal/backend"
	"github.com/itbm-labs/sandpit/internal/backend/microvm"
	"github.com/itbm-labs/sandpit/internal/config"
	"github.com/itbm-labs/sandpit/internal/paths"
)

// errNoBackend is the error of a template unpack with no backend. On
// Windows, the openvmm backend starts each sandbox from a base disk, so
// the daemon never unpacks the layers of a template on the host.
var errNoBackend = errors.New("no sandbox backend on this host unpacks templates; the openvmm backend uses base disks that a builder VM makes")

// makeDrivers returns the backends of this OS: openvmm (OpenVMM on the
// Windows Hypervisor Platform) on Windows. gVisor and libkrun need Linux,
// and vz needs macOS. The daemon has the driver also when the backend does
// not work on the host. The check of the driver tells why.
//
// Before the driver can start a helper, makeDrivers closes the daemon
// process to the jailed helpers (see denyRestricted).
func makeDrivers(p paths.Paths, settings func() config.Settings, log *slog.Logger) (map[string]backend.Driver, error) {
	if err := denyRestricted(); err != nil {
		log.Warn("cannot stop the jailed helpers from opening the daemon process", "err", err)
	}
	var libDir string
	if exe, err := os.Executable(); err == nil {
		libDir = releaseLibDir(exe)
	}
	v, err := microvm.New(microvm.Options{Paths: p, Settings: settings, Logger: log, LibDir: libDir})
	if err != nil {
		return nil, fmt.Errorf("make the openvmm backend: %w", err)
	}
	return map[string]backend.Driver{microvm.NameOpenVMM: v}, nil
}

// releaseKernelName returns the name of the guest kernel of the host
// architecture in <lib>\guest\<arch>: vmlinux on x64, Image on Arm64.
func releaseKernelName() string {
	if runtime.GOARCH == "arm64" {
		return "Image"
	}
	return "vmlinux"
}

// releaseLibDir returns the folder of the guest files of the openvmm
// backend (guest\<arch>\vmlinux or Image, sandpit-init and mke2fs). The
// installer puts the programs in <prefix>\bin and these files in
// <prefix>\lib. releaseLibDir tries these folders, in this order:
//
//   - ..\lib from the folder of exe (the installer);
//   - lib in the folder of exe (a release archive);
//   - the folder of exe.
//
// It returns the first folder that has the guest kernel as a regular file.
// When no folder has it, it returns ..\lib from the folder of exe, where
// the check of the driver then finds no kernel.
func releaseLibDir(exe string) string {
	dir := filepath.Dir(exe)
	installer := filepath.Clean(filepath.Join(dir, "..", "lib"))
	for _, d := range []string{installer, filepath.Join(dir, "lib"), dir} {
		k := filepath.Join(d, "guest", runtime.GOARCH, releaseKernelName())
		if fi, err := os.Stat(k); err == nil && fi.Mode().IsRegular() {
			return filepath.Clean(d)
		}
	}
	return installer
}

// restrictedAccess is the access that denyRestricted denies: all standard
// and specific access rights of a process or a thread.
const restrictedAccess = windows.STANDARD_RIGHTS_ALL | windows.SPECIFIC_RIGHTS_ALL

// maxTokenDACL limits the default access list of the token that
// denyRestricted reads.
const maxTokenDACL = 64 << 10

// tokenDefaultDACL is TOKEN_DEFAULT_DACL.
type tokenDefaultDACL struct {
	DefaultDacl *windows.ACL
}

// denyRestricted adds an entry that denies all access to RESTRICTED
// (S-1-5-12) to these access lists:
//
//   - the default access list of the daemon token, which Windows gives to
//     each new thread of the daemon;
//   - the access list of the daemon process;
//   - the access list of each thread of the daemon that runs now.
//
// The token of a helper (package winjail) has the user SID and RESTRICTED
// as restricting SIDs. With no AppContainer, the user SID alone would give
// the helper full access to the daemon process and its threads at the
// same integrity level. So a guest that takes over openvmm.exe could
// change the memory of the daemon. Windows checks the access of a
// restricted token a second time against its restricting SIDs, and the
// deny entry for RESTRICTED stops that second check. A token with no
// restrictions never has RESTRICTED, so the entry does not change the
// access of the daemon, the CLI or other programs of the user.
func denyRestricted() error {
	sid, err := windows.CreateWellKnownSid(windows.WinRestrictedCodeSid)
	if err != nil {
		return fmt.Errorf("make the SID of RESTRICTED: %w", err)
	}
	deny := []windows.EXPLICIT_ACCESS{{
		AccessPermissions: restrictedAccess,
		AccessMode:        windows.DENY_ACCESS,
		Inheritance:       windows.NO_INHERITANCE,
		Trustee: windows.TRUSTEE{
			TrusteeForm:  windows.TRUSTEE_IS_SID,
			TrusteeType:  windows.TRUSTEE_IS_WELL_KNOWN_GROUP,
			TrusteeValue: windows.TrusteeValueFromSID(sid),
		},
	}}
	defer runtime.KeepAlive(sid)
	// The default access list comes first, so that each thread that
	// starts after the snapshot below also gets the entry.
	if err := denyInDefaultDACL(deny); err != nil {
		return fmt.Errorf("the default access list of the daemon token: %w", err)
	}
	if err := denyOnObject(windows.CurrentProcess(), deny); err != nil {
		return fmt.Errorf("the daemon process: %w", err)
	}
	return denyOnThreads(deny)
}

// denyInDefaultDACL adds the entries deny to the default access list of
// the token of the daemon. A token with no default access list gives new
// objects no access list at all, and a list with only deny entries would
// lock out the user, so denyInDefaultDACL then returns an error.
func denyInDefaultDACL(deny []windows.EXPLICIT_ACCESS) error {
	var tok windows.Token
	if err := windows.OpenProcessToken(windows.CurrentProcess(), windows.TOKEN_QUERY|windows.TOKEN_ADJUST_DEFAULT, &tok); err != nil {
		return err
	}
	defer tok.Close()
	var n uint32
	err := windows.GetTokenInformation(tok, windows.TokenDefaultDacl, nil, 0, &n)
	switch {
	case err != nil && !errors.Is(err, windows.ERROR_INSUFFICIENT_BUFFER):
		return err
	case n < uint32(unsafe.Sizeof(tokenDefaultDACL{})) || n > maxTokenDACL:
		return fmt.Errorf("the token gave a default access list of %d bytes", n)
	}
	// A slice of words, so that the pointer in the buffer is aligned.
	words := make([]uint64, (n+7)/8)
	buf := (*byte)(unsafe.Pointer(&words[0]))
	if err := windows.GetTokenInformation(tok, windows.TokenDefaultDacl, buf, uint32(len(words)*8), &n); err != nil {
		return err
	}
	old := (*tokenDefaultDACL)(unsafe.Pointer(buf)).DefaultDacl
	if old == nil {
		return errors.New("the token has no default access list")
	}
	acl, err := windows.ACLFromEntries(deny, old)
	runtime.KeepAlive(words)
	if err != nil {
		return err
	}
	set := tokenDefaultDACL{DefaultDacl: acl}
	err = windows.SetTokenInformation(tok, windows.TokenDefaultDacl, (*byte)(unsafe.Pointer(&set)), uint32(unsafe.Sizeof(set)))
	runtime.KeepAlive(acl)
	return err
}

// denyOnObject adds the entries deny to the access list of the process
// or thread h. h needs READ_CONTROL and WRITE_DAC access. An object with
// no access list (a NULL DACL) is an error, because a list with only deny
// entries would lock out the user.
func denyOnObject(h windows.Handle, deny []windows.EXPLICIT_ACCESS) error {
	sd, err := windows.GetSecurityInfo(h, windows.SE_KERNEL_OBJECT, windows.DACL_SECURITY_INFORMATION)
	if err != nil {
		return err
	}
	old, _, err := sd.DACL()
	switch {
	case errors.Is(err, windows.ERROR_OBJECT_NOT_FOUND) || err == nil && old == nil:
		return errors.New("the object has no access list")
	case err != nil:
		return err
	}
	acl, err := windows.ACLFromEntries(deny, old)
	runtime.KeepAlive(sd)
	if err != nil {
		return err
	}
	err = windows.SetSecurityInfo(h, windows.SE_KERNEL_OBJECT, windows.DACL_SECURITY_INFORMATION, nil, nil, acl, nil)
	runtime.KeepAlive(acl)
	return err
}

// denyOnThreads adds the entries deny to the access list of each thread
// of the daemon that runs now. A thread that ends during the walk is no
// error.
func denyOnThreads(deny []windows.EXPLICIT_ACCESS) error {
	snap, err := windows.CreateToolhelp32Snapshot(windows.TH32CS_SNAPTHREAD, 0)
	if err != nil {
		return fmt.Errorf("list the threads of the daemon: %w", err)
	}
	defer windows.CloseHandle(snap)
	pid := windows.GetCurrentProcessId()
	te := windows.ThreadEntry32{Size: uint32(unsafe.Sizeof(windows.ThreadEntry32{}))}
	for err = windows.Thread32First(snap, &te); err == nil; err = windows.Thread32Next(snap, &te) {
		if te.OwnerProcessID != pid {
			continue
		}
		h, err := windows.OpenThread(windows.READ_CONTROL|windows.WRITE_DAC, false, te.ThreadID)
		if err != nil {
			// The thread ended after the snapshot.
			continue
		}
		err = denyOnObject(h, deny)
		windows.CloseHandle(h)
		if err != nil {
			return fmt.Errorf("thread %d: %w", te.ThreadID, err)
		}
	}
	if !errors.Is(err, windows.ERROR_NO_MORE_FILES) {
		return fmt.Errorf("list the threads of the daemon: %w", err)
	}
	return nil
}
