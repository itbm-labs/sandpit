// Package macos has the tests of the scripts that make the macOS files of a
// release. The tests run on Linux too, with stand-ins for the tools of
// macOS.
package macos

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"go.yaml.in/yaml/v3"

	"github.com/itbm-labs/sandpit/internal/backend/microvm"
)

const root = "../.."

// sh runs a script of this folder with the shell sh and returns its standard
// output. env are more variables of the environment.
func sh(t *testing.T, env []string, script string, args ...string) (string, error) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("the scripts need a POSIX shell")
	}
	cmd := exec.Command("sh", append([]string{script}, args...)...)
	cmd.Env = append(os.Environ(), env...)
	var out, errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errb
	err := cmd.Run()
	if err != nil {
		t.Logf("%s %s: %v\n%s", script, strings.Join(args, " "), err, errb.String())
	}
	return out.String(), err
}

// tarballFiles returns the files of the macOS tarball for arch.
func tarballFiles(t *testing.T, arch string) []string {
	t.Helper()
	out, err := sh(t, nil, "build-tarball.sh", "list", arch)
	if err != nil {
		t.Fatal(err)
	}
	return strings.Fields(out)
}

// isProgram tells if the file of a tarball is a program of Sandpit: a file in
// the top folder with a name that starts with sandpit, or the link
// git-remote-sandpit.
func isProgram(f string) bool {
	return strings.HasPrefix(f, "sandpit") || f == "git-remote-sandpit"
}

// linuxPrograms returns the programs in the Linux tarball of
// .goreleaser.yaml.
func linuxPrograms(t *testing.T) []string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(root, ".goreleaser.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	var c struct {
		Builds []struct {
			ID     string `yaml:"id"`
			Binary string `yaml:"binary"`
		} `yaml:"builds"`
		Archives []struct {
			ID    string   `yaml:"id"`
			IDs   []string `yaml:"ids"`
			Files []struct {
				Src string `yaml:"src"`
				Dst string `yaml:"dst"`
			} `yaml:"files"`
		} `yaml:"archives"`
	}
	if err := yaml.Unmarshal(data, &c); err != nil {
		t.Fatal(err)
	}
	binaries := map[string]string{}
	for _, b := range c.Builds {
		binaries[b.ID] = b.Binary
	}
	if len(c.Archives) != 1 || c.Archives[0].ID != "tarball" {
		t.Fatalf("archives of .goreleaser.yaml: %+v; this test expects one archive with the ID tarball", c.Archives)
	}
	var out []string
	for _, id := range c.Archives[0].IDs {
		if binaries[id] == "" {
			t.Fatalf("the archive names the build %q, which .goreleaser.yaml does not have", id)
		}
		out = append(out, binaries[id])
	}
	for _, f := range c.Archives[0].Files {
		// The completion files also have the name of the program.
		if strings.HasPrefix(f.Dst, "share/") {
			continue
		}
		if base := filepath.Base(f.Src); strings.HasPrefix(f.Src, "bin/") && isProgram(base) {
			out = append(out, base)
		}
	}
	slices.Sort(out)
	return out
}

// TestSameProgramsAsLinux checks that the macOS tarball and the Linux
// tarballs have the same programs, and that a program of cmd/ is not
// missing from both.
func TestSameProgramsAsLinux(t *testing.T) {
	linux := linuxPrograms(t)
	for _, arch := range []string{"arm64", "amd64"} {
		var mac []string
		for _, f := range tarballFiles(t, arch) {
			if isProgram(f) {
				mac = append(mac, f)
			}
		}
		slices.Sort(mac)
		if !slices.Equal(mac, linux) {
			t.Errorf("the programs are different; change packaging/macos/common.sh or .goreleaser.yaml\nmacOS %s: %q\nLinux: %q", arch, mac, linux)
		}
	}
	dirs, err := os.ReadDir(filepath.Join(root, "cmd"))
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range dirs {
		if d.IsDir() && !slices.Contains(linux, d.Name()) {
			t.Errorf("the program cmd/%s is not in the release tarballs", d.Name())
		}
	}
}

// TestGuestFiles checks that the tarball has the guest kernel under the name
// that the daemon looks for, and mke2fs in the folder of the architecture.
func TestGuestFiles(t *testing.T) {
	for _, arch := range []string{"arm64", "amd64"} {
		var got []string
		for _, f := range tarballFiles(t, arch) {
			if strings.HasPrefix(f, "lib/") {
				got = append(got, f)
			}
		}
		slices.Sort(got)
		want := []string{"lib/sandpit/" + microvm.VZKernelName(arch), "lib/sandpit/guest/" + arch + "/mke2fs"}
		slices.Sort(want)
		if !slices.Equal(got, want) {
			t.Errorf("%s: guest files %q, want %q", arch, got, want)
		}
	}
	if _, err := sh(t, nil, "build-tarball.sh", "list", "riscv64"); err == nil {
		t.Error("list accepts the architecture riscv64")
	}
}

