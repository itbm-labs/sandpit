package gvisor

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"time"

	"golang.org/x/sys/unix"

	"github.com/itbm-labs/sandpit/internal/vmm/vmmconf"
)

// cgroupRemoveWait is how long removeCgroups waits for the processes of a
// killed sandbox to leave its cgroups. A variable, so that tests can change
// it.
var cgroupRemoveWait = 2 * time.Second

// sandboxCgroups returns the cgroup folders that runsc makes for sandbox id
// when the daemon runs as root (spec.go: cgroupsPath /sandpit/<id>): one in
// the cgroup v2 tree, or one in each cgroup v1 hierarchy.
func sandboxCgroups(id string) []string {
	var st unix.Statfs_t
	if unix.Statfs(cgroupRoot, &st) == nil && st.Type == unix.CGROUP2_SUPER_MAGIC {
		return []string{filepath.Join(cgroupRoot, "sandpit", id)}
	}
	entries, err := os.ReadDir(cgroupRoot)
	if err != nil {
		return nil
	}
	var out []string
	for _, e := range entries {
		// A link such as cpu -> cpu,cpuacct names a hierarchy that is
		// in the list already.
		if !e.IsDir() {
			continue
		}
		out = append(out, filepath.Join(cgroupRoot, e.Name(), "sandpit", id))
	}
	return out
}

// removeCgroups removes the cgroups of sandbox id that runsc made with
// root. runsc removes them when it stops cleanly, but not when it is
// killed, and it does not take over a cgroup that exists when it starts:
// such a cgroup would stay until the next boot. removeCgroups uses rmdir
// only, which removes an empty cgroup and nothing else; it waits a moment
// for the processes of a killed sandbox to leave. It is a no-op for a
// sandbox that has no cgroups.
func removeCgroups(id string) {
	if !vmmconf.ValidID(id) {
		return
	}
	deadline := time.Now().Add(cgroupRemoveWait)
	for _, dir := range sandboxCgroups(id) {
		for {
			err := unix.Rmdir(dir)
			if err == nil || errors.Is(err, fs.ErrNotExist) || !errors.Is(err, unix.EBUSY) || time.Now().After(deadline) {
				break
			}
			time.Sleep(50 * time.Millisecond)
		}
	}
}

// cleanupCgroups removes the cgroups of sandbox id when the daemon runs as
// root. With no root, runsc makes no cgroups (--ignore-cgroups), and the
// systemd user manager removes the scope of the sandbox.
func cleanupCgroups(id string) {
	if os.Geteuid() == 0 {
		removeCgroups(id)
	}
}
