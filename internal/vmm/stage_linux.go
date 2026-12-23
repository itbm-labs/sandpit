package vmm

import (
	"errors"
	"os"
	"strings"
	"syscall"

	"golang.org/x/sys/unix"

	"github.com/itbm-labs/sandpit/internal/vmm/vmmconf"
)

// The environment protocol between the driver and the helper (see
// package vmmconf).
const (
	EnvSync  = vmmconf.EnvSync
	EnvStage = vmmconf.EnvStage
	syncFD   = 3
)

// enterNamespace finishes the start in new namespaces. It waits for the
// one-byte signal of the driver on fd 3; the driver sends it after it wrote
// the user namespace maps. A process that was not mapped when it executed
// has no capabilities; it executes itself again, and the new process is
// root in the namespace with full capabilities.
//
// Without EnvSync, enterNamespace does nothing.
func enterNamespace() error {
	if os.Getenv(EnvSync) == "" {
		return nil
	}
	if os.Getenv(EnvStage) != "2" {
		f := os.NewFile(syncFD, "sync")
		var b [1]byte
		n, _ := f.Read(b[:])
		f.Close()
		if n != 1 || b[0] != 1 {
			return errors.New("the daemon did not finish the namespace set-up")
		}
		if hasSysAdmin() {
			clearStageEnv()
			return nil
		}
		env := append(withoutStageEnv(os.Environ()), EnvSync+"=1", EnvStage+"=2")
		err := syscall.Exec("/proc/self/exe", os.Args, env)
		return errors.New("execute again in the user namespace: " + err.Error())
	}
	if !hasSysAdmin() {
		return errors.New("no capabilities in the user namespace; is the user namespace blocked (for example by AppArmor)?")
	}
	clearStageEnv()
	return nil
}

func withoutStageEnv(env []string) []string {
	out := env[:0:0]
	for _, kv := range env {
		if strings.HasPrefix(kv, EnvSync+"=") || strings.HasPrefix(kv, EnvStage+"=") {
			continue
		}
		out = append(out, kv)
	}
	return out
}

func clearStageEnv() {
	os.Unsetenv(EnvSync)
	os.Unsetenv(EnvStage)
}

// hasSysAdmin tells if the process has CAP_SYS_ADMIN in its effective set.
func hasSysAdmin() bool {
	hdr := unix.CapUserHeader{Version: unix.LINUX_CAPABILITY_VERSION_3}
	var data [2]unix.CapUserData
	if err := unix.Capget(&hdr, &data[0]); err != nil {
		return false
	}
	return data[0].Effective&(1<<unix.CAP_SYS_ADMIN) != 0
}
