package vmmconf

import (
	"os"
	"syscall"
	"testing"
)

func TestKrunSysProcAttr(t *testing.T) {
	a := KrunSysProcAttr(false)
	if !a.Setsid || a.Cloneflags != syscall.CLONE_NEWNET || a.UidMappings != nil || a.GidMappings != nil {
		t.Errorf("root: %+v", a)
	}
	a = KrunSysProcAttr(true)
	if !a.Setsid || a.Cloneflags != syscall.CLONE_NEWNET|syscall.CLONE_NEWUSER || a.GidMappingsEnableSetgroups {
		t.Errorf("rootless: %+v", a)
	}
	uid, gid := os.Getuid(), os.Getgid()
	if len(a.UidMappings) != 1 || a.UidMappings[0] != (syscall.SysProcIDMap{ContainerID: uid, HostID: uid, Size: 1}) {
		t.Errorf("uid map %+v", a.UidMappings)
	}
	if len(a.GidMappings) != 1 || a.GidMappings[0] != (syscall.SysProcIDMap{ContainerID: gid, HostID: gid, Size: 1}) {
		t.Errorf("gid map %+v", a.GidMappings)
	}
}
