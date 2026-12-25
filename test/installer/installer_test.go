//go:build unix

package installer

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/creack/pty"
)

// script is the installer. The tests in containers have no repository, so
// SANDPIT_INSTALLER_SCRIPT can name another path.
func script(t *testing.T) string {
	t.Helper()
	p := os.Getenv("SANDPIT_INSTALLER_SCRIPT")
	if p == "" {
		p = filepath.Join("..", "..", "scripts", "install.sh")
	}
	data, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

// noKeys is the installer with no public key of a release. The releases of
// the tests have no signature, and the project can add its key at any time.
// The tests of the signature put their own keys into the script.
func noKeys(t *testing.T) string {
	t.Helper()
	return withKeys(t, script(t))
}

// shells returns the shells to test, as command lines.
func shells(t *testing.T) [][]string {
	t.Helper()
	if s := os.Getenv("SANDPIT_INSTALLER_SH"); s != "" {
		return [][]string{strings.Fields(s)}
	}
	out := [][]string{{"sh"}}
	for _, s := range [][]string{{"dash"}, {"bash", "--posix"}, {"busybox", "sh"}, {"zsh", "--emulate", "sh"}, {"ksh"}, {"mksh"}, {"yash", "--posixly-correct"}} {
		if _, err := exec.LookPath(s[0]); err == nil {
			out = append(out, s)
		}
	}
	return out
}

// fakeProgram is a sandpit program that writes its arguments to a file.
const fakeProgram = `#!/bin/sh
if [ "$1" = --version ]; then
	echo "sandpit version @VERSION@ (0123456789ab)"
	exit
fi
# "sandpit host use" selected another computer.
host=${SANDPIT_HOST:-selected}
if [ "$1" = --host ]; then
	host=$2
	shift 2
fi
if [ "$host" = local ]; then
	echo "sandpit $*" >>"$FAKE_LOG"
else
	echo "sandpit on another host: $*" >>"$FAKE_LOG"
fi
case "$1" in
ls) [ ! -f "$FAKE_LOG.running" ] || cat "$FAKE_LOG.running" ;;
stop) rm -f "$FAKE_LOG.running" ;;
daemon)
	case "$2" in
	status)
		[ ! -f "$FAKE_LOG.stopped" ] || exit 1
		[ ! -f "$FAKE_LOG.status" ] || cat "$FAKE_LOG.status"
		;;
	stop)
		if [ -f "$FAKE_LOG.hangs" ]; then
			echo 'Error: the daemon (PID 7) did not stop within 15 seconds' >&2
			exit 1
		fi
		;;
	uninstall)
		if [ -f "$FAKE_LOG.refused" ]; then
			cat "$FAKE_LOG.refused" >&2
			exit 125
		fi
		;;
	esac
	;;
setup)
	printf 'Setup question? '
	read -r answer
	echo "setup got: $answer, LC_ALL=${LC_ALL-unset}"
	[ "$answer" != fail ]
	;;
esac
`

// tarball makes the tarball of a release with fake programs.
func tarball(t *testing.T, version, goos, arch string) []byte {
	t.Helper()
	top := fmt.Sprintf("sandpit_%s_%s_%s", version, goos, arch)
	program := strings.ReplaceAll(fakeProgram, "@VERSION@", version)
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	w := tar.NewWriter(gz)
	add := func(name, text string, mode int64) {
		if err := w.WriteHeader(&tar.Header{Typeflag: tar.TypeReg, Name: top + "/" + name, Mode: mode, Size: int64(len(text)), Uid: 4242, Gid: 4242}); err != nil {
			t.Fatal(err)
		}
		if _, err := io.WriteString(w, text); err != nil {
			t.Fatal(err)
		}
	}
	add("sandpit", program, 0o755)
	add("sandpitd", "#!/bin/sh\n", 0o755)
	add("sandpit-vmm", "#!/bin/sh\n", 0o755)
	add("sandpit-init", "#!/bin/sh\n", 0o755)
	add("LICENSE", "licence\n", 0o644)
	add("lib/sandpit/runsc", "runsc "+version+"\n", 0o755)
	if err := w.WriteHeader(&tar.Header{Typeflag: tar.TypeSymlink, Name: top + "/git-remote-sandpit", Linkname: "sandpit", Mode: 0o777}); err != nil {
		t.Fatal(err)
	}
	if err := errors.Join(w.Close(), gz.Close()); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// server is a stand-in for the releases of GitHub.
type server struct {
	*httptest.Server
	mu sync.Mutex
	// files have the files of each version, by "VERSION/NAME".
	files map[string][]byte
	// latest is the version of the latest release, or empty.
	latest string
	// status is the answer for a path, in place of the file.
	status map[string]int
	seen   []string
}

func newServer(t *testing.T) *server {
	s := &server{files: map[string][]byte{}, status: map[string]int{}}
	s.Server = httptest.NewServer(s)
	t.Cleanup(s.Close)
	return s
}

// ServeHTTP answers as GitHub does: latest/download is a redirect.
func (s *server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.seen = append(s.seen, r.URL.Path)
	p := strings.TrimPrefix(r.URL.Path, "/releases/")
	if code := s.status[p]; code != 0 {
		http.Error(w, "made-up error", code)
		return
	}
	if name, ok := strings.CutPrefix(p, "latest/download/"); ok {
		if s.latest == "" {
			http.NotFound(w, r)
			return
		}
		http.Redirect(w, r, "/releases/download/v"+s.latest+"/"+name, http.StatusFound)
		return
	}
	data, ok := s.files[strings.TrimPrefix(p, "download/v")]
	if !ok {
		http.NotFound(w, r)
		return
	}
	_, _ = w.Write(data)
}

func (s *server) requests() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.seen)
}

// set changes a file of a release. nil removes it.
func (s *server) set(version, name string, data []byte) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if data == nil {
		delete(s.files, version+"/"+name)
		return
	}
	s.files[version+"/"+name] = data
}

func (s *server) get(version, name string) []byte {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.files[version+"/"+name]
}

// checksums writes checksums.txt for the files of a release.
func (s *server) checksums(version string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var lines []string
	for _, key := range slices.Sorted(maps.Keys(s.files)) {
		name, ok := strings.CutPrefix(key, version+"/")
		if !ok || strings.HasPrefix(name, "checksums.txt") {
			continue
		}
		sum := sha256.Sum256(s.files[key])
		lines = append(lines, hex.EncodeToString(sum[:])+"  "+name+"\n")
	}
	s.files[version+"/checksums.txt"] = []byte(strings.Join(lines, ""))
}

// archives returns the names of the tarballs of this computer: for each
// architecture, because a shell under Rosetta sees another one than Go.
func archives(version string) []string {
	var out []string
	for _, arch := range []string{"amd64", "arm64"} {
		out = append(out, fmt.Sprintf("sandpit_%s_%s_%s.tar.gz", version, runtime.GOOS, arch))
	}
	return out
}

// release adds a release with the tarballs of Linux and of this computer,
// and makes it the latest one.
func (s *server) release(t *testing.T, version string) {
	t.Helper()
	for _, goos := range []string{"linux", runtime.GOOS} {
		for _, arch := range []string{"amd64", "arm64"} {
			s.set(version, fmt.Sprintf("sandpit_%s_%s_%s.tar.gz", version, goos, arch), tarball(t, version, goos, arch))
		}
	}
	s.set(version, "sandpit-guest-src_"+version+".tar", []byte("source"))
	s.checksums(version)
	s.latest = version
}

// tools are the programs that the script uses. The PATH of a run has only
// links to them, and the stand-ins of the test. So a test knows if the
// script finds, for example, apt-get, sudo or cosign.
var tools = []string{
	"awk", "basename", "cat", "chmod", "dirname", "grep", "gzip", "head", "id", "ln", "mkdir", "mktemp",
	"mv", "readlink", "rm", "sed", "sh", "tail", "tar", "tr", "uname",
}

// optional are the tools that some computers do not have. The script does
// without them. Each shell has the commands of the second line. But POSIX
// lets a shell use them only when PATH also has them, and yash does this.
var optional = []string{"getconf", "openssl", "sha256sum", "shasum", "sw_vers", "sysctl",
	"[", "echo", "false", "kill", "printf", "pwd", "test", "true"}

