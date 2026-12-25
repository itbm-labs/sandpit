//go:build unix

package update

import (
	"archive/tar"
	"bufio"
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"syscall"
	"testing"

	"go.yaml.in/yaml/v3"

	"github.com/itbm-labs/sandpit/internal/update/updatetest"
)

func entry(typ byte, name, text string, mode int64) updatetest.Entry {
	return updatetest.Entry{Type: typ, Name: name, Text: text, Mode: mode}
}

// check checks the versions of an install and of its old version, and that
// nothing else is next to it.
func check(t *testing.T, dir, version, old string) {
	t.Helper()
	got, err := programVersion(t.Context(), filepath.Join(dir, "sandpit"))
	if err != nil || got != version {
		t.Errorf("the install has the version %q (%v), want %s", got, err, version)
	}
	if got := OldVersion(t.Context(), dir); got != old {
		t.Errorf("the old version is %q, want %q", got, old)
	}
	names := []string{"sandpit"}
	if old != "" {
		names = append(names, "sandpit.old")
	}
	var have []string
	entries, err := os.ReadDir(filepath.Dir(dir))
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		have = append(have, e.Name())
	}
	if !slices.Equal(have, names) {
		t.Errorf("the folder has %q, want %q", have, names)
	}
}

func TestInstallTarball(t *testing.T) {
	s := newServer(t)
	for _, v := range []string{"0.2.0", "0.3.0-rc.1"} {
		s.Add(t, v)
	}
	dir := updatetest.Install(t, "0.1.0")
	u := s.updater(t)
	var last, size int64
	u.Progress = func(done, total int64) { last, size = done, total }
	// An update that stopped left its folder.
	if err := os.MkdirAll(filepath.Join(filepath.Dir(dir), stagingPrefix+"123", "x"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := u.InstallTarball(t.Context(), dir, mustVersion(t, "0.2.0")); err != nil {
		t.Fatal(err)
	}
	check(t, dir, "0.2.0", "0.1.0")
	if last == 0 || last != size {
		t.Errorf("progress: %d of %d", last, size)
	}
	// The modes come from the names of the entries only: no setuid bit.
	for name, want := range map[string]os.FileMode{"sandpit": 0o755, "LICENSE": 0o644, "lib/sandpit": 0o755 | os.ModeDir, "git-remote-sandpit": os.ModeSymlink} {
		fi, err := os.Lstat(filepath.Join(dir, name))
		if err != nil {
			t.Fatal(err)
		}
		got := fi.Mode()
		if want == os.ModeSymlink {
			// The permissions of a link have no meaning. Linux always gives
			// 0777, and macOS uses the umask.
			got = got.Type()
		}
		if got != want {
			t.Errorf("%s: %v, want %v", name, got, want)
		}
	}
	if err := u.InstallTarball(t.Context(), dir, mustVersion(t, "0.3.0-rc.1")); err != nil {
		t.Fatal(err)
	}
	check(t, dir, "0.3.0-rc.1", "0.2.0")

	for i, want := range [][2]string{{"0.2.0", "0.3.0-rc.1"}, {"0.3.0-rc.1", "0.2.0"}} {
		if v, err := Rollback(t.Context(), dir); err != nil || v != want[0] {
			t.Errorf("rollback %d: %q, %v", i, v, err)
		}
		check(t, dir, want[0], want[1])
	}
}

// TestNoExchange checks a file system that cannot exchange two folders in
// one step, for example some network file systems.
func TestNoExchange(t *testing.T) {
	old := exchange
	exchange = func(string, string) error { return errors.ErrUnsupported }
	t.Cleanup(func() { exchange = old })
	s := newServer(t)
	s.Add(t, "0.2.0")
	s.Add(t, "0.3.0")
	dir := updatetest.Install(t, "0.1.0")
	for _, v := range [][2]string{{"0.2.0", "0.1.0"}, {"0.3.0", "0.2.0"}} {
		if err := s.updater(t).InstallTarball(t.Context(), dir, mustVersion(t, v[0])); err != nil {
			t.Fatal(err)
		}
		check(t, dir, v[0], v[1])
	}
	if v, err := Rollback(t.Context(), dir); err != nil || v != "0.2.0" {
		t.Errorf("rollback: %q, %v", v, err)
	}
	check(t, dir, "0.2.0", "0.3.0")

	// The second rename fails: the old version comes back.
	parent := filepath.Dir(dir)
	if err := swap(dir, filepath.Join(parent, "none"), OldDir(dir), filepath.Join(parent, "trash")); err == nil {
		t.Error("swap gives no error")
	}
	check(t, dir, "0.2.0", "0.3.0")
}

func TestRollbackErrors(t *testing.T) {
	dir := updatetest.Install(t, "0.1.0")
	if _, err := Rollback(t.Context(), dir); !errors.Is(err, ErrNoRollback) {
		t.Errorf("with no old version: %v", err)
	}
	if err := os.Mkdir(OldDir(dir), 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := Rollback(t.Context(), dir); err == nil || errors.Is(err, ErrNoRollback) {
		t.Errorf("with an empty folder: %v", err)
	}
	if got, err := programVersion(t.Context(), dir+"/sandpit"); got != "0.1.0" {
		t.Errorf("version %q, %v", got, err)
	}
}

// TestBadRelease checks that no bad release changes the install.
func TestBadRelease(t *testing.T) {
	name := TarballName(mustVersion(t, "0.2.0"))
	for _, c := range []struct {
		name   string
		change func(t *testing.T, s *server, u *Updater)
		want   string
	}{
		{"no release", func(_ *testing.T, s *server, _ *Updater) { s.Remove("0.2.0", "checksums.txt") }, errNotFound.Error()},
		{"no signature", func(_ *testing.T, s *server, _ *Updater) { s.Remove("0.2.0", "checksums.txt.sig") }, "has no signature"},
		{"another key", func(t *testing.T, s *server, _ *Updater) { s.Key = updatetest.NewSigner(t); s.Sign(t, "0.2.0") }, "another key made it"},
		{"changed checksums", func(_ *testing.T, s *server, _ *Updater) {
			s.Set("0.2.0", "checksums.txt", append(s.Get("0.2.0", "checksums.txt"), '\n'))
		}, "possibly not from the Sandpit project"},
		{"the signed files of an old release", func(t *testing.T, s *server, _ *Updater) {
			s.Add(t, "0.1.5")
			for _, f := range []string{"checksums.txt", "checksums.txt.sig"} {
				s.Set("0.2.0", f, s.Get("0.1.5", f))
			}
		}, "has no file " + name},
		{"a cut download", func(_ *testing.T, s *server, _ *Updater) {
			data := s.Get("0.2.0", name)
			s.Set("0.2.0", name, data[:len(data)-10])
		}, "does not agree with its SHA-256"},
		{"no download", func(_ *testing.T, s *server, _ *Updater) {
			s.SetStatus("/releases/download/v0.2.0/"+name, http.StatusForbidden)
		}, "403 Forbidden"},
		{"programs of another version", func(t *testing.T, s *server, _ *Updater) {
			s.Set("0.2.0", name, updatetest.Tar(t, updatetest.Release("0.2.0", "0.1.7")))
			s.Sign(t, "0.2.0")
		}, `have the version "0.1.7"`},
		{"programs that do not run", func(t *testing.T, s *server, _ *Updater) {
			e := updatetest.Release("0.2.0", "0.2.0")
			e[2].Text = "#!/bin/sh\nexit 3\n"
			s.Set("0.2.0", name, updatetest.Tar(t, e))
			s.Sign(t, "0.2.0")
		}, "does not work on this computer"},
		{"not complete", func(t *testing.T, s *server, _ *Updater) {
			s.Set("0.2.0", name, updatetest.Tar(t, updatetest.Release("0.2.0", "0.2.0")[:4]))
			s.Sign(t, "0.2.0")
		}, "does not have the files of a release"},
		{"no key", func(_ *testing.T, _ *server, u *Updater) { u.Keys = nil }, ErrNoKey.Error()},
	} {
		t.Run(c.name, func(t *testing.T) {
			s := newServer(t)
			s.Add(t, "0.2.0")
			dir := updatetest.Install(t, "0.1.0")
			u := s.updater(t)
			c.change(t, s, u)
			if err := u.InstallTarball(t.Context(), dir, mustVersion(t, "0.2.0")); err == nil || !strings.Contains(err.Error(), c.want) {
				t.Errorf("InstallTarball: %v, want %q", err, c.want)
			}
			check(t, dir, "0.1.0", "")
		})
	}
}

func TestCosign(t *testing.T) {
	s := newServer(t)
	s.Add(t, "0.2.0")
	s.Set("0.2.0", "checksums.txt.sigstore.json", []byte("bundle"))
	dir := updatetest.Install(t, "0.1.0")
	log := filepath.Join(t.TempDir(), "log")
	cosign := filepath.Join(t.TempDir(), "cosign")
	write := func(end string) {
		if err := os.WriteFile(cosign, []byte("#!/bin/sh\necho \"$*\" >'"+log+"'\ncat \"$3\" >>'"+log+"'\n"+end+"\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	u := s.updater(t)
	u.Keys, u.Cosign = nil, cosign
	write("echo made-up error; exit 1")
	if err := u.InstallTarball(t.Context(), dir, mustVersion(t, "0.2.0")); err == nil || !strings.Contains(err.Error(), "cosign says: made-up error") {
		t.Errorf("a wrong signature: %v", err)
	}
	check(t, dir, "0.1.0", "")
	write("exit 0")
	if err := u.InstallTarball(t.Context(), dir, mustVersion(t, "0.2.0")); err != nil {
		t.Fatal(err)
	}
	check(t, dir, "0.2.0", "0.1.0")
	got, err := os.ReadFile(log)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(got), "release.yml@refs/tags/v0.2.0 ") || !strings.HasSuffix(string(got), "\nbundle") {
		t.Errorf("cosign got %s", got)
	}
}

func TestUnpack(t *testing.T) {
	const top = "sandpit_1.0.0"
	for _, c := range []struct {
		name string
		e    updatetest.Entry
	}{
		{"another folder", entry(tar.TypeReg, "other/x", "x", 0o644)},
		{"a folder with a longer name", entry(tar.TypeReg, top+"x/x", "x", 0o644)},
		{"above", entry(tar.TypeReg, top+"/../../x", "x", 0o644)},
		{"absolute", entry(tar.TypeReg, "/"+top+"/x", "x", 0o644)},
		{"a link", entry(tar.TypeSymlink, top+"/lib", "/etc", 0o777)},
		{"another git-remote-sandpit", entry(tar.TypeSymlink, top+"/git-remote-sandpit", "/bin/sh", 0o777)},
		{"a hard link", entry(tar.TypeLink, top+"/x", "/etc/passwd", 0o644)},
		{"a device", entry(tar.TypeChar, top+"/x", "", 0o644)},
	} {
		dir := t.TempDir()
		file := filepath.Join(dir, "x.tar.gz")
		if err := os.WriteFile(file, updatetest.Tar(t, []updatetest.Entry{c.e}), 0o600); err != nil {
			t.Fatal(err)
		}
		in := filepath.Join(dir, "in")
		if err := os.Mkdir(in, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := unpack(t.Context(), file, in, top); err == nil {
			t.Errorf("%s: unpack takes it", c.name)
		}
		var got []string
		_ = filepath.WalkDir(dir, func(p string, d os.DirEntry, _ error) error {
			if !d.IsDir() && p != file {
				got = append(got, p)
			}
			return nil
		})
		if len(got) > 0 {
			t.Errorf("%s: unpack made %q", c.name, got)
		}
	}
	// The same file two times.
	dir := t.TempDir()
	file := filepath.Join(dir, "x.tar.gz")
	e := entry(tar.TypeReg, top+"/x", "x", 0o644)
	if err := os.WriteFile(file, updatetest.Tar(t, []updatetest.Entry{e, e}), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := unpack(t.Context(), file, dir, top); err == nil {
		t.Error("unpack takes a file two times")
	}
}

func FuzzUnpack(f *testing.F) {
	f.Add("sandpit_1.0.0/x", "y", byte(tar.TypeReg))
	f.Add("sandpit_1.0.0/git-remote-sandpit", "sandpit", byte(tar.TypeSymlink))
	f.Add("sandpit_1.0.0/../x", "y", byte(tar.TypeReg))
	f.Fuzz(func(t *testing.T, name, text string, typ byte) {
		var buf bytes.Buffer
		gz := gzip.NewWriter(&buf)
		w := tar.NewWriter(gz)
		h := &tar.Header{Typeflag: typ, Name: name, Mode: 0o644}
		if typ == tar.TypeReg {
			h.Size = int64(len(text))
		} else {
			h.Linkname = text
		}
		if w.WriteHeader(h) != nil {
			return
		}
		if typ == tar.TypeReg {
			_, _ = io.WriteString(w, text)
		}
		if w.Close() != nil || gz.Close() != nil {
			return
		}
		dir := t.TempDir()
		in, file := filepath.Join(dir, "in"), filepath.Join(dir, "x.tar.gz")
		if err := errors.Join(os.Mkdir(in, 0o755), os.WriteFile(file, buf.Bytes(), 0o600)); err != nil {
			t.Fatal(err)
		}
		_ = unpack(context.Background(), file, in, "sandpit_1.0.0")
		for d, want := range map[string]string{dir: "in x.tar.gz", in: "sandpit_1.0.0"} {
			entries, err := os.ReadDir(d)
			if err != nil {
				t.Fatal(err)
			}
			for _, e := range entries {
				if !slices.Contains(strings.Fields(want), e.Name()) {
					t.Errorf("unpack of %q made %q in %s", name, e.Name(), d)
				}
			}
		}
	})
}

// TestSwapFailure checks that the install stays complete when a rename
// fails, with and without the exchange of the kernel.
func TestSwapFailure(t *testing.T) {
	dir := updatetest.Install(t, "0.1.0")
	next := updatetest.Install(t, "0.2.0")
	parent := filepath.Dir(dir)
	in := filepath.Join(parent, "next")
	if err := os.Rename(next, in); err != nil {
		t.Fatal(err)
	}
	// The trash is in a folder that does not exist, so the old files of
	// OldDir cannot move.
	if err := os.CopyFS(OldDir(dir), os.DirFS(dir)); err == nil {
		t.Log("the old folder has a copy")
	} else if err := os.MkdirAll(OldDir(dir), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := swap(dir, in, OldDir(dir), filepath.Join(parent, "none", "old")); err == nil {
		t.Fatal("swap gives no error")
	}
	for d, want := range map[string]string{dir: "0.1.0", in: "0.2.0"} {
		if got, err := programVersion(t.Context(), filepath.Join(d, "sandpit")); err != nil || got != want {
			t.Errorf("%s has the version %q (%v), want %s", d, got, err, want)
		}
	}

	// The way with no exchange.
	steps := [][2]string{{dir, dir + ".x"}, {filepath.Join(parent, "none"), dir}}
	if err := renames(steps); err == nil {
		t.Fatal("renames gives no error")
	}
	if got, err := programVersion(t.Context(), filepath.Join(dir, "sandpit")); err != nil || got != "0.1.0" {
		t.Errorf("after renames: %q, %v", got, err)
	}
}

func TestCheckTarball(t *testing.T) {
	s := newServer(t)
	s.Add(t, "0.2.0")
	dir := updatetest.Install(t, "0.1.0")
	v := mustVersion(t, "0.2.0")
	u := s.updater(t)

	// A second update at the same time.
	unlock, err := lock(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := u.InstallTarball(t.Context(), dir, v); !errors.Is(err, ErrBusy) {
		t.Errorf("a second update: %v", err)
	}
	unlock()

	// Files of the user in the folder.
	for _, f := range []string{"my-tool", "lib/python3"} {
		p := filepath.Join(dir, f)
		if err := os.WriteFile(p, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		if err := u.InstallTarball(t.Context(), dir, v); err == nil || !strings.Contains(err.Error(), "would remove them: "+f) {
			t.Errorf("with the file %s: %v", f, err)
		}
		if err := os.Remove(p); err != nil {
			t.Fatal(err)
		}
	}
	if err := CheckTarball(filepath.Dir(dir)); err == nil {
		t.Error("CheckTarball takes another folder")
	}

	if os.Getuid() == 0 {
		// Root does not replace the files of another user.
		if err := os.Chown(dir, 4242, 4242); err != nil {
			t.Fatal(err)
		}
		var pe *PermissionError
		if err := u.InstallTarball(t.Context(), dir, v); !errors.As(err, &pe) || pe.Owner != "4242" {
			t.Errorf("the folder of another user: %v", err)
		}
		if err := os.Chown(dir, 0, 0); err != nil {
			t.Fatal(err)
		}
	} else {
		parent := filepath.Dir(dir)
		if err := os.Chmod(parent, 0o555); err != nil {
			t.Fatal(err)
		}
		var pe *PermissionError
		if err := u.InstallTarball(t.Context(), dir, v); !errors.As(err, &pe) || pe.Owner != "" {
			t.Errorf("a folder with no write access: %v", err)
		}
		if err := os.Chmod(parent, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	check(t, dir, "0.1.0", "")

	// Ctrl-C.
	ctx, cancel := context.WithCancel(t.Context())
	u.Progress = func(int64, int64) { cancel() }
	if err := u.InstallTarball(ctx, dir, v); !errors.Is(err, context.Canceled) {
		t.Errorf("after Ctrl-C: %v", err)
	}
	check(t, dir, "0.1.0", "")
}

// runningArg makes the test program the program of TestRunningProgram.
const runningArg = "running-program"

func TestMain(m *testing.M) {
	if len(os.Args) == 2 && os.Args[1] == runningArg {
		// Each line that comes back shows that the program still runs.
		_, err := io.Copy(os.Stdout, os.Stdin)
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			syscall.Exit(1)
		}
		// syscall.Exit, because os.Exit of a test program with coverage
		// writes a warning.
		syscall.Exit(0)
	}
	os.Exit(m.Run())
}

// TestRunningProgram checks that a program that runs stays good after two
// updates, which remove its folder. The sandboxes need this. The program is a
// copy of this test program. A copy of a system tool is not sure to run: for
// example, the sleep of Ubuntu 26.04 is one program with all tools, which
// takes the tool from its file name.
func TestRunningProgram(t *testing.T) {
	s := newServer(t)
	s.Add(t, "0.2.0")
	s.Add(t, "0.3.0")
	dir := updatetest.Install(t, "0.1.0")
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(self)
	if err != nil {
		t.Fatal(err)
	}
	program := filepath.Join(dir, "sandpit-vmm")
	if err := os.WriteFile(program, data, 0o755); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(program, runningArg)
	cmd.Stderr = os.Stderr
	in, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer cmd.Process.Kill()
	out := bufio.NewReader(stdout)
	echo := func(text string) {
		t.Helper()
		if _, err := io.WriteString(in, text+"\n"); err != nil {
			t.Fatalf("%s: the program does not read: %v", text, err)
		}
		if got, err := out.ReadString('\n'); err != nil || got != text+"\n" {
			t.Fatalf("%s: the program gives %q, %v", text, got, err)
		}
	}
	echo("before the updates")
	for _, v := range []string{"0.2.0", "0.3.0"} {
		if err := s.updater(t).InstallTarball(t.Context(), dir, mustVersion(t, v)); err != nil {
			t.Fatal(err)
		}
		echo("after the update to " + v)
	}
	in.Close()
	if err := cmd.Wait(); err != nil {
		t.Errorf("the program ended: %v", err)
	}
}

func TestPackage(t *testing.T) {
	s := newServer(t)
	arch := map[string]string{"amd64": "x86_64", "arm64": "aarch64"}[runtime.GOARCH]
	if arch == "" {
		t.Skip("no packages for " + runtime.GOARCH)
	}
	deb, rpm := "sandpit_0.3.0-rc.1_"+runtime.GOARCH+".deb", "sandpit-0.3.0-rc.1-1."+arch+".rpm"
	s.Set("0.3.0-rc.1", deb, []byte("deb"))
	s.Set("0.3.0-rc.1", rpm, []byte("rpm"))
	s.Sign(t, "0.3.0-rc.1")
	u := s.updater(t)
	dir := filepath.Join(t.TempDir(), "updates")
	for _, c := range []struct {
		kind Kind
		want string
	}{{KindDeb, deb}, {KindRPM, rpm}} {
		kind, want := c.kind, c.want
		file, err := u.Package(t.Context(), kind, mustVersion(t, "0.3.0-rc.1"), dir)
		if err != nil || file != filepath.Join(dir, want) {
			t.Fatalf("%s: %q, %v", kind, file, err)
		}
		if entries, err := os.ReadDir(dir); err != nil || len(entries) != 1 {
			t.Errorf("the folder has %v, %v", entries, err)
		}
	}
	if _, err := u.Package(t.Context(), KindDeb, mustVersion(t, "0.9.0"), dir); err == nil {
		t.Error("Package gives a release that does not exist")
	}

	// The second time, the package is there already.
	downloads := func() (n int) {
		for _, p := range s.Paths() {
			if strings.HasSuffix(p, ".rpm") {
				n++
			}
		}
		return n
	}
	n := downloads()
	if _, err := u.Package(t.Context(), KindRPM, mustVersion(t, "0.3.0-rc.1"), dir); err != nil || downloads() != n {
		t.Errorf("Package downloads the same file again (%v)", err)
	}
	if err := os.WriteFile(filepath.Join(dir, rpm), []byte("damaged"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := u.Package(t.Context(), KindRPM, mustVersion(t, "0.3.0-rc.1"), dir); err != nil || downloads() != n+1 {
		t.Errorf("Package does not replace a damaged file (%v)", err)
	}
	if data, err := os.ReadFile(filepath.Join(dir, rpm)); err != nil || string(data) != "rpm" {
		t.Errorf("the package: %q, %v", data, err)
	}
	// An error leaves no part of a file.
	s.Set("0.3.0-rc.1", rpm, []byte("changed"))
	if err := os.RemoveAll(dir); err != nil {
		t.Fatal(err)
	}
	if _, err := u.Package(t.Context(), KindRPM, mustVersion(t, "0.3.0-rc.1"), dir); err == nil {
		t.Error("Package gives a file with a wrong SHA-256")
	}
	if entries, err := os.ReadDir(dir); err != nil || len(entries) != 0 {
		t.Errorf("after an error, the folder has %v, %v", entries, err)
	}
	if _, err := u.Package(t.Context(), KindBrew, mustVersion(t, "0.3.0-rc.1"), dir); err == nil {
		t.Error("Package gives a file for Homebrew")
	}
}

func TestDetect(t *testing.T) {
	dir := updatetest.Install(t, "0.1.0")
	owner := ""
	h := Host{GOOS: "linux",
		LookPath: func(n string) (string, error) { return "/usr/bin/" + n, nil },
		Run: func(name string, _ ...string) (string, error) {
			if name == owner {
				return "sandpit: /usr/bin/sandpit", nil
			}
			return "", fmt.Errorf("%s: no package", name)
		}}
	for _, c := range []struct {
		goos, program, build, owner string
		want                        Kind
	}{
		{"linux", "/usr/bin/sandpit", "0.1.0", "dpkg-query", KindDeb},
		{"linux", "/usr/bin/sandpit", "0.1.0", "rpm", KindRPM},
		{"linux", "/usr/bin/sandpit", "0.1.0", "pacman", KindPacman},
		{"linux", "/usr/bin/sandpit", "0.1.0", "", KindUnknown},
		{"linux", "/usr/local/bin/sandpit", "0.1.0", "dpkg-query", KindUnknown},
		{"linux", "/usr/local/bin/sandpit", "0.1.0-3-gabcdef0", "", KindSource},
		{"linux", "/nix/store/abc-sandpit-0.1.0/bin/sandpit", "0.1.0", "", KindNix},
		{"linux", "/home/linuxbrew/.linuxbrew/Cellar/sandpit/0.1.0/bin/sandpit", "0.1.0", "", KindBrew},
		{"darwin", "/opt/homebrew/Cellar/sandpit/0.1.0/bin/sandpit", "0.1.0", "", KindBrew},
		{"darwin", "/Applications/Sandpit.app/Contents/MacOS/sandpit", "0.1.0", "", KindApp},
		{"windows", `C:\Program Files\Sandpit\bin\sandpit.exe`, "0.1.0", "", KindWindows},
		{"windows", `C:\src\sandpit\out\sandpit.exe`, "0.1.0-dev", "", KindSource},
		{"linux", dir + "/sandpit", "0.1.0", "", KindTarball},
	} {
		h.GOOS, owner = c.goos, c.owner
		got := Detect(h, c.program, c.build)
		if got.Kind != c.want || got.Program != c.program || (got.Dir != "") != (c.want == KindTarball) {
			t.Errorf("Detect(%s, %s, %s) = %+v, want %s", c.goos, c.program, c.build, got, c.want)
		}
	}
}

// TestReleaseFiles checks that otherFiles knows each file that GoReleaser
// puts into the tarball. A file that it does not know would stop the
// updates of the users.
func TestReleaseFiles(t *testing.T) {
	data, err := os.ReadFile(filepath.Join("..", "..", ".goreleaser.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	var c struct {
		Archives []struct {
			IDs   []string `yaml:"ids"`
			Files []struct {
				Src, Dst    string
				StripParent bool `yaml:"strip_parent"`
			}
		}
	}
	if err := yaml.Unmarshal(data, &c); err != nil {
		t.Fatal(err)
	}
	if len(c.Archives) != 1 || len(c.Archives[0].IDs) == 0 {
		t.Fatalf("archives: %+v", c.Archives)
	}
	names := slices.Clone(c.Archives[0].IDs)
	for _, f := range c.Archives[0].Files {
		p := f.Dst
		if p == "" {
			if p = f.Src; f.StripParent {
				p = filepath.Base(p)
			}
		}
		p, _, _ = strings.Cut(p, "/")
		names = append(names, p)
	}
	for _, n := range names {
		if !slices.Contains(releaseFiles, n) && !strings.HasPrefix(n, "sandpit-credential-") {
			t.Errorf(".goreleaser.yaml puts %s into the tarball: add it to releaseFiles", n)
		}
	}
}