// The stand-ins for the tools of macOS. The program that go makes prints its
// version. MACHINE is the output of uname -m, and MINOS the oldest macOS of
// the programs. codesign writes its arguments to the file CODESIGN_LOG.
var standIns = map[string]string{
	"uname": `case "$1" in -m) echo "$MACHINE" ;; *) echo Darwin ;; esac`,
	"go": `if [ "$1" = run ]; then
	for out; do :; done
	mkdir -p "$out/man1" "$out/man8"
	echo page >"$out/man1/sandpit.1.gz"
	echo page >"$out/man8/sandpitd.8.gz"
	exit
fi
while [ $# -gt 0 ]; do
	case "$1" in -o) out="$2"; shift ;; -ldflags) flags="$2"; shift ;; esac
	shift
done
v="${flags#*version.Version=}"
if [ "$GOOS" = linux ]; then printf '\177ELF' >"$out"
else printf '#!/bin/sh\necho "sandpit version %s"\n' "${v%% *}" >"$out"; fi
chmod 0755 "$out"`,
	"lipo":  `echo "$MACHINE"`,
	"otool": `printf 'Load command 8\n     cmd LC_UUID\n cmdsize 24\nLoad command 9\n      cmd LC_BUILD_VERSION\n  cmdsize 32\n platform 1\n    minos %s\n      sdk 26.2\n' "$MINOS"`,
	"codesign": `echo "$*" >>"$CODESIGN_LOG"
case "$1" in -d) echo '<key>com.apple.security.virtualization</key>' ;; esac`,
}

// TestFolderAndSign makes the folder of the tarball with the stand-ins and
// signs it. The script checks the list of the files.
func TestFolderAndSign(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the scripts need a POSIX shell")
	}
	bin := t.TempDir()
	for name, body := range standIns {
		if err := os.WriteFile(filepath.Join(bin, name), []byte("#!/bin/sh\n"+body+"\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for arch, machine := range map[string]string{"arm64": "arm64", "amd64": "x86_64"} {
		t.Run(arch, func(t *testing.T) {
			guest, out, log := t.TempDir(), t.TempDir(), filepath.Join(t.TempDir(), "codesign")
			for name, data := range map[string]string{microvm.VZKernelName(arch): "kernel", "mke2fs": "\x7fELF"} {
				if err := os.WriteFile(filepath.Join(guest, name), []byte(data), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			env := []string{"PATH=" + bin + ":" + os.Getenv("PATH"), "GO=go", "MACHINE=" + machine, "MINOS=13.0", "CODESIGN_LOG=" + log}
			folder := func(out string, env []string) (string, error) {
				return sh(t, env, "build-tarball.sh", "folder", "-v", "1.2.3-rc.1", "-c", "0123456789ab", "-g", guest, out)
			}
			got, err := folder(out, env)
			if err != nil {
				t.Fatal(err)
			}
			dir := strings.TrimSpace(got)
			if filepath.Base(dir) != "sandpit_1.2.3-rc.1_darwin_"+arch {
				t.Fatalf("the folder is %q", dir)
			}
			for f, mode := range map[string]os.FileMode{
				"sandpitd": 0o755, "sandpit-init": 0o755, "lib/sandpit/guest/" + arch + "/mke2fs": 0o755,
				"lib/sandpit/" + microvm.VZKernelName(arch): 0o644, "LICENSE": 0o644,
			} {
				if fi, err := os.Stat(filepath.Join(dir, f)); err != nil || fi.Mode().Perm() != mode {
					t.Errorf("%s: %v, %v; want the mode %o", f, fi, err, mode)
				}
			}

			if _, err := sh(t, env, "build-tarball.sh", "sign", "-s", "Developer ID", dir); err != nil {
				t.Fatal(err)
			}
			data, err := os.ReadFile(log)
			if err != nil {
				t.Fatal(err)
			}
			for _, f := range tarballFiles(t, arch) {
				signed, entitled := false, false
				for line := range strings.Lines(string(data)) {
					if strings.Contains(line, "--sign Developer ID") && strings.HasSuffix(line, "/"+f+"\n") {
						signed = strings.Contains(line, "--options runtime") && strings.Contains(line, "--timestamp")
						entitled = strings.Contains(line, "vz.entitlements")
					}
				}
				mach := isProgram(f) && f != "sandpit-init" && f != "git-remote-sandpit"
				if signed != mach || entitled != (f == "sandpit-vmm") {
					t.Errorf("%s: signed %v, with the entitlements of vz %v", f, signed, entitled)
				}
			}

			// The script never writes into a folder that exists.
			if _, err := folder(out, env); err == nil {
				t.Error("the script accepts a folder that exists")
			}
			// A program for a newer macOS stops the build.
			if _, err := folder(t.TempDir(), append(env, "MINOS=15.0")); err == nil {
				t.Error("the script accepts programs that need macOS 15")
			}
			// A kernel of the other architecture has another name.
			if err := os.Remove(filepath.Join(guest, microvm.VZKernelName(arch))); err != nil {
				t.Fatal(err)
			}
			if _, err := folder(t.TempDir(), env); err == nil {
				t.Error("the script accepts a guest folder with no kernel")
			}
		})
	}
}
