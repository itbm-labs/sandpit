package microvm

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"golang.org/x/sys/windows"

	"github.com/itbm-labs/sandpit/internal/backend"
	"github.com/itbm-labs/sandpit/internal/config"
	"github.com/itbm-labs/sandpit/internal/paths"
	"github.com/itbm-labs/sandpit/internal/vmm/vmmconf"
	"github.com/itbm-labs/sandpit/internal/winsec"
)

// The tests of the driver that need Windows. They do not start a VM.

func windowsDriver(t *testing.T, p paths.Paths) *driver {
	t.Helper()
	d, err := newDriver(Options{Paths: p, LibDir: filepath.Join(t.TempDir(), "lib"), Settings: config.Defaults})
	if err != nil {
		t.Fatal(err)
	}
	return d
}

func TestNamesWindows(t *testing.T) {
	d := windowsDriver(t, paths.Paths{DataDir: t.TempDir(), RuntimeDir: t.TempDir()})
	if d.Name() != NameOpenVMM || helperKind != vmmconf.KindOpenVMM || helperCommand != "openvmm" {
		t.Fatalf("name %q, kind %q, command %q", d.Name(), helperKind, helperCommand)
	}
	if want := filepath.Join(d.opts.LibDir, "guest", runtime.GOARCH); d.initDir() != want {
		t.Errorf("initDir %q, want %q", d.initDir(), want)
	}
	want := "vmlinux"
	if runtime.GOARCH == "arm64" {
		want = "Image"
	}
	if kernelName() != want {
		t.Errorf("kernelName %q, want %q", kernelName(), want)
	}
}

func TestMakeDiskSparseWindows(t *testing.T) {
	p := filepath.Join(t.TempDir(), diskFile)
	const size = 1 << 30
	if err := makeDisk(p, size); err != nil {
		t.Fatal(err)
	}
	fi, err := os.Lstat(p)
	if err != nil || fi.Size() != size {
		t.Fatalf("%v %v", fi, err)
	}
	n, err := diskUsage(p)
	if err != nil {
		t.Fatal(err)
	}
	if n >= size/2 {
		t.Errorf("the new disk uses %d bytes; a sparse file uses almost none", n)
	}
	// A second makeDisk makes the file larger, and never smaller.
	for _, n := range []int64{2 * size, size} {
		if err := makeDisk(p, n); err != nil {
			t.Fatal(err)
		}
		if fi, _ := os.Lstat(p); fi.Size() != 2*size {
			t.Errorf("makeDisk with %d bytes: the disk has %d bytes", n, fi.Size())
		}
	}
	if n, err := diskUsage(p); err != nil || n >= size/2 {
		t.Errorf("the larger disk uses %d bytes: %v", n, err)
	}
	if n, err := diskUsage(filepath.Join(t.TempDir(), "none")); n != 0 || err != nil {
		t.Errorf("a missing disk: %d %v", n, err)
	}
}

func TestOpenNoFollowWindows(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "target")
	if err := os.WriteFile(target, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dir, "link")
	if err := os.Symlink(target, link); err != nil {
		t.Skipf("cannot make a symbolic link: %v", err)
	}
	f, err := openNoFollow(link)
	if err == nil {
		fi, serr := f.Stat()
		f.Close()
		if serr == nil && fi.Mode().IsRegular() {
			t.Fatal("openNoFollow followed a symbolic link")
		}
	}
	if _, err := createNoFollow(link); !errors.Is(err, fs.ErrExist) {
		t.Errorf("createNoFollow on a link: %v", err)
	}
	if b, _ := os.ReadFile(target); string(b) != "x" {
		t.Error("the target changed")
	}
}

