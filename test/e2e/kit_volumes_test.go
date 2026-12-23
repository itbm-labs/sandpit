//go:build e2e

package e2e

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/docker/sandbox-kit-spec/v3/spec"

	"github.com/itbm-labs/sandpit/pkg/api"
	"github.com/itbm-labs/sandpit/pkg/client"
)

// The tests of the kit storage: volume@1 and host-mount@1.

// volumeRequest returns a volume@1 request with the config v.
func volumeRequest(t *testing.T, v spec.Volume) spec.Capability {
	t.Helper()
	c, err := spec.CapabilityWithConfig(e2eCap(t, "volume@1", false), v)
	if err != nil {
		t.Fatal(err)
	}
	return *c
}

// hostMountRequest returns a host-mount@1 request with the config h.
func hostMountRequest(t *testing.T, h spec.HostMount) spec.Capability {
	t.Helper()
	c, err := spec.CapabilityWithConfig(e2eCap(t, "host-mount@1", false), h)
	if err != nil {
		t.Fatal(err)
	}
	return *c
}

// kitVolumes returns the volumes of the sandbox name name, by guest path.
func kitVolumes(ctx context.Context, t *testing.T, c *client.Client, name string) map[string]api.Volume {
	t.Helper()
	list, err := c.ListVolumes(ctx, &api.ListVolumesParams{Sandbox: &name})
	if err != nil {
		t.Fatalf("ListVolumes: %v", err)
	}
	out := map[string]api.Volume{}
	for _, v := range list {
		out[v.Path] = v
	}
	return out
}

