//go:build e2e && linux

package e2e

import (
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/itbm-labs/sandpit/internal/guestproto"
	"github.com/itbm-labs/sandpit/pkg/api"
)

// checkLayersDisk checks the disks of the libkrun sandbox name: its template
// tp has a layers disk above the base disk of the template base. A sandbox
// with 3 mounts has no device for the layers disk on x86-64, so it starts
// from one disk, with the same files.
func checkLayersDisk(t *testing.T, d *Daemon, name string, tp api.Template, base *api.Template) {
	t.Helper()
	if suite.backend != backendLibkrun {
		return
	}
	// disks returns the serials of the read-only disks of a sandbox, and
	// the file of its base disk.
	disks := func(name string) (serials []string, base string) {
		for _, dk := range vmmConfig(t, d, d.Inspect(t, name).Id).VM.Disks {
			if dk.ReadOnly {
				serials = append(serials, dk.ID)
			}
			if dk.ID == guestproto.DiskSerialBase {
				base = filepath.Base(dk.Path)
			}
		}
		return serials, base
	}
	diskOf := func(digest string) string { return strings.TrimPrefix(digest, "sha256:") + ".ext4" }
	two := []string{guestproto.DiskSerialBase, guestproto.DiskSerialLayers}
	serials, file := disks(name)
	if !slices.Equal(serials, two) || base == nil || file != diskOf(base.Digest) {
		t.Errorf("sandbox %s of the template %s has the disks %q, with the base disk %s; the lower template is %+v", name, tp.Digest, serials, file, base)
	}

	args := []string{"--template", tp.Ref}
	for _, dst := range []string{"/mnt/one", "/mnt/two"} {
		args = append(args, "--mount", NewWorkspace(t)+":"+dst)
	}
	many := d.CreateShell(t, NewWorkspace(t), args...)
	want, wantFile := two, file
	if runtime.GOARCH == "amd64" {
		want, wantFile = two[:1], diskOf(tp.Digest)
	}
	if serials, file := disks(many.Name); !slices.Equal(serials, want) || file != wantFile {
		t.Errorf("a sandbox with 3 mounts has the disks %q, with the base disk %s; want %q and %s", serials, file, want, wantFile)
	}
	if out := d.rootSh(t, many.Name, readLayers); out != wantLayers {
		t.Errorf("the files of a sandbox with 3 mounts:\n%s\nwant:\n%s", out, wantLayers)
	}
	d.MustRun(t, "rm", "-f", many.Name)
}