// host is a made-up computer for the script: a home folder and a PATH.
type host struct {
	t         *testing.T
	s         *server
	sh        []string
	home, bin string
	script    string
	env       []string
	fakes     []string // the names of the stand-ins
}

func newHost(t *testing.T, s *server, sh []string, more ...string) *host {
	t.Helper()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	h := &host{t: t, s: s, sh: sh, home: filepath.Join(root, "home"), bin: filepath.Join(root, "bin"), script: noKeys(t)}
	for _, d := range []string{h.home, h.bin, filepath.Join(root, "tmp")} {
		if err := os.Mkdir(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for _, tool := range slices.Concat(tools, optional, more) {
		h.link(tool)
	}
	h.env = []string{"HOME=" + h.home, "PATH=" + h.path(), "TMPDIR=" + filepath.Join(root, "tmp"), "SHELL=/bin/bash", "USER=user",
		"FAKE_LOG=" + h.log(), "SANDPIT_INSTALL_URL=" + s.URL + "/releases", "no_proxy=127.0.0.1", "NO_PROXY=127.0.0.1"}
	return h
}

func (h *host) log() string { return filepath.Join(h.home, "..", "log") }

// link puts a program of this computer into the PATH of the script. A
// program in PATH can be a wrapper that runs the next program with its name.
// So the second one that PATH has gets a link in the folder bin.1, and so on.
func (h *host) link(name string) {
	h.t.Helper()
	n := 0
	for _, dir := range filepath.SplitList(os.Getenv("PATH")) {
		p := filepath.Join(dir, name)
		if fi, err := os.Stat(p); err != nil || !fi.Mode().IsRegular() || fi.Mode()&0o111 == 0 || !filepath.IsAbs(p) {
			continue
		}
		if err := os.MkdirAll(h.dir(n), 0o755); err != nil {
			h.t.Fatal(err)
		}
		if err := os.Symlink(p, filepath.Join(h.dir(n), name)); err != nil {
			h.t.Fatal(err)
		}
		if n++; n == binDirs {
			break
		}
	}
	if n == 0 && !slices.Contains(optional, name) {
		h.t.Skipf("this computer has no %s", name)
	}
}

// binDirs is the number of folders in the PATH of the script.
const binDirs = 4

func (h *host) dir(n int) string {
	if n == 0 {
		return h.bin
	}
	return fmt.Sprintf("%s.%d", h.bin, n)
}

// path is the PATH of the script.
func (h *host) path() string {
	var dirs []string
	for n := range binDirs {
		dirs = append(dirs, h.dir(n))
	}
	return strings.Join(dirs, ":")
}

// unlink removes a program from the PATH of the script.
func (h *host) unlink(name string) {
	h.t.Helper()
	for n := range binDirs {
		if err := os.Remove(filepath.Join(h.dir(n), name)); err != nil && !errors.Is(err, fs.ErrNotExist) {
			h.t.Fatal(err)
		}
	}
}

// fake puts a stand-in for a program into the PATH of the script.
func (h *host) fake(name, text string) {
	h.t.Helper()
	h.unlink(name)
	if err := os.WriteFile(filepath.Join(h.bin, name), []byte("#!/bin/sh\n"+text+"\n"), 0o755); err != nil {
		h.t.Fatal(err)
	}
	if !slices.Contains(h.fakes, name) {
		h.fakes = append(h.fakes, name)
	}
}

// functions makes the shell use the stand-ins. The BusyBox shell of Debian
// and Ubuntu runs its own uname, id and mv, and does not look for them in
// PATH. But a function comes first in each shell. BusyBox has no command with
// a hyphen that a test replaces, and such a name cannot be a function.
func (h *host) functions() string {
	if filepath.Base(h.sh[0]) != "busybox" {
		return ""
	}
	var b strings.Builder
	for _, name := range h.fakes {
		p := filepath.Join(h.bin, name)
		if _, err := os.Stat(p); err == nil && !strings.Contains(name, "-") {
			fmt.Fprintf(&b, "%s() { %s \"$@\"; }\n", name, quote(p))
		}
	}
	return b.String()
}

// command makes the command that runs a script as "curl | sh" does: the
// script comes from the standard input.
func (h *host) command(ctx context.Context, text string, args ...string) *exec.Cmd {
	h.t.Helper()
	argv := append(slices.Clone(h.sh), "-s", "--")
	p, err := exec.LookPath(argv[0])
	if err != nil {
		h.t.Fatal(err)
	}
	cmd := exec.CommandContext(ctx, p, append(argv[1:], args...)...)
	cmd.Env = h.env
	cmd.Dir = h.home
	cmd.Stdin = strings.NewReader(h.functions() + text)
	return cmd
}

// run runs the script with no terminal, and returns its output and its exit
// code.
func (h *host) run(args ...string) (string, int) { return h.runText(h.script, args...) }

func (h *host) runText(text string, args ...string) (string, int) {
	h.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	cmd := h.command(ctx, text, args...)
	// A new session has no terminal, also when the tests run in one.
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	out, err := cmd.CombinedOutput()
	var ee *exec.ExitError
	if err != nil && !errors.As(err, &ee) {
		h.t.Fatalf("run the script: %v\n%s", err, out)
	}
	return string(out), cmd.ProcessState.ExitCode()
}

// mustRun runs the script, and checks the exit code and parts of the output.
func (h *host) mustRun(code int, want []string, args ...string) string {
	h.t.Helper()
	out, got := h.run(args...)
	h.check(out, got, code, want)
	return out
}

func (h *host) check(out string, got, code int, want []string) {
	h.t.Helper()
	if got != code {
		h.t.Fatalf("exit code %d, want %d:\n%s", got, code, out)
	}
	for _, w := range want {
		if !strings.Contains(out, w) {
			h.t.Fatalf("the output has no %q:\n%s", w, out)
		}
	}
}

// version runs an installed program.
func (h *host) version(program string) string {
	h.t.Helper()
	out, err := exec.Command(program, "--version").Output()
	if err != nil {
		h.t.Fatalf("%s: %v", program, err)
	}
	return strings.Fields(string(out))[2]
}

// calls returns the commands that the fake sandpit got.
func (h *host) calls() []string {
	data, _ := os.ReadFile(h.log())
	return strings.Split(strings.TrimSpace(string(data)), "\n")
}

// tree lists the files below a folder.
func tree(t *testing.T, dir string) []string {
	t.Helper()
	var out []string
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if p != dir {
			rel, _ := filepath.Rel(dir, p)
			out = append(out, rel)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// noLeftovers checks that no temporary file stays.
func (h *host) noLeftovers() {
	h.t.Helper()
	if l := tree(h.t, filepath.Join(h.home, "..", "tmp")); len(l) > 0 {
		h.t.Errorf("temporary files stay: %q", l)
	}
	for _, f := range tree(h.t, h.home) {
		if strings.Contains(f, ".sandpit-new") {
			h.t.Errorf("a temporary folder stays: %s", f)
		}
	}
}

// each runs a test with each shell.
func each(t *testing.T, fn func(t *testing.T, sh []string)) {
	if runtime.GOOS != "linux" && runtime.GOOS != "darwin" {
		t.Skip("the script is for Linux and macOS")
	}
	for _, sh := range shells(t) {
		t.Run(sh[0], func(t *testing.T) { fn(t, sh) })
	}
}

// downloaders returns the download tools that the script can use with the
// shell sh. A BusyBox shell can take its own wget in place of the one in PATH,
// and the script does not use that wget.
func downloaders(t *testing.T, sh []string) []string {
	t.Helper()
	h := newHost(t, newServer(t), sh, "wget")
	if out, _ := h.runText("wget --help 2>&1\nexit\n"); !strings.Contains(out, "--max-redirect") {
		h.mustRun(1, []string{"Install curl with your package manager"}, "--prefix", h.home+"/p")
		return []string{"curl"}
	}
	return []string{"curl", "wget"}
}

// noFile is the message when checksums.txt has no file for this computer.
func noFile(version string) string {
	if runtime.GOOS == "darwin" {
		return "the release " + version + " has no files for macOS"
	}
	return "the release " + version + " has no file sandpit_" + version + "_linux_"
}

// onlyLinux skips the tests of the packages and of glibc.
func onlyLinux(t *testing.T) {
	t.Helper()
	if runtime.GOOS != "linux" {
		t.Skip("this test is for Linux")
	}
}

func TestTarball(t *testing.T) {
	each(t, func(t *testing.T, sh []string) {
		for _, dl := range downloaders(t, sh) {
			t.Run(dl, func(t *testing.T) {
				s := newServer(t)
				s.release(t, "0.1.0")
				h := newHost(t, s, sh, dl)
				prefix := filepath.Join(h.home, "a folder")
				out := h.mustRun(0, []string{"Version: 0.1.0", "Downloading sandpit_0.1.0_" + runtime.GOOS + "_", "The SHA-256 of the download is good.",
					"Sandpit 0.1.0 is installed in " + prefix + "/lib/sandpit.", "To add it, put this line", "sandpit' setup"}, "--prefix", prefix)
				if !strings.Contains(out, `export PATH='`+prefix+`/bin':"$PATH"`) {
					t.Errorf("no line for PATH:\n%s", out)
				}
				for _, link := range []string{"sandpit", "git-remote-sandpit"} {
					if v := h.version(filepath.Join(prefix, "bin", link)); v != "0.1.0" {
						t.Errorf("%s has the version %s", link, v)
					}
				}
				fi, err := os.Stat(filepath.Join(prefix, "lib", "sandpit", "sandpitd"))
				if err != nil || fi.Sys().(*syscall.Stat_t).Uid != uint32(os.Getuid()) {
					t.Errorf("the files do not belong to this user: %v, %v", fi, err)
				}
				h.noLeftovers()

				// The same version again: no download of the tarball.
				n := len(s.requests())
				h.mustRun(0, []string{"Sandpit 0.1.0 is installed already"}, "--prefix="+prefix)
				if got := s.requests()[n:]; len(got) != 2 {
					t.Errorf("requests of the second run: %q", got)
				}

				// A new version keeps the old one.
				s.release(t, "0.2.0-rc.1")
				h.mustRun(0, []string{"Sandpit 0.2.0-rc.1 is installed in"}, "--prefix", prefix)
				if v := h.version(filepath.Join(prefix, "bin", "sandpit")); v != "0.2.0-rc.1" {
					t.Errorf("version %s", v)
				}
				if v := h.version(filepath.Join(prefix, "lib", "sandpit.old", "sandpit")); v != "0.1.0" {
					t.Errorf("the old version is %s", v)
				}

				// The latest release is older than the installed version. An
				// older version comes only with --version.
				s.latest = "0.1.0"
				h.mustRun(0, []string{"It is newer than the latest release"}, "--prefix", prefix)
				h.mustRun(0, []string{"Sandpit 0.1.0 is installed in"}, "--prefix", prefix, "--version", "v0.1.0")
				h.noLeftovers()
			})
		}
	})
}

// TestDefaultPrefix checks the folder of a user with no package manager.
func TestDefaultPrefix(t *testing.T) {
	s := newServer(t)
	s.release(t, "0.1.0")
	h := newHost(t, s, []string{"sh"}, "curl")
	h.fake("id", "echo 1000")
	h.mustRun(0, []string{"Sandpit 0.1.0 is installed in " + h.home + "/.local/lib/sandpit."})
	if v := h.version(filepath.Join(h.home, ".local", "bin", "sandpit")); v != "0.1.0" {
		t.Errorf("version %s", v)
	}

	// With the folder in PATH, the script shows the short command.
	for i, e := range h.env {
		if p, ok := strings.CutPrefix(e, "PATH="); ok {
			h.env[i] = "PATH=" + h.home + "/.local/bin:" + p
		}
	}
	out := h.mustRun(0, []string{"\n  sandpit setup\n"})
	if strings.Contains(out, "PATH") {
		t.Errorf("a message about PATH:\n%s", out)
	}
}

// TestNoRelease checks the message when the project has no release.
func TestNoRelease(t *testing.T) {
	each(t, func(t *testing.T, sh []string) {
		for _, dl := range downloaders(t, sh) {
			t.Run(dl, func(t *testing.T) {
				h := newHost(t, newServer(t), sh, dl)
				h.mustRun(1, []string{"there is no release of Sandpit yet", "install.md#install-from-source"}, "--prefix", h.home+"/p")
				h.mustRun(1, []string{"there is no release of Sandpit with the version 9.9.9"}, "--prefix", h.home+"/p", "--version", "9.9.9")
				if l := tree(t, h.home); len(l) > 0 {
					t.Errorf("files: %q", l)
				}
				h.noLeftovers()
			})
		}
	})
}

// TestWgetMessages checks that the script knows the 404 message of each
// kind of wget, because wget has no exit code for it.
func TestWgetMessages(t *testing.T) {
	for _, c := range []struct{ name, msg, want string }{
		{"GNU wget", "2026-01-02 03:04:05 ERROR 404: Not Found.", "there is no release of Sandpit yet"},
		{"wget2", "HTTP ERROR response 404 Not Found [http://127.0.0.1:404/x]", "there is no release of Sandpit yet"},
		{"BusyBox", "wget: server returned error: HTTP/1.1 404 Not Found", "there is no release of Sandpit yet"},
		{"BusyBox with no option for redirects", "wget: unrecognized option '--max-redirect=0'", "Install curl with your package manager"},
		{"other status", "HTTP ERROR response 500 Internal Server Error [http://127.0.0.1:404/x]", "cannot download "},
		{"no connection", "wget: can't connect to remote host (127.0.0.1): Connection refused", "cannot download "},
	} {
		t.Run(c.name, func(t *testing.T) {
			h := newHost(t, newServer(t), []string{"sh"})
			// wget2 makes a lock file and a folder for its data.
			h.fake("wget", `echo "lock" >"$TMPDIR/.wget-hsts_lck_1000"
mkdir -p "${XDG_DATA_HOME:-$HOME/.local/share}/wget"
echo `+quote(c.msg)+` >&2
exit 8`)
			h.mustRun(1, []string{c.want}, "--prefix", h.home+"/p")
			if l := tree(t, h.home); len(l) > 0 {
				t.Errorf("files: %q", l)
			}
			h.noLeftovers()
		})
	}
}

// TestRedirects checks that a redirect cannot move a download from https to
// http, where a person in the network can change checksums.txt.
func TestRedirects(t *testing.T) {
	each(t, func(t *testing.T, sh []string) {
		for _, dl := range downloaders(t, sh) {
			t.Run(dl, func(t *testing.T) {
				s := newServer(t)
				s.release(t, "0.1.0")
				to := ""
				secure := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					if to != "" {
						http.Redirect(w, r, to+r.URL.Path, http.StatusFound)
						return
					}
					s.ServeHTTP(w, r)
				}))
				defer secure.Close()
				h := newHost(t, s, sh, dl)
				ca := filepath.Join(h.home, "..", "ca.pem")
				if err := os.WriteFile(ca, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: secure.Certificate().Raw}), 0o600); err != nil {
					t.Fatal(err)
				}
				for name, text := range map[string]string{".wgetrc": "ca_certificate = ", ".wget2rc": "ca-certificate = "} {
					if err := os.WriteFile(filepath.Join(h.home, name), []byte(text+ca+"\n"), 0o600); err != nil {
						t.Fatal(err)
					}
				}
				h.env = append(h.env, "SANDPIT_INSTALL_URL="+secure.URL+"/releases", "CURL_CA_BUNDLE="+ca)
				prefix := filepath.Join(h.home, "p")
				// Redirects from https to https, with and with no host.
				h.mustRun(0, []string{"Sandpit 0.1.0 is installed in"}, "--prefix", prefix)

				if err := os.RemoveAll(prefix); err != nil {
					t.Fatal(err)
				}
				n := len(s.requests())
				to = s.URL
				out := h.mustRun(1, []string{"cannot download"}, "--prefix", prefix)
				if got := s.requests()[n:]; len(got) != 0 {
					t.Errorf("requests with http: %q", got)
				}
				if dl == "wget" && !strings.Contains(out, "not an https address: "+s.URL+"/releases/latest/download/checksums.txt") {
					t.Errorf("no reason:\n%s", out)
				}
				if _, err := os.Stat(prefix); !errors.Is(err, fs.ErrNotExist) {
					t.Errorf("files: %v", err)
				}
				// The server sends the script in a circle.
				to = secure.URL
				h.mustRun(1, []string{"cannot download"}, "--prefix", prefix)
			})
		}
	})
}

