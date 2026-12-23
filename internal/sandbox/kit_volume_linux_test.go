//go:build linux

package sandbox

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"

	"github.com/docker/sandbox-kit-spec/v3/spec"

	"github.com/itbm-labs/sandpit/internal/guestproto"
)

// TestKitStorageOwner checks the owner of the kit storage of a daemon that
// runs as root: the agent user owns each root folder, and only root can
// reach the folders above it.
func TestKitStorageOwner(t *testing.T) {
	if os.Getuid() != 0 {
		t.Skip("the owner of a new root folder changes only when the daemon runs as root")
	}
	te := newTestEnv(t, withKitGrants)
	ref := volumeKit(te,
		volumeCap(t, spec.Volume{Path: "/data"}),
		volumeCap(t, spec.Volume{Path: "/scratch", Tmpfs: true, Mode: "0700"}),
		hostMountCap(t, spec.HostMount{Path: "/shared"}))
	sb := startVolumeBox(te, "own", ref)
	src := kitMounts(te, sb.ID, "/data", "/scratch", "/shared")
	for p, dir := range src {
		fi, err := os.Lstat(dir)
		if err != nil {
			t.Fatal(err)
		}
		st, ok := fi.Sys().(*syscall.Stat_t)
		if !ok || int(st.Uid) != guestproto.DefaultAgentUID || int(st.Gid) != guestproto.DefaultAgentGID {
			t.Errorf("owner of the folder of %s: %+v", p, fi.Sys())
		}
		parent, err := os.Lstat(filepath.Dir(dir))
		if err != nil {
			t.Fatal(err)
		}
		if ps, ok := parent.Sys().(*syscall.Stat_t); !ok || ps.Uid != 0 || parent.Mode().Perm() != 0o700 {
			t.Errorf("the folder above the folder of %s: %v %+v", p, parent.Mode(), parent.Sys())
		}
	}
	wantPerm(t, src["/data"], 0o755)
	wantPerm(t, src["/scratch"], 0o700)
}