func TestCheckPathsWindows(t *testing.T) {
	base := t.TempDir()
	d := windowsDriver(t, paths.Paths{DataDir: filepath.Join(base, "data"), RuntimeDir: filepath.Join(base, "r")})
	k := &checker{c: backend.Check{Details: map[string]string{}}}
	if err := d.checkPaths(k); err != nil && len(base) < 40 {
		t.Errorf("short folders: %v %q", err, k.problems)
	}
	for _, p := range []paths.Paths{
		{DataDir: filepath.Join(base, "a,b"), RuntimeDir: filepath.Join(base, "r")},
		{DataDir: filepath.Join(base, "data"), RuntimeDir: filepath.Join(base, "r;x")},
		{DataDir: filepath.Join(base, "data"), RuntimeDir: filepath.Join(base, strings.Repeat("r", 80))},
	} {
		d := windowsDriver(t, p)
		k := &checker{c: backend.Check{Details: map[string]string{}}}
		if err := d.checkPaths(k); err == nil || len(k.problems) == 0 {
			t.Errorf("%+v: no problem", p)
		}
	}
}

func TestJailRecordWindows(t *testing.T) {
	data := t.TempDir()
	if _, err := readJailRecord(data); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("no record: %v", err)
	}
	rec := jailRecord{Profile: "Sandpit.Sandbox.0123456789ab", SID: "S-1-15-2-1", Paths: []string{`C:\a`, `C:\b`}}
	if err := writeJailRecord(data, rec); err != nil {
		t.Fatal(err)
	}
	got, err := readJailRecord(data)
	if err != nil || got.Profile != rec.Profile || got.SID != rec.SID || len(got.Paths) != 2 {
		t.Fatalf("%+v %v", got, err)
	}
	big := make([]byte, maxAppContainerFile+1)
	if err := os.WriteFile(filepath.Join(data, appContainerFile), big, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := readJailRecord(data); err == nil {
		t.Error("a large record: no error")
	}
	// A sandbox with no record never ran in an AppContainer.
	d := windowsDriver(t, paths.Paths{DataDir: t.TempDir(), RuntimeDir: t.TempDir()})
	if err := d.removeJail("0123456789ab", t.TempDir()); err != nil {
		t.Errorf("removeJail with no record: %v", err)
	}
	// A record with a SID that is not an AppContainer SID, for example the
	// user SID, takes no access away.
	target := t.TempDir()
	acl := func() string {
		t.Helper()
		sd, err := windows.GetNamedSecurityInfo(target, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION)
		if err != nil {
			t.Fatal(err)
		}
		return sd.String()
	}
	before := acl()
	user, err := winsec.CurrentUserSID()
	if err != nil {
		t.Fatal(err)
	}
	bad := t.TempDir()
	if err := writeJailRecord(bad, jailRecord{Profile: "Sandpit.Sandbox.0123456789ab", SID: user, Paths: []string{target}}); err != nil {
		t.Fatal(err)
	}
	if err := d.removeJail("0123456789ab", bad); err != nil {
		t.Errorf("removeJail with a bad record: %v", err)
	}
	if after := acl(); after != before {
		t.Errorf("removeJail changed the access list of %s: %s, then %s", target, before, after)
	}
}

func TestPrepareJailOffWindows(t *testing.T) {
	d := windowsDriver(t, paths.Paths{DataDir: t.TempDir(), RuntimeDir: t.TempDir()})
	j, err := d.prepareJail("0123456789ab", t.TempDir(), t.TempDir(), &vmmconf.VM{MemoryMiB: 2048})
	if err != nil || j.memoryMiB != 2048 || j.appContainer != "" {
		t.Fatalf("%+v %v", j, err)
	}
}

func TestCheckMissingWindows(t *testing.T) {
	base := t.TempDir()
	d := windowsDriver(t, paths.Paths{DataDir: filepath.Join(base, "data"), RuntimeDir: filepath.Join(base, "r")})
	d.opts.VMMPath = filepath.Join(base, "none", vmmProgram)
	c := d.Check(context.Background())
	if c.Available || c.Name != NameOpenVMM || !strings.Contains(c.Reason, vmmProgram) {
		t.Fatalf("%+v", c)
	}
	if len(c.Limited) != 1 || c.Limited[0] != FeatureHelperJail {
		t.Errorf("limited %q", c.Limited)
	}
}