// TestWgetTerminal checks wget in a terminal: it shows its progress, and the
// script still sees the redirects and the errors.
func TestWgetTerminal(t *testing.T) {
	each(t, func(t *testing.T, sh []string) {
		if !slices.Contains(downloaders(t, sh), "wget") {
			t.Skip("this shell has the wget of BusyBox")
		}
		s := newServer(t)
		s.release(t, "0.1.0")
		h := newHost(t, s, sh, "wget")
		h.fake("id", "echo 0") // root gets no question about PATH
		prefix := filepath.Join(h.home, "p")
		out, code := h.terminal(nil, "--no-setup", "--prefix", prefix, "--version", "9.9.9")
		h.check(out, code, 1, []string{"there is no release of Sandpit with the version 9.9.9"})
		out, code = h.terminal(nil, "--no-setup", "--prefix", prefix)
		h.check(out, code, 0, []string{"Sandpit 0.1.0 is installed in"})
		if text, _ := h.runText("wget --help\nexit\n"); strings.Contains(text, "--show-progress") && !strings.Contains(text, "Wget2") && !strings.Contains(out, "100%") {
			t.Errorf("no progress:\n%s", out)
		}
	})
}

// TestFunctionNames checks that a shell has no alias and no command of its own
// with the name of a function of the script: an alias wins over a function.
// The ksh of macOS has the alias redirect, for example.
func TestFunctionNames(t *testing.T) {
	names := regexp.MustCompile(`(?m)^([a-z_0-9]+)\(\) \{$`)
	each(t, func(t *testing.T, sh []string) {
		h := newHost(t, newServer(t), sh)
		found := names.FindAllStringSubmatch(h.script, -1)
		if len(found) < 20 {
			t.Fatalf("the script has %d functions", len(found))
		}
		text := ""
		for _, f := range found {
			// A command in PATH gives its path: a function wins over it.
			text += "command -v " + f[1] + " | grep -v '^/'\n"
		}
		if out, _ := h.runText(text + "exit\n"); out != "" {
			t.Errorf("the shell has these names already:\n%s", out)
		}
	})
}

