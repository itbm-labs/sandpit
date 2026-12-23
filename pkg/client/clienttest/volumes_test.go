package clienttest

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/itbm-labs/sandpit/pkg/api"
)

func TestVolumes(t *testing.T) {
	c, srv := newStubClient(t)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	list, err := c.ListVolumes(ctx, nil)
	if err != nil || len(list) != 0 {
		t.Fatalf("ListVolumes of a new fake = %v, %v", list, err)
	}

	data := srv.AddVolume(api.Volume{Sandbox: "one", Path: "/data", SizeBytes: ptr(int64(1 << 30))})
	if data.Name != shortHash("/data") || data.Storage != api.VolumeStorageBlock || data.CreatedAt == nil {
		t.Errorf("AddVolume = %+v", data)
	}
	srv.AddVolume(api.Volume{Sandbox: "two", Path: "/data", InUse: true})
	scratch := srv.AddVolume(api.Volume{Sandbox: "two", Path: "/scratch", Storage: api.VolumeStorageTmpfs, InUse: true})
	if got := srv.Volumes(); len(got) != 3 || got[0].Sandbox != "one" || got[2].Path != "/scratch" {
		t.Errorf("Volumes = %+v", got)
	}

	list, err = c.ListVolumes(ctx, &api.ListVolumesParams{Sandbox: ptr("two")})
	if err != nil || len(list) != 2 || list[0].Path != "/data" || list[1].Path != "/scratch" {
		t.Errorf("ListVolumes of sandbox two = %+v, %v", list, err)
	}
	list, err = c.ListVolumes(ctx, &api.ListVolumesParams{Name: ptr(data.Name)})
	if err != nil || len(list) != 2 {
		t.Errorf("ListVolumes by name = %+v, %v", list, err)
	}
	_, err = c.ListVolumes(ctx, &api.ListVolumesParams{Name: ptr("../data")})
	wantKitLibErr(t, err, http.StatusBadRequest, "invalid_argument", "")

	// A bad name, an unknown name and a name of two sandboxes.
	wantKitLibErr(t, c.RemoveVolume(ctx, "DATA", nil), http.StatusBadRequest, "invalid_argument", "")
	wantKitLibErr(t, c.RemoveVolume(ctx, shortHash("/nothing"), nil), http.StatusNotFound, "not_found", "")
	e := wantKitLibErr(t, c.RemoveVolume(ctx, data.Name, nil), http.StatusBadRequest, "invalid_argument", "")
	if e.Hint == "" {
		t.Error("the error of an ambiguous name has no hint")
	}

	// A tmpfs volume and a volume in use stay.
	wantKitLibErr(t, c.RemoveVolume(ctx, scratch.Name, nil), http.StatusConflict, "conflict", "")
	wantKitLibErr(t, c.RemoveVolume(ctx, data.Name, &api.RemoveVolumeParams{Sandbox: ptr("two")}), http.StatusConflict, "conflict", "")

	if err := c.RemoveVolume(ctx, data.Name, &api.RemoveVolumeParams{Sandbox: ptr("one")}); err != nil {
		t.Fatal(err)
	}
	if got := srv.Volumes(); len(got) != 2 || got[0].Sandbox != "two" {
		t.Errorf("Volumes after a remove = %+v", got)
	}
	// Only one sandbox has the name now, so the sandbox is not necessary.
	srv.AddVolume(api.Volume{Sandbox: "two", Path: "/data"})
	if err := c.RemoveVolume(ctx, data.Name, nil); err != nil {
		t.Fatal(err)
	}
	if got := srv.Volumes(); len(got) != 1 || got[0].Path != "/scratch" {
		t.Errorf("Volumes after the second remove = %+v", got)
	}
}

func TestHostMounts(t *testing.T) {
	c, srv := newStubClient(t)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	list, err := c.ListHostMounts(ctx, nil)
	if err != nil || len(list) != 0 {
		t.Fatalf("ListHostMounts of a new fake = %v, %v", list, err)
	}

	cache := srv.AddHostMount(api.HostMount{Identity: "docker.io/acme/kit", Path: "/cache"})
	if !validHostMountID(cache.Id) || cache.Id != shortHash("docker.io/acme/kit")+"-"+shortHash("/cache") ||
		cache.HostPath == "" || cache.InUse == nil || *cache.InUse {
		t.Errorf("AddHostMount = %+v", cache)
	}
	busy := srv.AddHostMount(api.HostMount{Identity: "oci-layout:/kits/other", Path: "/cache", InUse: ptr(true)})
	if got := srv.HostMounts(); len(got) != 2 || got[0].Identity != "docker.io/acme/kit" {
		t.Errorf("HostMounts = %+v", got)
	}

	digest := "sha256:" + shortHash("a") + shortHash("b") + shortHash("c") + shortHash("d")
	for ref, want := range map[string]string{
		"acme/kit:1":                    "docker.io/acme/kit",
		"docker.io/acme/kit@" + digest:  "docker.io/acme/kit",
		"oci-layout:/kits/other:latest": "oci-layout:/kits/other",
		"other/kit":                     "",
	} {
		list, err := c.ListHostMounts(ctx, &api.ListHostMountsParams{Ref: ptr(ref)})
		if err != nil {
			t.Errorf("ListHostMounts(%q): %v", ref, err)
			continue
		}
		if want == "" && len(list) != 0 || want != "" && (len(list) != 1 || list[0].Identity != want) {
			t.Errorf("ListHostMounts(%q) = %+v, want the folders of %q", ref, list, want)
		}
	}
	_, err = c.ListHostMounts(ctx, &api.ListHostMountsParams{Ref: ptr("./kit")})
	wantKitLibErr(t, err, http.StatusBadRequest, "invalid_argument", reasonKitInvalid)

	wantKitLibErr(t, c.RemoveHostMount(ctx, "hm-1"), http.StatusBadRequest, "invalid_argument", "")
	wantKitLibErr(t, c.RemoveHostMount(ctx, shortHash("a")+"-"+shortHash("b")), http.StatusNotFound, "not_found", "")
	wantKitLibErr(t, c.RemoveHostMount(ctx, busy.Id), http.StatusConflict, "conflict", "")
	if err := c.RemoveHostMount(ctx, cache.Id); err != nil {
		t.Fatal(err)
	}
	if got := srv.HostMounts(); len(got) != 1 || got[0].Id != busy.Id {
		t.Errorf("HostMounts after a remove = %+v", got)
	}
}

// TestVolumeDataPerServer checks that two fakes do not share volumes.
func TestVolumeDataPerServer(t *testing.T) {
	_, one := newStubClient(t)
	_, two := newStubClient(t)
	one.AddVolume(api.Volume{Sandbox: "one", Path: "/data"})
	two.AddHostMount(api.HostMount{Identity: "docker.io/acme/kit", Path: "/cache"})
	if len(one.Volumes()) != 1 || len(two.Volumes()) != 0 || len(one.HostMounts()) != 0 || len(two.HostMounts()) != 1 {
		t.Errorf("volumes %v %v, host mounts %v %v", one.Volumes(), two.Volumes(), one.HostMounts(), two.HostMounts())
	}
}