// TestKitVolumes checks the storage of a kit in a real sandbox: a block
// volume keeps its data across a restart and the removal of the sandbox, a
// tmpfs volume is empty after each stop, the sandboxes of one kit share a
// host-mount folder, and the storage of a running sandbox cannot be
// removed.
func TestKitVolumes(t *testing.T) {
	d := NewDaemon(t)
	ctx, cancel := context.WithTimeout(context.Background(), kitTestTimeout)
	defer cancel()
	c := d.Client()

	ref, _ := newE2EKit(t, d, e2eKit{caps: []spec.Capability{
		volumeRequest(t, spec.Volume{Path: "/data", Size: "1g", Mode: "0777"}),
		volumeRequest(t, spec.Volume{Path: "/scratch", Tmpfs: true, Size: "64m", Mode: "1777"}),
		hostMountRequest(t, spec.HostMount{Path: "/shared"}),
	}})
	refs := []api.KitRefArgs{{Ref: ref}}
	if _, err := c.PutKitGrant(ctx, api.KitGrantRequest{Kits: refs}); err != nil {
		t.Fatalf("PutKitGrant: %v", err)
	}
	name := UniqueName("kitvol")
	if err := createKitSandbox(ctx, t, d, name, "", true, refs...); err != nil {
		t.Fatalf("create a sandbox with kit storage: %v", err)
	}
	d.WaitState(t, name, api.SandboxStateRunning, stateTimeout)

	// The guest gets each folder with the mode of the kit, and can write
	// to it.
	if out := d.Sh(t, name, "stat -c %a /data /scratch && echo kept > /data/keep && echo temp > /scratch/temp && echo shared > /shared/file"); out != "777\n1777\n" {
		t.Errorf("modes in the guest: %q", out)
	}

	vols := kitVolumes(ctx, t, c, name)
	data, scratch := vols["/data"], vols["/scratch"]
	if len(vols) != 2 || data.Storage != api.VolumeStorageBlock || !data.InUse || data.SizeBytes == nil || *data.SizeBytes != 1<<30 ||
		scratch.Storage != api.VolumeStorageTmpfs || !scratch.InUse {
		t.Fatalf("volumes of a running sandbox: %+v", vols)
	}
	hms, err := c.ListHostMounts(ctx, &api.ListHostMountsParams{Ref: &ref})
	if err != nil || len(hms) != 1 || hms[0].Path != "/shared" || hms[0].InUse == nil || !*hms[0].InUse {
		t.Fatalf("ListHostMounts = %+v, %v", hms, err)
	}
	shared := hms[0]
	if got, err := os.ReadFile(filepath.Join(shared.HostPath, "file")); err != nil || string(got) != "shared\n" {
		t.Errorf("the host-mount folder on the host: %q, %v", got, err)
	}

	// The storage of a running sandbox stays.
	wantClientErr(t, c.RemoveVolume(ctx, data.Name, &api.RemoveVolumeParams{Sandbox: &name}), client.CodeConflict, "")
	wantClientErr(t, c.RemoveVolume(ctx, scratch.Name, &api.RemoveVolumeParams{Sandbox: &name}), client.CodeConflict, "")
	wantClientErr(t, c.RemoveHostMount(ctx, shared.Id), client.CodeConflict, "")

	// After a restart, the block volume and the host-mount folder have
	// their data, and the tmpfs volume is empty.
	d.MustRun(t, "stop", name)
	if vols := kitVolumes(ctx, t, c, name); len(vols) != 1 || vols["/data"].InUse {
		t.Errorf("volumes of a stopped sandbox: %+v", vols)
	}
	d.MustRun(t, "start", name)
	d.WaitState(t, name, api.SandboxStateRunning, stateTimeout)
	if out := d.Sh(t, name, "cat /data/keep; ls -A /scratch | wc -l; cat /shared/file"); out != "kept\n0\nshared\n" {
		t.Errorf("after a restart: %q", out)
	}

	// The block volume outlives the sandbox, and sandpit rm names it.
	r := d.MustRun(t, "rm", "-f", name)
	if !strings.Contains(r.Stderr, "stay on the host") || !strings.Contains(r.Stderr, data.Name) {
		t.Errorf("sandpit rm does not name the volume that stays: %s", r)
	}
	if vols := kitVolumes(ctx, t, c, name); len(vols) != 1 || vols["/data"].InUse || vols["/data"].Name != data.Name {
		t.Errorf("volumes after the removal: %+v", vols)
	}

	// A new sandbox with the same name gets the volume again, and a second
	// sandbox of the kit gets the same host-mount folder.
	if err := createKitSandbox(ctx, t, d, name, "", true, refs...); err != nil {
		t.Fatalf("create the sandbox again: %v", err)
	}
	d.WaitState(t, name, api.SandboxStateRunning, stateTimeout)
	if out := d.Sh(t, name, "cat /data/keep"); out != "kept\n" {
		t.Errorf("the volume of the new sandbox: %q", out)
	}
	other := UniqueName("kitvol")
	if err := createKitSandbox(ctx, t, d, other, "", true, refs...); err != nil {
		t.Fatalf("create a second sandbox: %v", err)
	}
	d.WaitState(t, other, api.SandboxStateRunning, stateTimeout)
	if out := d.Sh(t, other, "cat /shared/file; ls -A /data | wc -l"); out != "shared\n0\n" {
		t.Errorf("the second sandbox: %q", out)
	}

	// Without a running sandbox, the user can remove the storage.
	d.MustRun(t, "rm", "-f", name)
	d.MustRun(t, "rm", "-f", other)
	wantClientErr(t, c.RemoveVolume(ctx, data.Name, nil), client.CodeInvalid, "")
	for _, n := range []string{name, other} {
		if err := c.RemoveVolume(ctx, data.Name, &api.RemoveVolumeParams{Sandbox: &n}); err != nil {
			t.Errorf("RemoveVolume %s: %v", n, err)
		}
		if vols := kitVolumes(ctx, t, c, n); len(vols) != 0 {
			t.Errorf("volumes of %s after RemoveVolume: %+v", n, vols)
		}
	}
	if err := c.RemoveHostMount(ctx, shared.Id); err != nil {
		t.Fatalf("RemoveHostMount: %v", err)
	}
	if _, err := os.Lstat(shared.HostPath); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("the host-mount folder is still there: %v", err)
	}
	if hms, err := c.ListHostMounts(ctx, &api.ListHostMountsParams{Ref: &ref}); err != nil || len(hms) != 0 {
		t.Errorf("ListHostMounts after the removal = %+v, %v", hms, err)
	}
}