// TestRedirectAddress checks the addresses that a redirect can have.
func TestRedirectAddress(t *testing.T) {
	each(t, func(t *testing.T, sh []string) {
		h := newHost(t, newServer(t), sh)
		// The last lines of the script call main.
		functions, _, ok := strings.Cut(h.script, "\nmain() {")
		if !ok {
			t.Fatal("the script has no main")
		}
		for _, c := range []struct{ protocols, from, to, want string }{
			{"=https", "https://github.com/a/b", "https://objects.example.com/x?sig=a%2Fb&c=d", "https://objects.example.com/x?sig=a%2Fb&c=d"},
			{"=https", "https://github.com/a/b", "/c/d", "https://github.com/c/d"},
			{"=https", "https://github.com:8443/a", "//other.example.com/d", "https://other.example.com/d"},
			{"=https", "https://github.com/a", "http://github.com/a", ""},
			{"=https", "https://github.com/a", "http://127.0.0.1:80/a", ""},
			{"=https", "https://github.com/a", "ftp://github.com/a", ""},
			{"=https", "https://github.com/a", "file:///etc/passwd", ""},
			{"=https", "https://github.com/a", "https://github.com@evil.example.com/a", ""},
			{"=https", "https://github.com/a", "https://", ""},
			{"=https", "https://github.com/a", "b", ""},
			{"=https", "https://github.com/a", "--post-file=/etc/passwd", ""},
			{"=http,https", "http://127.0.0.1:80/a", "/b", "http://127.0.0.1:80/b"},
			{"=http,https", "http://127.0.0.1:80/a", "http://localhost:81/b", "http://localhost:81/b"},
			{"=http,https", "http://127.0.0.1:80/a", "http://evil.example.com/b", ""},
			{"=http,https", "http://127.0.0.1:80/a", "http://127.0.0.1:80@evil.example.com/b", ""},
		} {
			text := functions + "\nLC_ALL=C log=$HOME/log protocols='" + c.protocols + "'\n" +
				"printf '  HTTP/1.1 302 Found\\r\\n  Location: %s\\r\\n0 redirections exceeded.\\n' " + quote(c.to) + " >\"$log\"\n" +
				"next_address " + quote(c.from) + " 2>/dev/null || echo refused\nexit\n"
			want := c.want
			if want == "" {
				want = "refused\n"
			}
			if out, _ := h.runText(text); out != want {
				t.Errorf("%s, from %s to %s: %q, want %q", c.protocols, c.from, c.to, out, want)
			}
		}
	})
}

// quote puts a text in single quotes for a shell.
func quote(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }

// TestServerErrors checks that an error of the server is not "no release".
func TestServerErrors(t *testing.T) {
	for _, dl := range downloaders(t, []string{"sh"}) {
		t.Run(dl, func(t *testing.T) {
			s := newServer(t)
			s.release(t, "0.1.0")
			h := newHost(t, s, []string{"sh"}, dl)
			s.status["latest/download/checksums.txt"] = http.StatusForbidden
			out := h.mustRun(1, []string{"cannot download " + s.URL + "/releases/latest/download/checksums.txt", "403"}, "--prefix", h.home+"/p")
			if strings.Contains(out, "no release") {
				t.Errorf("wrong message:\n%s", out)
			}
			// The server gives a page and not the file, for example the page of a proxy.
			delete(s.status, "latest/download/checksums.txt")
			s.set("0.1.0", "checksums.txt", []byte("<html>Sign in</html>\n"))
			h.mustRun(1, []string{"is not the checksum file of a Sandpit release"}, "--prefix", h.home+"/p")
			// No server.
			s.Close()
			h.mustRun(1, []string{"cannot download", "Check your network"}, "--prefix", h.home+"/p")
		})
	}
}

// TestWrongDownload checks that a wrong or cut file changes nothing.
func TestWrongDownload(t *testing.T) {
	s := newServer(t)
	s.release(t, "0.1.0")
	h := newHost(t, s, []string{"sh"}, "curl")
	prefix := filepath.Join(h.home, "p")
	h.mustRun(0, nil, "--prefix", prefix)
	before := tree(t, h.home)

	s.release(t, "0.2.0")
	for _, name := range archives("0.2.0") {
		data := s.get("0.2.0", name)
		s.set("0.2.0", name, data[:len(data)/2])
	}
	h.mustRun(1, []string{"does not agree with its SHA-256", "Nothing is installed."}, "--prefix", prefix)
	if after := tree(t, h.home); !slices.Equal(before, after) || h.version(prefix+"/bin/sandpit") != "0.1.0" {
		t.Errorf("the files changed: %q", after)
	}

	// Correct checksums, but the release has the programs of another
	// version.
	for _, name := range archives("0.2.0") {
		s.set("0.2.0", name, retop(t, tarball(t, "0.1.5", runtime.GOOS, "any"), strings.TrimSuffix(name, ".tar.gz")))
	}
	s.checksums("0.2.0")
	h.mustRun(1, []string{`(sandpit --version gives "0.1.5")`}, "--prefix", prefix)
	if after := tree(t, h.home); !slices.Equal(before, after) {
		t.Errorf("the files changed: %q", after)
	}

	// The server gives the files of an old release for a new version.
	s.set("0.2.0", "checksums.txt", s.get("0.1.0", "checksums.txt"))
	h.mustRun(1, []string{noFile("0.2.0")}, "--prefix", prefix, "--version", "0.2.0")
	h.noLeftovers()
}

