package runscpath

import (
	"errors"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// fakeHost has the executable files exes and the folders dirs.
func fakeHost(t *testing.T, pathRunsc string, exes, dirs []string) Host {
	t.Helper()
	exe := filepath.Join(t.TempDir(), "exe")
	if err := os.WriteFile(exe, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	exeFi, err := os.Stat(exe)
	if err != nil {
		t.Fatal(err)
	}
	dirFi, err := os.Stat(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return Host{
		LookPath: func(string) (string, error) {
			if pathRunsc == "" {
				return "", exec.ErrNotFound
			}
			return pathRunsc, nil
		},
		Stat: func(p string) (fs.FileInfo, error) {
			for _, e := range exes {
				if e == p {
					return exeFi, nil
				}
			}
			for _, d := range dirs {
				if d == p {
					return dirFi, nil
				}
			}
			return nil, fs.ErrNotExist
		},
	}
}

// TestTestedRelease checks that the script and doctor name the same release.
func TestTestedRelease(t *testing.T) {
	b, err := os.ReadFile("../../../../scripts/fetch-runsc.sh")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b), "\nPINNED_RELEASE="+TestedRelease+"\n") {
		t.Errorf("scripts/fetch-runsc.sh does not pin the release %s", TestedRelease)
	}
}

func TestFind(t *testing.T) {
	const (
		distro = "/usr/bin/runsc"
		pkg    = LibDir + "/runsc"
		local  = "/usr/local/bin/runsc"
	)
	pkgSidecar := LibDir + "/" + SidecarDir
	for _, c := range []struct {
		name      string
		path      string
		explicit  string
		exes      []string
		dirs      []string
		want      string
		noSidecar []string
		notFound  bool
	}{
		{name: "PATH first", path: distro, exes: []string{distro, pkg}, dirs: []string{"/usr/bin/" + SidecarDir, pkgSidecar}, want: distro},
		{name: "PATH runsc with no sidecar", path: distro, exes: []string{distro, pkg}, dirs: []string{pkgSidecar}, want: pkg},
		{name: "no sidecar anywhere", path: distro, exes: []string{distro, pkg, local}, noSidecar: []string{distro, pkg, local}},
		{name: "PATH is a fallback", path: pkg, exes: []string{pkg}, noSidecar: []string{pkg}},
		{name: "not installed", notFound: true},
		{name: "explicit is strict", path: distro, explicit: local, exes: []string{distro, local}, dirs: []string{"/usr/bin/" + SidecarDir}, noSidecar: []string{local}},
		{name: "explicit", explicit: local, exes: []string{local}, dirs: []string{"/usr/local/bin/" + SidecarDir}, want: local},
	} {
		t.Run(c.name, func(t *testing.T) {
			got, err := Find(fakeHost(t, c.path, c.exes, c.dirs), c.explicit, Fallbacks)
			var nse *NoSidecarError
			switch {
			case c.want != "":
				if err != nil || got != c.want {
					t.Fatalf("Find = %q, %v, want %q", got, err, c.want)
				}
			case c.notFound:
				if !errors.Is(err, ErrNotInstalled) {
					t.Fatalf("Find = %q, %v, want ErrNotInstalled", got, err)
				}
			case !errors.As(err, &nse) || strings.Join(nse.Paths, ",") != strings.Join(c.noSidecar, ","):
				t.Fatalf("Find = %q, %v, want no sidecar for %v", got, err, c.noSidecar)
			case c.explicit != "" && !strings.HasPrefix(err.Error(), "runsc.path in the settings: "):
				t.Fatalf("error %q has no runsc.path prefix", err)
			}
		})
	}
}

// TestPlaces checks that the runsc of a tarball and of a prefix comes
// before the package folder, and that a package has no other places.
func TestPlaces(t *testing.T) {
	for _, c := range []struct {
		exe  string
		want []string
	}{
		{"", Fallbacks},
		{"/usr/bin/sandpitd", append([]string{"/usr/bin/runsc", "/usr/bin/lib/sandpit/runsc"}, Fallbacks...)},
		{"/home/user/.local/lib/sandpit/sandpitd", append([]string{
			"/home/user/.local/lib/sandpit/runsc",
			"/home/user/.local/lib/sandpit/lib/sandpit/runsc",
			"/home/user/.local/lib/lib/sandpit/runsc",
		}, Fallbacks...)},
		{"/opt/homebrew/bin/sandpitd", append([]string{
			"/opt/homebrew/bin/runsc", "/opt/homebrew/bin/lib/sandpit/runsc", "/opt/homebrew/lib/sandpit/runsc",
		}, Fallbacks...)},
	} {
		if got := Places(c.exe); !slices.Equal(got, c.want) {
			t.Errorf("Places(%q) = %q, want %q", c.exe, got, c.want)
		}
	}

	// The release tarball: runsc is in lib/sandpit next to sandpitd.
	const dir = "/home/user/sandpit_1.2.3_linux_amd64"
	bundled := dir + "/lib/sandpit/runsc"
	h := fakeHost(t, "", []string{bundled, LibDir + "/runsc"}, []string{dir + "/lib/sandpit/" + SidecarDir, LibDir + "/" + SidecarDir})
	if got, err := Find(h, "", Places(dir+"/sandpitd")); err != nil || got != bundled {
		t.Errorf("Find in a tarball = %q, %v, want %q", got, err, bundled)
	}
}
