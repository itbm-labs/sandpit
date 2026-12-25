package update

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
)

// Kind tells how Sandpit came to this computer.
type Kind string

// The kinds of an install.
const (
	// KindTarball is the folder of a release tarball, from the installer
	// script or from the user.
	KindTarball Kind = "tarball"
	KindDeb     Kind = "deb"
	KindRPM     Kind = "rpm"
	KindPacman  Kind = "pacman"
	KindBrew    Kind = "homebrew"
	KindNix     Kind = "nix"
	// KindWindows is the MSI file, also from winget.
	KindWindows Kind = "windows"
	// KindApp is Sandpit.app, which has the CLI in it.
	KindApp Kind = "app"
	// KindSource is a build that is not a release.
	KindSource  Kind = "source"
	KindUnknown Kind = "unknown"
)

// Install is an install of Sandpit.
type Install struct {
	Kind Kind
	// Program is the real path of the sandpit program.
	Program string
	// Dir is the folder of a KindTarball.
	Dir string
}

// Host is what Detect needs from the computer.
type Host struct {
	GOOS string
	// Run runs a program and returns its output.
	Run func(name string, args ...string) (string, error)
	// LookPath finds a program in PATH.
	LookPath func(string) (string, error)
}

// Detect finds out how the program at the real path program came to this
// computer. build is its version.
func Detect(h Host, program, build string) Install {
	in := Install{Kind: KindUnknown, Program: program}
	slash := filepath.ToSlash(program)
	_, released := Release(build)
	switch {
	case h.GOOS == "windows":
		in.Kind = KindWindows
		if !released {
			in.Kind = KindSource
		}
	case strings.HasPrefix(slash, "/nix/store/"):
		in.Kind = KindNix
	case strings.Contains(slash, "/Cellar/"):
		in.Kind = KindBrew
	case strings.Contains(slash, ".app/Contents/"):
		in.Kind = KindApp
	case strings.HasPrefix(slash, "/usr/") && !strings.HasPrefix(slash, "/usr/local/"):
		in.Kind = packageKind(h, program)
	}
	if in.Kind != KindUnknown {
		return in
	}
	if dir := filepath.Dir(program); isRelease(dir) {
		in.Kind, in.Dir = KindTarball, dir
	} else if !released {
		in.Kind = KindSource
	}
	return in
}

// packageKind asks the package managers for the package of a file.
func packageKind(h Host, program string) Kind {
	for _, m := range []struct {
		kind Kind
		cmd  []string
	}{
		{KindDeb, []string{"dpkg-query", "-S", program}},
		{KindRPM, []string{"rpm", "-qf", program}},
		{KindPacman, []string{"pacman", "-Qoq", program}},
	} {
		if _, err := h.LookPath(m.cmd[0]); err != nil {
			continue
		}
		if _, err := h.Run(m.cmd[0], m.cmd[1:]...); err == nil {
			return m.kind
		}
	}
	return KindUnknown
}

// releaseFiles are the names in the top folder of a release tarball.
var releaseFiles = []string{"LICENSE", "NOTICE", "README.md", "docs", "git-remote-sandpit", "lib", "licenses", "packaging", "share",
	"sandpit", "sandpitd", "sandpit-init", "sandpit-vmm"}

// isRelease tells if a folder has the files of a release tarball.
// scripts/install.sh has the same test.
func isRelease(dir string) bool {
	for _, f := range []string{"sandpit", "sandpitd", "sandpit-init"} {
		if fi, err := os.Stat(filepath.Join(dir, f)); err != nil || !fi.Mode().IsRegular() {
			return false
		}
	}
	fi, err := os.Stat(filepath.Join(dir, "lib", "sandpit"))
	return err == nil && fi.IsDir()
}

// otherFiles returns the names in a release folder that are not from the
// release, for example when the user extracted the tarball into a folder
// with other files. An update replaces the whole folder, so they would go.
func otherFiles(dir string) ([]string, error) {
	var out []string
	top, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	for _, e := range top {
		if !slices.Contains(releaseFiles, e.Name()) && !strings.HasPrefix(e.Name(), "sandpit-credential-") {
			out = append(out, e.Name())
		}
	}
	lib, err := os.ReadDir(filepath.Join(dir, "lib"))
	if err != nil {
		return nil, err
	}
	for _, e := range lib {
		if e.Name() != "sandpit" {
			out = append(out, filepath.Join("lib", e.Name()))
		}
	}
	return out, nil
}