// retop gives the top folder of a tarball another name.
func retop(t *testing.T, data []byte, top string) []byte {
	t.Helper()
	gz, err := gzip.NewReader(bytes.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	zw := gzip.NewWriter(&buf)
	r, w := tar.NewReader(gz), tar.NewWriter(zw)
	for {
		hdr, err := r.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		_, rest, _ := strings.Cut(hdr.Name, "/")
		hdr.Name = top + "/" + rest
		if err := w.WriteHeader(hdr); err != nil {
			t.Fatal(err)
		}
		if _, err := io.Copy(w, r); err != nil {
			t.Fatal(err)
		}
	}
	if err := errors.Join(w.Close(), zw.Close()); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// TestCutScript checks that a download of the script that stops in the
// middle runs nothing.
func TestCutScript(t *testing.T) {
	each(t, func(t *testing.T, sh []string) {
		s := newServer(t)
		s.release(t, "0.1.0")
		h := newHost(t, s, sh, "curl")
		prefix := filepath.Join(h.home, "p")
		text := h.script
		var cuts []int
		// Each byte of the call of main, and some lines of the rest.
		end := strings.LastIndex(text, "\n{\n")
		if end < 0 {
			t.Fatal("the script does not end with { main; }")
		}
		for i := end; i < len(text)-2; i++ {
			cuts = append(cuts, i)
		}
		step := len(text) / 12
		for i := step; i < end; i += step {
			cuts = append(cuts, i, i-len(text[strings.LastIndexByte(text[:i], '\n')+1:i]))
		}
		for _, c := range cuts {
			out, _ := h.runText(text[:c], "--prefix", prefix)
			if r := s.requests(); len(r) > 0 {
				t.Fatalf("a script of %d bytes made the requests %q:\n%s\nThe end of the script:\n%s", c, r, out, text[max(0, c-60):c])
			}
			if l := tree(t, h.home); len(l) > 0 {
				t.Fatalf("a script of %d bytes made files: %q\n%s", c, l, out)
			}
		}
	})
}

func TestUsage(t *testing.T) {
	s := newServer(t)
	h := newHost(t, s, []string{"sh"}, "curl")
	h.mustRun(0, []string{"Usage: install.sh", "--uninstall"}, "--help")
	for _, c := range []struct {
		args []string
		want string
	}{
		{[]string{"--nothing"}, "unknown option: --nothing"},
		{[]string{"--version"}, "--version needs a value"},
		{[]string{"--prefix", ""}, "--prefix needs a value"},
		{[]string{"--version", "../../x"}, `"../../x" is not a version`},
		{[]string{"--version", "1.2"}, `"1.2" is not a version`},
		{[]string{"--version", "1.2.3\n4"}, "is not a version"},
		{[]string{"--version", "1.2.3 $(id)"}, "is not a version"},
	} {
		h.mustRun(2, []string{c.want}, c.args...)
	}
	h.env = append(h.env, "SANDPIT_INSTALL_URL=http://example.com/releases")
	h.mustRun(1, []string{"must be an https address"})
	h.env = append(h.env, "SANDPIT_INSTALL_URL=http://localhost:80@example.com/releases")
	h.mustRun(1, []string{"must not have a user name"})
	h.env = append(h.env, "SANDPIT_INSTALL_URL=http://localhost.example.com/releases")
	h.mustRun(1, []string{"must be an https address"})
	if r := s.requests(); len(r) > 0 {
		t.Errorf("requests: %q", r)
	}
}

// TestDryRun checks that --dry-run changes nothing.
func TestDryRun(t *testing.T) {
	s := newServer(t)
	s.release(t, "0.1.0")
	h := newHost(t, s, []string{"sh"}, "curl")
	prefix := filepath.Join(h.home, "p")
	h.mustRun(0, []string{"Dry run: the script changes nothing.", "Would download: " + s.URL + "/releases/download/v0.1.0/sandpit_0.1.0_" + runtime.GOOS + "_",
		"Would install the release into: " + prefix + "/lib/sandpit", "Would offer to run: sandpit setup"}, "--dry-run", "--prefix", prefix)
	if l := tree(t, h.home); len(l) > 0 {
		t.Errorf("files: %q", l)
	}
	if r := s.requests(); slices.ContainsFunc(r, func(p string) bool { return strings.HasSuffix(p, ".tar.gz") }) {
		t.Errorf("the script got the tarball: %q", r)
	}
	h.mustRun(0, nil, "--prefix", prefix)
	h.service(prefix + "/lib/sandpit")
	before := tree(t, h.home)
	h.mustRun(0, []string{"Would run: " + prefix + "/lib/sandpit/sandpit --host local daemon uninstall", "Would remove: " + prefix + "/lib/sandpit"},
		"--dry-run", "--uninstall", "--prefix", prefix)
	if after := tree(t, h.home); !slices.Equal(before, after) {
		t.Errorf("files: %q", after)
	}
	h.noLeftovers()
}

// TestDryRunPackage checks the way for the distribution of this computer.
func TestDryRunPackage(t *testing.T) {
	onlyLinux(t)
	data, err := os.ReadFile("/etc/os-release")
	if err != nil {
		t.Skip("this computer has no /etc/os-release")
	}
	rpmArch := map[string]string{"amd64": "x86_64", "arm64": "aarch64"}[runtime.GOARCH]
	if rpmArch == "" {
		t.Skip("no release for " + runtime.GOARCH)
	}
	s := newServer(t)
	const version = "0.3.0-rc.1"
	s.set(version, "sandpit_0.3.0-rc.1_"+runtime.GOARCH+".deb", []byte("deb"))
	s.set(version, "sandpit-0.3.0-rc.1-1."+rpmArch+".rpm", []byte("rpm"))
	s.set(version, "sandpit-desktop_0.3.0-rc.1_"+runtime.GOARCH+".deb", []byte("desktop"))
	s.set(version, "sandpit-desktop-0.3.0-rc.1-1."+rpmArch+".rpm", []byte("desktop"))
	s.release(t, version)

	h := newHost(t, s, []string{"sh"}, "curl")
	for _, f := range []string{"apt-get", "dpkg", "dnf", "rpm"} {
		h.fake(f, "echo no "+f+" in a dry run >&2; exit 1")
	}
	h.fake("id", "echo 1000")
	h.fake("sudo", `echo no sudo in a dry run >&2; exit 1`)
	ids := ""
	for l := range strings.Lines(string(data)) {
		if k, v, _ := strings.Cut(strings.TrimSpace(l), "="); k == "ID" || k == "ID_LIKE" {
			ids += " " + strings.Trim(v, `"'`)
		}
	}
	want := "Would install the release into: " + h.home + "/.local/lib/sandpit"
	debian, fedora := false, false
	for _, id := range strings.Fields(ids) {
		debian = debian || id == "debian" || id == "ubuntu"
		fedora = fedora || id == "fedora" || id == "rhel" || id == "centos"
	}
	switch {
	case debian:
		want = "Would run: sudo apt-get install -y ./sandpit_0.3.0-rc.1_" + runtime.GOARCH + ".deb"
	case fedora:
		want = "Would run: sudo dnf install -y ./sandpit-0.3.0-rc.1-1." + rpmArch + ".rpm"
	}
	h.mustRun(0, []string{want}, "--dry-run")

	// With no sudo, only a tarball can work.
	if debian || fedora {
		h.unlink("sudo")
		h.mustRun(0, []string{"has no sudo command", "Would install the release into: " + h.home + "/.local/lib/sandpit"}, "--dry-run")
	}
}

// TestSystems checks the computers for which there is no file.
func TestSystems(t *testing.T) {
	onlyLinux(t)
	uname := func(system, machine string) string {
		return `case "$1" in -m) echo ` + machine + ` ;; *) echo ` + system + ` ;; esac`
	}
	s := newServer(t)
	s.release(t, "0.1.0")
	for _, c := range []struct {
		name  string
		fakes map[string]string
		want  string
		code  int
	}{
		{"FreeBSD", map[string]string{"uname": uname("FreeBSD", "amd64")}, "no files for FreeBSD", 1},
		{"Git Bash", map[string]string{"uname": uname("MINGW64_NT-10.0-26100", "x86_64")}, "not for Windows", 1},
		{"RISC-V", map[string]string{"uname": uname("Linux", "riscv64")}, "no files for the processor riscv64", 1},
		{"32-bit", map[string]string{"getconf": "[ \"$1\" != LONG_BIT ] || echo 32"}, "this is a 32-bit system", 1},
		{"old glibc", map[string]string{"getconf": "case $1 in LONG_BIT) echo 64 ;; *) echo glibc 2.31 ;; esac"}, "need glibc 2.34 or later, and", 1},
		{"later glibc", map[string]string{"getconf": "case $1 in LONG_BIT) echo 64 ;; *) echo glibc 3.0 ;; esac"}, "Would install", 0},
		{"macOS with no files", map[string]string{"uname": uname("Darwin", "arm64"), "sw_vers": "echo 15.5", "sysctl": "echo 1"},
			"the release 0.1.0 has no files for macOS (arm64) yet", 1},
		{"no download tool", map[string]string{"curl": ""}, "needs curl or wget", 1},
	} {
		t.Run(c.name, func(t *testing.T) {
			h := newHost(t, s, []string{"sh"}, "curl")
			for n, text := range c.fakes {
				if h.fake(n, text); text == "" {
					h.unlink(n)
				}
			}
			h.mustRun(c.code, []string{c.want}, "--dry-run", "--prefix", h.home+"/p")
		})
	}
}

// TestMac checks the install of the macOS tarball, with stand-ins for the
// tools of macOS.
func TestMac(t *testing.T) {
	each(t, func(t *testing.T, sh []string) {
		s := newServer(t)
		s.release(t, "0.1.0")
		s.set("0.1.0", "sandpit_0.1.0_darwin_arm64.tar.gz", tarball(t, "0.1.0", "darwin", "arm64"))
		s.checksums("0.1.0")
		h := newHost(t, s, sh, "curl")
		// A shell under Rosetta: the processor is Apple silicon.
		h.fake("uname", `case "$1" in -m) echo x86_64 ;; *) echo Darwin ;; esac`)
		h.fake("sysctl", "echo 1")
		h.fake("sw_vers", "echo 15.5")
		h.fake("id", "echo 501")
		if has("sha256sum") {
			h.fake("shasum", `[ "$1 $2" = "-a 256" ] && exec `+mustPath(t, "sha256sum"))
			h.unlink("sha256sum")
		}
		h.mustRun(0, []string{"System: macOS 15.5 (darwin, arm64)", "Sandpit 0.1.0 is installed in " + h.home + "/.local/lib/sandpit."})
		if v := h.version(h.home + "/.local/bin/sandpit"); v != "0.1.0" {
			t.Errorf("version %s", v)
		}

		// Homebrew has its own update.
		h.fake("brew", "exit 0")
		h.mustRun(1, []string{"brew upgrade sandpit"})
	})
}

func has(name string) bool {
	_, err := exec.LookPath(name)
	return err == nil
}

func mustPath(t *testing.T, name string) string {
	t.Helper()
	p, err := exec.LookPath(name)
	if err != nil {
		t.Skipf("this computer has no %s", name)
	}
	return p
}

// TestForeignFiles checks that the script does not replace files that it
// did not make.
func TestForeignFiles(t *testing.T) {
	s := newServer(t)
	s.release(t, "0.1.0")
	h := newHost(t, s, []string{"sh"}, "curl")
	prefix := filepath.Join(h.home, "p")
	for _, f := range []string{"lib/sandpit/other", "bin/sandpit"} {
		p := filepath.Join(prefix, f)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte("#!/bin/sh\necho mine\n"), 0o755); err != nil {
			t.Fatal(err)
		}
		h.mustRun(1, []string{"it is not from this script"}, "--prefix", prefix)
		if data, err := os.ReadFile(p); err != nil || !strings.Contains(string(data), "mine") {
			t.Errorf("%s: %q, %v", f, data, err)
		}
		if err := os.RemoveAll(prefix); err != nil {
			t.Fatal(err)
		}
	}
	h.mustRun(1, []string{"there is no Sandpit in"}, "--uninstall", "--prefix", prefix)
}

// TestFailedSwap checks that the old version comes back when the script
// cannot move the new files, or when a signal stops it between the two
// renames.
func TestFailedSwap(t *testing.T) {
	each(t, func(t *testing.T, sh []string) {
		for _, c := range []struct {
			name, text string
			code       int
		}{
			{"no rename", `case "$1" in */.sandpit-new*/sandpit_*) echo "mv: made-up error" >&2; exit 1 ;; esac`, 1},
			// The signal comes while mv runs, so the shell runs the trap
			// after mv.
			{"signal", `case "$1" in */lib/sandpit) @MV@ "$@"; kill -TERM $PPID; exit 0 ;; esac`, 130},
		} {
			t.Run(c.name, func(t *testing.T) {
				s := newServer(t)
				s.release(t, "0.1.0")
				h := newHost(t, s, sh, "curl")
				prefix := filepath.Join(h.home, "p")
				h.mustRun(0, nil, "--prefix", prefix)
				s.release(t, "0.2.0")
				mv := mustPath(t, "mv")
				h.fake("mv", strings.ReplaceAll(c.text, "@MV@", mv)+"\nexec "+mv+` "$@"`)
				h.mustRun(c.code, nil, "--prefix", prefix)
				if v := h.version(prefix + "/bin/sandpit"); v != "0.1.0" {
					t.Errorf("version %s", v)
				}
				h.noLeftovers()
			})
		}
	})
}

func TestUninstall(t *testing.T) {
	each(t, func(t *testing.T, sh []string) {
		s := newServer(t)
		s.release(t, "0.1.0")
		h := newHost(t, s, sh, "curl")
		prefix := filepath.Join(h.home, "p")
		h.mustRun(0, nil, "--prefix", prefix)
		other := filepath.Join(prefix, "bin", "other")
		if err := os.WriteFile(other, nil, 0o755); err != nil {
			t.Fatal(err)
		}

		// Sandboxes that run stop the removal.
		if err := os.WriteFile(h.log()+".running", []byte("one\ntwo\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		h.mustRun(1, []string{"Nothing is removed.", "sandpit stop one two"}, "--uninstall", "--prefix", prefix)
		h.version(prefix + "/bin/sandpit")
		if err := os.Remove(h.log() + ".running"); err != nil {
			t.Fatal(err)
		}

		h.mustRun(0, []string{"The programs of Sandpit are removed.", "#remove-sandpit"}, "--uninstall", "--prefix", prefix)
		if got := tree(t, prefix); !slices.Equal(got, []string{"bin", "bin/other", "lib"}) {
			t.Errorf("files after the removal: %q", got)
		}
		if calls := h.calls(); calls[len(calls)-1] != "sandpit daemon stop" {
			t.Errorf("calls: %q", calls)
		}
		h.onlyLocal()
	})
}

// service writes the service that starts the daemon of a folder at login.
func (h *host) service(lib string) {
	h.t.Helper()
	file := filepath.Join(h.home, ".config", "systemd", "user", "sandpitd.service")
	if runtime.GOOS == "darwin" {
		file = filepath.Join(h.home, "Library", "LaunchAgents", "io.github.itbm-labs.sandpit.sandpitd.plist")
	}
	if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
		h.t.Fatal(err)
	}
	if err := os.WriteFile(file, []byte("[Service]\nExecStart="+lib+"/sandpitd\n"), 0o600); err != nil {
		h.t.Fatal(err)
	}
}

// TestUninstallService checks that the service of the daemon goes with the
// programs, also when the daemon does not run. Else the computer starts a
// program that is not there at each login.
func TestUninstallService(t *testing.T) {
	const uninstall, stop = "sandpit daemon uninstall", "sandpit daemon stop"
	for _, c := range []struct {
		name    string
		lib     string // the install of the service, "" for no service
		stopped bool   // the daemon does not run
		refused string // the message of a "daemon uninstall" that fails
		want    []string
		warning string
	}{
		{name: "running", lib: "p", want: []string{stop, uninstall}},
		{name: "stopped", lib: "p", stopped: true, want: []string{uninstall}},
		{name: "no service", want: []string{stop}},
		{name: "no service and stopped", stopped: true},
		{name: "service of another install", lib: "other", want: []string{stop}},
		{name: "no service manager", lib: "p", refused: "Error: this computer has no per-user service manager: x", want: []string{stop, uninstall}},
		{name: "refused", lib: "p", refused: "Error: systemctl does not answer", want: []string{stop, uninstall},
			warning: "cannot remove the service of the daemon. Error: systemctl does not answer"},
	} {
		t.Run(c.name, func(t *testing.T) {
			s := newServer(t)
			s.release(t, "0.1.0")
			h := newHost(t, s, []string{"sh"}, "curl")
			prefix := filepath.Join(h.home, "p")
			h.mustRun(0, nil, "--prefix", prefix)
			if c.lib != "" {
				h.service(filepath.Join(h.home, c.lib, "lib", "sandpit"))
			}
			if c.stopped {
				if err := os.WriteFile(h.log()+".stopped", nil, 0o600); err != nil {
					t.Fatal(err)
				}
			}
			if c.refused != "" {
				if err := os.WriteFile(h.log()+".refused", []byte(c.refused+"\n"), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			out := h.mustRun(0, []string{"The programs of Sandpit are removed.", c.warning}, "--uninstall", "--prefix", prefix)
			if c.warning == "" && strings.Contains(out, "Error") {
				t.Errorf("an error in the output:\n%s", out)
			}
			var got []string
			for _, call := range h.calls() {
				if call == uninstall || call == stop {
					got = append(got, call)
				}
			}
			if !slices.Equal(got, c.want) {
				t.Errorf("calls %q, want %q", got, c.want)
			}
		})
	}
}

// onlyLocal checks that the script did not use the daemon of another host.
func (h *host) onlyLocal() {
	h.t.Helper()
	for _, call := range h.calls() {
		if strings.HasPrefix(call, "sandpit on another host") {
			h.t.Errorf("a call for another host: %q", call)
		}
	}
}

// state writes a file for the fake sandpit, for example "status" with the
// answer of "daemon status".
func (h *host) state(name, text string) {
	h.t.Helper()
	if err := os.WriteFile(h.log()+"."+name, []byte(text), 0o600); err != nil {
		h.t.Fatal(err)
	}
}

// TestUninstallLocal checks that the removal stops the daemon and the
// sandboxes of this computer, and not the ones of SANDPIT_HOST or of
// "sandpit host use", and that it does not go on when the daemon stays.
func TestUninstallLocal(t *testing.T) {
	each(t, func(t *testing.T, sh []string) {
		s := newServer(t)
		s.release(t, "0.1.0")
		h := newHost(t, s, sh, "curl")
		h.env = append(h.env, "SANDPIT_HOST=tcp://prod.example.com:7443")
		prefix := filepath.Join(h.home, "p")
		h.mustRun(0, nil, "--prefix", prefix)
		h.service(prefix + "/lib/sandpit")
		h.state("running", "one\n")
		h.mustRun(1, []string{"there are sandboxes that run. Nothing is removed.", "sandpit stop one\n"}, "--uninstall", "--prefix", prefix)
		if err := os.Remove(h.log() + ".running"); err != nil {
			t.Fatal(err)
		}

		// The daemon does not stop.
		h.state("hangs", "")
		h.mustRun(1, []string{"did not stop within 15 seconds", "cannot stop the daemon. Nothing is removed."}, "--uninstall", "--prefix", prefix)
		h.version(prefix + "/bin/sandpit")
		if slices.Contains(h.calls(), "sandpit daemon uninstall") {
			t.Errorf("the service is not there: %q", h.calls())
		}
		if err := os.Remove(h.log() + ".hangs"); err != nil {
			t.Fatal(err)
		}
		h.mustRun(0, []string{"The programs of Sandpit are removed."}, "--uninstall", "--prefix", prefix)
		calls := h.calls()
		if got := calls[len(calls)-2:]; !slices.Equal(got, []string{"sandpit daemon stop", "sandpit daemon uninstall"}) {
			t.Errorf("calls: %q", calls)
		}
		h.onlyLocal()
	})
}

// TestUninstallOtherDaemon checks that the removal does not stop the daemon
// of another install.
func TestUninstallOtherDaemon(t *testing.T) {
	onlyLinux(t)
	s := newServer(t)
	s.release(t, "0.1.0")
	h := newHost(t, s, []string{"sh"}, "curl")
	prefix := filepath.Join(h.home, "p")
	h.mustRun(0, nil, "--prefix", prefix)
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	h.state("status", fmt.Sprintf("The daemon runs: version 0.1.0, PID %d, socket /run/user/1000/sandpit/sandpitd.sock.\n", os.Getpid()))
	h.state("running", "one\n")
	data := filepath.Join(h.home, ".config", "sandpit")
	if err := os.MkdirAll(data, 0o755); err != nil {
		t.Fatal(err)
	}
	out := h.mustRun(0, []string{"The daemon that runs is from another install (" + exe + "). The script does not stop it.",
		"The programs of Sandpit are removed.", "The other install of Sandpit uses them."}, "--uninstall", "--prefix", prefix)
	if strings.Contains(out, "rm -rf") || slices.Contains(h.calls(), "sandpit daemon stop") {
		t.Errorf("calls: %q\n%s", h.calls(), out)
	}

	// The daemon of the version before the last update is of this install.
	lib := filepath.Join(prefix, "lib", "sandpit")
	h.mustRun(0, nil, "--prefix", prefix)
	old := lib + ".old"
	if err := os.Mkdir(old, 0o755); err != nil {
		t.Fatal(err)
	}
	// A shell that waits for a line. The sleep of AlmaLinux is a script.
	sh, err := os.ReadFile(mustPath(t, "sh"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(old, "sandpitd"), sh, 0o755); err != nil {
		t.Fatal(err)
	}
	daemon := exec.Command(filepath.Join(old, "sandpitd"), "-c", "read line")
	daemon.Args[0] = "sh" // BusyBox is a shell only with this name
	stdin, err := daemon.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	defer stdin.Close()
	if err := daemon.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = daemon.Process.Kill(); _ = daemon.Wait() }()
	h.state("status", fmt.Sprintf("The daemon runs: version 0.0.9, PID %d, socket /x.\n", daemon.Process.Pid))
	h.mustRun(1, []string{"there are sandboxes that run. Nothing is removed."}, "--uninstall", "--prefix", prefix)
}

// TestUninstallData checks what the script says about the data of the user,
// and that the files for the Tab key go.
func TestUninstallData(t *testing.T) {
	each(t, func(t *testing.T, sh []string) {
		s := newServer(t)
		s.release(t, "0.1.0")
		h := newHost(t, s, sh, "curl")
		h.fake("id", "echo 1000")
		prefix := filepath.Join(h.home, "p")
		h.mustRun(0, nil, "--prefix", prefix, "--no-setup")
		data := filepath.Join(h.home, "my data", "sandpit")
		h.env = append(h.env, "XDG_DATA_HOME="+filepath.Dir(data))
		bash := filepath.Join(filepath.Dir(data), "bash-completion", "completions", "sandpit")
		fish := filepath.Join(h.home, ".config", "fish", "completions", "sandpit.fish")
		for p, text := range map[string]string{
			filepath.Join(data, "sandboxes", "0123456789ab", "state.json"): "{}",
			filepath.Join(h.home, ".config", "sandpit", "settings.yaml"):   "",
			bash: "__start_sandpit()\n",
			fish: "# my own file\n",
		} {
			if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(p, []byte(text), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		const before = `first run "sandpit uninstall"`
		out, code := h.terminal([][2]string{{"Remove the programs now?", "n\n"}}, "--uninstall", "--prefix", prefix)
		h.check(out, code, 0, []string{before, "Nothing is removed."})
		h.version(prefix + "/bin/sandpit")

		out, code = h.terminal([][2]string{{"Remove the programs now?", "\n"}}, "--uninstall", "--prefix", prefix)
		h.check(out, code, 0, []string{before, "The programs of Sandpit are removed.",
			"\n  sudo rm -rf " + h.home + "/.config/sandpit '" + data + "'\n"})
		if _, err := os.Stat(bash); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("the file for the Tab key of bash stays: %v", err)
		}
		if _, err := os.Stat(fish); err != nil {
			t.Errorf("a file of the user: %v", err)
		}
		if _, err := os.Stat(data); err != nil {
			t.Errorf("the data: %v", err)
		}
	})
}

// TestOldDaemon checks that the script tells when the daemon still runs the
// old version after an update.
func TestOldDaemon(t *testing.T) {
	each(t, func(t *testing.T, sh []string) {
		s := newServer(t)
		s.release(t, "0.1.0")
		h := newHost(t, s, sh, "curl")
		prefix := filepath.Join(h.home, "p")
		const still = "The daemon still runs version"
		if out := h.mustRun(0, nil, "--prefix", prefix); strings.Contains(out, still) {
			t.Errorf("no daemon: %s", out)
		}
		h.state("status", "The daemon runs: version 0.1.0, PID 0, socket /x.\nSandboxes: 0 (0 running).\n")
		s.release(t, "0.2.0")
		h.mustRun(0, []string{still + " 0.1.0. To start version 0.2.0, run this command. The sandboxes keep running.\n  " +
			prefix + "/bin/sandpit daemon restart\n"}, "--prefix", prefix)
		h.state("status", "The daemon runs: version 0.2.0, PID 0, socket /x.\n")
		if out := h.mustRun(0, nil, "--prefix", prefix); strings.Contains(out, still) {
			t.Errorf("the new daemon: %s", out)
		}
		h.onlyLocal()
	})
}

// terminal runs the script in a terminal, as "curl | sh" does. answers have
// the text of each question and the answer to it.
func (h *host) terminal(answers [][2]string, args ...string) (string, int) {
	h.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	cmd := h.command(ctx, h.script, args...)
	ptmx, tty, err := pty.Open()
	if err != nil {
		h.t.Skipf("no terminal: %v", err)
	}
	defer ptmx.Close()
	cmd.Stdout, cmd.Stderr = tty, tty
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true, Setctty: true, Ctty: 1}
	if err := cmd.Start(); err != nil {
		h.t.Fatal(err)
	}
	tty.Close()
	var out bytes.Buffer
	buf := make([]byte, 4096)
	for {
		n, err := ptmx.Read(buf)
		out.Write(buf[:n])
		if len(answers) > 0 && strings.Contains(out.String(), answers[0][0]) {
			ans := answers[0][1]
			if _, err := io.WriteString(ptmx, ans); err != nil {
				h.t.Fatal(err)
			}
			answers = answers[1:]
			if ans == ctrlC {
				// The key can come before the shell reads the answer. The
				// shell can then see it only after a line or another key.
				// A person presses Ctrl-C again.
				again := time.NewTicker(time.Second)
				defer again.Stop()
				go func() {
					for {
						select {
						case <-ctx.Done():
							return
						case <-again.C:
							_, _ = io.WriteString(ptmx, ans)
						}
					}
				}()
			}
		}
		if err != nil {
			break
		}
	}
	_ = cmd.Wait()
	text := strings.ReplaceAll(out.String(), "\r\n", "\n")
	if len(answers) > 0 {
		h.t.Fatalf("the script did not ask %q:\n%s", answers[0][0], text)
	}
	return text, cmd.ProcessState.ExitCode()
}

// ctrlC is the key Ctrl-C.
const ctrlC = "\x03"

// TestTerminal checks the questions.
func TestTerminal(t *testing.T) {
	each(t, func(t *testing.T, sh []string) {
		s := newServer(t)
		s.release(t, "0.1.0")
		h := newHost(t, s, sh, "curl")
		h.fake("id", "echo 1000")
		h.env = append(h.env, "LC_ALL=C.UTF-8")
		const pathQuestion, setupQuestion = "Add it in ", "Prepare this computer now?"
		prefix := filepath.Join(h.home, "p")
		rc := filepath.Join(h.home, ".bashrc")
		newRC := rc // the file when the user has none
		if runtime.GOOS == "darwin" {
			// bash does not read .profile when there is a .bash_profile.
			newRC, rc = filepath.Join(h.home, ".bash_profile"), filepath.Join(h.home, ".profile")
			if err := os.WriteFile(rc, []byte("export A=b\n"), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		out, code := h.terminal([][2]string{{pathQuestion, "\n"}, {setupQuestion, "what\n"}, {"Type y for yes", "y\n"}, {"Setup question?", "blue\n"}},
			"--prefix", prefix)
		h.check(out, code, 0, []string{rc + "? [Y/n]", "setup got: blue, LC_ALL=C.UTF-8", "To use the command sandpit, open a new terminal."})
		line := "export PATH=" + prefix + `/bin:"$PATH" # added by the Sandpit installer`
		if data, err := os.ReadFile(rc); err != nil || strings.Count(string(data), line) != 1 {
			t.Errorf("%s: %q, %v", rc, data, err)
		}

		// A second run in a terminal that has the old PATH does not add the
		// line again. A failed setup is not a failed install.
		out, code = h.terminal([][2]string{{setupQuestion, "\n"}, {"Setup question?", "fail\n"}}, "--prefix", prefix)
		h.check(out, code, 0, []string{"is installed already", "The setup is not complete. To go on, run: " + prefix + "/bin/sandpit setup"})
		if data, err := os.ReadFile(rc); err != nil || strings.Count(string(data), line) != 1 {
			t.Errorf("%s: %q, %v", rc, data, err)
		}

		// Ctrl-C at a question.
		if err := os.RemoveAll(h.home); err != nil {
			t.Fatal(err)
		}
		if err := os.Mkdir(h.home, 0o755); err != nil {
			t.Fatal(err)
		}
		out, code = h.terminal([][2]string{{pathQuestion, "n\n"}, {setupQuestion, ctrlC}}, "--prefix", prefix)
		h.check(out, code, 130, []string{newRC + "? [Y/n]", "To add it, put this line", "Stopped."})
		if _, err := os.Stat(newRC); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("%s after no: %v", newRC, err)
		}
		if v := h.version(prefix + "/bin/sandpit"); v != "0.1.0" {
			t.Errorf("version %s", v)
		}
		h.noLeftovers()

		// --no-setup and CI ask nothing about setup.
		out, code = h.terminal([][2]string{{pathQuestion, "n\n"}}, "--prefix", prefix, "--no-setup")
		h.check(out, code, 0, []string{"bin/sandpit setup"})
		h.env = append(h.env, "CI=true")
		out, code = h.terminal(nil, "--prefix", prefix)
		h.check(out, code, 0, []string{"bin/sandpit setup"})

		// The removal stops the sandboxes after a question.
		h.env = h.env[:len(h.env)-1]
		if err := os.WriteFile(h.log()+".running", []byte("one\ntwo\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		out, code = h.terminal([][2]string{{"These sandboxes run: one two. Stop them?", "y\n"}}, "--uninstall", "--prefix", prefix)
		h.check(out, code, 0, []string{"are removed"})
		if !slices.Contains(h.calls(), "sandpit stop one two") {
			t.Errorf("calls: %q", h.calls())
		}
	})
}

// TestSudoUser checks that the script does not run setup as root for a user
// who used sudo.
func TestSudoUser(t *testing.T) {
	s := newServer(t)
	s.release(t, "0.1.0")
	h := newHost(t, s, []string{"sh"}, "curl")
	h.fake("id", "echo 0")
	h.env = append(h.env, "SUDO_USER=user")
	out, code := h.terminal(nil, "--prefix", h.home+"/p")
	h.check(out, code, 0, []string{"as your own user, with no sudo"})
}

// TestHashTools checks each tool for the SHA-256.
func TestHashTools(t *testing.T) {
	s := newServer(t)
	s.release(t, "0.1.0")
	all := []string{"sha256sum", "shasum", "openssl"}
	for _, tool := range append(all, "") {
		t.Run("only "+tool, func(t *testing.T) {
			if tool != "" && !has(tool) {
				t.Skipf("this computer has no %s", tool)
			}
			h := newHost(t, s, []string{"sh"}, "curl")
			for _, other := range all {
				if other != tool {
					h.unlink(other)
				}
			}
			prefix := filepath.Join(h.home, "p")
			if tool == "" {
				h.mustRun(1, []string{"needs sha256sum, shasum or openssl"}, "--prefix", prefix)
				return
			}
			if tool == "shasum" {
				// shasum is a Perl script.
				h.link("perl")
			}
			h.mustRun(0, []string{"The SHA-256 of the download is good."}, "--prefix", prefix)
		})
	}
}
