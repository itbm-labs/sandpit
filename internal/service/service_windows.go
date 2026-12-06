package service

import (
	"errors"
	"os/exec"
	"path/filepath"
	"syscall"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
)

// newPlatform returns the Manager of the start-up entry in the HKCU Run
// key. A scheduled task is not used: Task Scheduler can run a task in a
// job object that ends its child processes when the task ends, and the
// sandbox helpers must keep running when the daemon stops.
func newPlatform(o Options) (Manager, error) {
	return &startupManager{o: o, store: registryStore{}, spawn: startCmd}, nil
}

// detachAttempts returns the ways to start sandpitd away from the caller,
// in order. The first one also leaves the job object of the caller (a
// terminal can end its job, and all processes in it, when it closes). A
// job that does not allow this refuses the first attempt, so the second
// one starts the daemon in the job.
func detachAttempts() []func(*exec.Cmd) {
	const flags = windows.CREATE_NEW_PROCESS_GROUP | windows.DETACHED_PROCESS
	return []func(*exec.Cmd){
		func(c *exec.Cmd) {
			c.SysProcAttr = &syscall.SysProcAttr{CreationFlags: flags | windows.CREATE_BREAKAWAY_FROM_JOB, HideWindow: true}
		},
		func(c *exec.Cmd) {
			c.SysProcAttr = &syscall.SysProcAttr{CreationFlags: flags, HideWindow: true}
		},
	}
}

// rootDir is the working folder of a daemon that Start runs: the root of
// the drive of sandpitd.exe. A working folder in the install folder would
// keep an update from removing that folder.
func rootDir(daemonPath string) string {
	if v := filepath.VolumeName(daemonPath); v != "" {
		return v + `\`
	}
	return `C:\`
}

// systemAccount tells if the process runs as LocalSystem, LocalService or
// NetworkService. An installer that runs as LocalSystem must not write
// the start-up entry: its HKCU is not the hive of the user.
func systemAccount() bool {
	u, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		return false
	}
	for _, t := range []windows.WELL_KNOWN_SID_TYPE{windows.WinLocalSystemSid, windows.WinLocalServiceSid, windows.WinNetworkServiceSid} {
		if u.User.Sid.IsWellKnown(t) {
			return true
		}
	}
	return false
}

// maxStartupValue is the most bytes of a Run value that Status reads.
const maxStartupValue = 32 << 10

// registryStore is the startupStore of the registry of the user.
type registryStore struct{}

func (registryStore) Get(name string) (string, bool, error) {
	k, err := registry.OpenKey(registry.CURRENT_USER, startupRunKey, registry.QUERY_VALUE)
	if errors.Is(err, registry.ErrNotExist) {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	defer k.Close()
	n, _, err := k.GetValue(name, nil)
	if errors.Is(err, registry.ErrNotExist) {
		return "", false, nil
	}
	if err != nil && !errors.Is(err, windows.ERROR_MORE_DATA) {
		return "", false, err
	}
	if n > maxStartupValue {
		return "", true, errors.New("the start-up entry is too large")
	}
	v, _, err := k.GetStringValue(name)
	if errors.Is(err, registry.ErrNotExist) {
		return "", false, nil
	}
	if err != nil {
		return "", true, err
	}
	return v, true, nil
}

func (registryStore) Set(name, value string) error {
	k, _, err := registry.CreateKey(registry.CURRENT_USER, startupRunKey, registry.SET_VALUE)
	if err != nil {
		return err
	}
	defer k.Close()
	return k.SetStringValue(name, value)
}

func (registryStore) Delete(name string) error { return deleteValue(startupRunKey, name) }

func (registryStore) Disabled(name string) (bool, error) {
	k, err := registry.OpenKey(registry.CURRENT_USER, startupApprovedKey, registry.QUERY_VALUE)
	if errors.Is(err, registry.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	defer k.Close()
	buf := make([]byte, 64)
	n, typ, err := k.GetValue(name, buf)
	if errors.Is(err, registry.ErrNotExist) {
		return false, nil
	}
	if errors.Is(err, windows.ERROR_MORE_DATA) {
		// Windows writes 12 bytes. Ignore a value of another form.
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if typ != registry.BINARY || n == 0 || n > len(buf) {
		return false, nil
	}
	return startupApprovedDisabled(buf[:n]), nil
}

func (registryStore) ClearDisabled(name string) error { return deleteValue(startupApprovedKey, name) }

// deleteValue removes a value of a key of HKCU. A missing key or value is
// not an error.
func deleteValue(key, name string) error {
	k, err := registry.OpenKey(registry.CURRENT_USER, key, registry.SET_VALUE)
	if errors.Is(err, registry.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	defer k.Close()
	if err := k.DeleteValue(name); err != nil && !errors.Is(err, registry.ErrNotExist) {
		return err
	}
	return nil
}
