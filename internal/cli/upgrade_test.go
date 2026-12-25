//go:build unix

package cli

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/spf13/cobra"
	"golang.org/x/crypto/ssh"

	"github.com/itbm-labs/sandpit/internal/service"
	"github.com/itbm-labs/sandpit/internal/update"
	"github.com/itbm-labs/sandpit/internal/update/updatetest"
	"github.com/itbm-labs/sandpit/internal/version"
)

// upgradeHost is a computer with a tarball install of Sandpit, a daemon
// that a service runs, and a server with releases.
type upgradeHost struct {
	*harness
	host *fakeHost
	svc  *fakeService
	rel  *updatetest.Server
	// dir is the folder of the programs.
	dir string
	// ran are the commands that upgrade ran in the terminal.
	ran []string
	// broken is the version of a daemon that does not start.
	broken string
}

// installed is the version of the programs in the folder.
func (u *upgradeHost) installed() string {
	u.t.Helper()
	out, err := exec.Command(filepath.Join(u.dir, "sandpit"), "--version").Output()
	if err != nil {
		u.t.Fatal(err)
	}
	return strings.Fields(string(out))[2]
}

// upgradeManager starts a daemon with the version of the programs.
type upgradeManager struct {
	*fakeService
	u *upgradeHost
}

func (m upgradeManager) Start(ctx context.Context) error {
	v := m.u.installed()
	m.startErr = nil
	if v == m.u.broken {
		m.startErr = errors.New("the unit failed")
	}
	if err := m.fakeService.Start(ctx); err != nil {
		return err
	}
	m.srv.Lock()
	defer m.srv.Unlock()
	m.srv.Info.Version = v
	return nil
}

// newUpgradeHost makes the computer with the version 0.1.0.
func newUpgradeHost(t *testing.T) *upgradeHost {
	t.Helper()
	setVersion(t, "0.1.0")
	u := &upgradeHost{harness: newHarness(t), host: newFakeHost(t), rel: updatetest.NewServer(t), dir: updatetest.Install(t, "0.1.0")}
	sock := noSocket(t, u.harness)
	u.probes = u.host.probes(t)
	u.probes.goos = "linux"
	u.probes.executable = u.executable
	u.probes.stat = osStatFirst(u.probes.stat)
	u.probes.evalSymlinks = filepath.EvalSymlinks
	u.probes.terminal = func(_ context.Context, argv []string, _ io.Reader, _ io.Writer) error {
		u.ran = append(u.ran, shellQuote(argv))
		return nil
	}
	u.svc = &fakeService{t: t, kind: service.KindSystemd, installed: true, sock: sock}
	useManager(t, upgradeManager{u.svc, u}, u.svc)
	u.env[installURLEnv] = u.rel.Base()
	old := newUpdater
	newUpdater = func(src *update.Source) (*update.Updater, error) {
		return &update.Updater{Source: src, Keys: []ssh.PublicKey{u.rel.Key.PublicKey()}}, nil
	}
	t.Cleanup(func() { newUpdater = old })
	return u
}

// executable is os.Executable of Linux: it follows the program of this
// process to the folder of the old version.
func (u *upgradeHost) executable() (string, error) {
	for _, dir := range []string{u.dir, update.OldDir(u.dir)} {
		p := filepath.Join(dir, "sandpit")
		if out, err := exec.Command(p, "--version").Output(); err == nil && strings.Contains(string(out), " "+version.Version+" ") {
			return p, nil
		}
	}
	return "", errors.New("no program")
}

func (u *upgradeHost) startDaemon() {
	u.t.Helper()
	u.mustRun(0, "daemon", "start")
	u.svc.calls = nil
}

// answers makes stdin a terminal with these answer lines.
func (u *upgradeHost) answers(lines ...string) {
	u.term.isTerm = true
	u.stdin = strings.NewReader(strings.Join(lines, "\n") + "\n")
}

func (u *upgradeHost) result() upgradeResult {
	u.t.Helper()
	var r upgradeResult
	if err := json.Unmarshal([]byte(u.out()), &r); err != nil {
		u.t.Fatalf("%v: %s", err, u.out())
	}
	return r
}

// TestUpgradePrerelease is about a user of a pre-release, before the project
// has a final release.
func TestUpgradePrerelease(t *testing.T) {
	u := newUpgradeHost(t)
	setVersion(t, "0.1.0-rc.1")
	u.dir = updatetest.Install(t, "0.1.0-rc.1")
	u.mustRun(125, "upgrade")
	has(t, u.errs(), "there is no final release of Sandpit yet. This is the pre-release 0.1.0-rc.1", "use the command on its page: "+u.rel.Base())

	u.rel.Add(t, "0.1.0")
	u.mustRun(0, "upgrade", "--check")
	has(t, u.out(), "Sandpit 0.1.0 is available. This is Sandpit 0.1.0-rc.1.", "To update, run: sandpit upgrade")
}

func TestUpgradeCheck(t *testing.T) {
	u := newUpgradeHost(t)
	u.mustRun(125, "upgrade", "--check")
	has(t, u.errs(), "there is no release of Sandpit yet", "docs/install.md#install-from-source")

	u.rel.Add(t, "0.2.0")
	u.mustRun(0, "upgrade", "--check")
	if want := "Sandpit 0.2.0 is available. This is Sandpit 0.1.0.\nWhat is new: " + u.rel.Base() + "/tag/v0.2.0\nTo update, run: sandpit upgrade\n"; u.out() != want {
		t.Errorf("stdout %q, want %q", u.out(), want)
	}
	u.mustRun(0, "upgrade", "--check", "--json")
	want := upgradeResult{Current: "0.1.0", Latest: "0.2.0", UpdateAvailable: true, Install: update.KindTarball, Command: "sandpit upgrade",
		Notes: u.rel.Base() + "/tag/v0.2.0", Version: "0.1.0"}
	if got := u.result(); got != want {
		t.Errorf("json %+v, want %+v", got, want)
	}
	if v := u.installed(); v != "0.1.0" {
		t.Errorf("--check installed %s", v)
	}

	setVersion(t, "0.2.0")
	u.mustRun(0, "upgrade", "--check")
	has(t, u.out(), "Sandpit 0.2.0 is the latest version.")
	setVersion(t, "0.3.0-rc.1")
	u.mustRun(0, "upgrade", "--check")
	has(t, u.out(), "newer than the latest release, which is 0.2.0")

	for _, args := range [][]string{{"--check", "--rollback"}, {"--check", "--restart"}, {"now"}, {"--host", "tcp://192.0.2.1:7443"}} {
		u.mustRun(125, append([]string{"upgrade"}, args...)...)
	}
	u.env[installURLEnv] = "http://example.com/releases"
	u.mustRun(125, "upgrade", "--check")
	has(t, u.errs(), "SANDPIT_INSTALL_URL must be an https address")
}

// TestUpgradeTarball updates, goes back and goes forward again.
func TestUpgradeTarball(t *testing.T) {
	u := newUpgradeHost(t)
	u.rel.Add(t, "0.2.0")
	u.startDaemon()
	// The current host can be another computer. The update is for this one.
	u.env["SANDPIT_HOST"] = "tcp://192.0.2.1:7443"
	u.answers("")
	u.mustRun(0, "upgrade")
	has(t, u.errs(), "This is Sandpit 0.1.0. The latest version is 0.2.0: "+u.rel.Base()+"/tag/v0.2.0", "Downloading Sandpit 0.2.0...",
		"Sandpit 0.2.0 is installed in "+u.dir, "To go back to it, run: sandpit upgrade --rollback",
		"The daemon that runs has version 0.1.0. Start the daemon again with version 0.2.0? The sandboxes keep running, and the terminals that are open in them connect again.", "The daemon runs")
	if v := u.installed(); v != "0.2.0" {
		t.Errorf("version %s", v)
	}
	if got := strings.Join(u.svc.calls, ","); got != "stop,start" {
		t.Errorf("service calls %q", got)
	}
	if want := filepath.Join(u.dir, "sandpitd"); u.svc.opts.DaemonPath != want {
		t.Errorf("the daemon that starts is %s, want %s", u.svc.opts.DaemonPath, want)
	}

	// Nothing more to do.
	setVersion(t, "0.2.0")
	u.mustRun(0, "upgrade")
	if want := "Sandpit 0.2.0 is the latest version.\n"; u.errs() != want {
		t.Errorf("stderr %q, want %q", u.errs(), want)
	}

	// With no terminal, the daemon keeps its version, and the next update
	// asks again.
	u.term.isTerm, u.svc.calls = false, nil
	u.mustRun(0, "upgrade", "--rollback")
	has(t, u.errs(), "Sandpit 0.1.0 is back in "+u.dir, "The daemon still has version 0.2.0. To start version 0.1.0, run: sandpit daemon restart.")
	if v := u.installed(); v != "0.1.0" || len(u.svc.calls) != 0 {
		t.Errorf("version %s, service calls %q", v, u.svc.calls)
	}
	setVersion(t, "0.1.0")
	u.mustRun(0, "upgrade", "--restart", "--json")
	want := upgradeResult{Current: "0.1.0", Latest: "0.2.0", UpdateAvailable: true, Install: update.KindTarball, Command: "sandpit upgrade",
		Notes: u.rel.Base() + "/tag/v0.2.0", Version: "0.2.0"}
	if got := u.result(); got != want {
		t.Errorf("json %+v, want %+v (the daemon has this version already)", got, want)
	}

	// No to the question about the daemon. The next upgrade asks again,
	// also when there is no new version.
	u.mustRun(0, "upgrade", "--rollback", "--restart", "--json")
	if got := u.result(); !got.DaemonRestarted || got.Version != "0.1.0" || got.Latest != "" {
		t.Errorf("json %+v", got)
	}
	u.answers("n")
	u.mustRun(0, "upgrade")
	has(t, u.errs(), "The daemon still has version 0.1.0.")
	setVersion(t, "0.2.0")
	u.answers("y")
	u.mustRun(0, "upgrade")
	has(t, u.errs(), "Sandpit 0.2.0 is the latest version.", "Start the daemon again with version 0.2.0?", "The daemon runs.")
}

// TestUpgradeBadDaemon checks that a new daemon that does not start brings
// the old version back.
func TestUpgradeBadDaemon(t *testing.T) {
	u := newUpgradeHost(t)
	u.rel.Add(t, "0.2.0")
	u.startDaemon()
	u.broken = "0.2.0"
	u.mustRun(125, "upgrade", "--restart")
	has(t, u.errs(), "Warning: The daemon of version 0.2.0 does not start: the unit failed", "The daemon runs.",
		"so version 0.1.0 is back, and its daemon runs")
	if v := u.installed(); v != "0.1.0" {
		t.Errorf("version %s", v)
	}
	if got := strings.Join(u.svc.calls, ","); got != "stop,start,start" {
		t.Errorf("service calls %q", got)
	}

	// The user selected this version, so upgrade does not go to another one.
	u.mustRun(125, "upgrade", "--rollback", "--restart")
	has(t, u.errs(), "Error: the unit failed")
	if v := u.installed(); v != "0.2.0" {
		t.Errorf("version %s", v)
	}
}

func TestUpgradeErrors(t *testing.T) {
	u := newUpgradeHost(t)
	u.rel.Add(t, "0.2.0")
	u.mustRun(125, "upgrade", "--rollback")
	has(t, u.errs(), "there is no older version in "+u.dir+".old", "| sh -s -- --version VERSION")

	// A release that another key signed.
	good := u.rel.Key
	u.rel.Key = updatetest.NewSigner(t)
	u.rel.Sign(t, "0.2.0")
	u.rel.Key = good
	u.mustRun(125, "upgrade")
	has(t, u.errs(), "possibly not from the Sandpit project")
	u.rel.Sign(t, "0.2.0")

	u.rel.SetStatus("/releases/latest/download/checksums.txt", http.StatusBadGateway)
	u.mustRun(125, "upgrade")
	has(t, u.errs(), "502 Bad Gateway")
	u.rel.SetStatus("/releases/latest/download/checksums.txt", 0)

	// A file of the user in the folder of the programs.
	if err := os.WriteFile(filepath.Join(u.dir, "notes.txt"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	u.mustRun(125, "upgrade")
	has(t, u.errs(), "notes.txt")
	if slices.ContainsFunc(u.rel.Paths(), func(p string) bool { return strings.HasSuffix(p, ".tar.gz") }) {
		t.Error("upgrade downloads a file that it cannot install")
	}
	if err := os.Remove(filepath.Join(u.dir, "notes.txt")); err != nil {
		t.Fatal(err)
	}

	// No way to check the signature.
	old := newUpdater
	newUpdater = func(src *update.Source) (*update.Updater, error) { return &update.Updater{Source: src}, nil }
	u.mustRun(125, "upgrade")
	newUpdater = old
	has(t, u.errs(), "cosign is not installed", "Install cosign", "/latest/download/install.sh | sh")

	if v := u.installed(); v != "0.1.0" {
		t.Errorf("version %s", v)
	}

	// The errors of an install that belongs to another user.
	r := &upgradeRun{a: newApp(u.deps()), in: update.Install{Program: "/usr/local/lib/sandpit/sandpit"}}
	r.a.probes = u.probes
	for _, c := range []struct {
		owner string
		uid   int
		sudo  bool
		want  string
	}{
		{"root", 1000, true, "Run: sudo /usr/local/lib/sandpit/sandpit upgrade"},
		{"root", 1000, false, "Run as root: /usr/local/lib/sandpit/sandpit upgrade"},
		{"", 1000, true, "Run: sudo /usr/local/lib/sandpit/sandpit upgrade"},
		{"ann", 0, true, "Run the command as this user, with no sudo: sandpit upgrade"},
	} {
		u.host.stats["/usr/bin/sudo"] = c.sudo
		u.probes.uid = func() int { return c.uid }
		_, _, hint := classify(r.explain(&update.PermissionError{Dir: "/usr/local/lib/sandpit", Owner: c.owner, Err: os.ErrPermission}))
		if hint != c.want {
			t.Errorf("%+v: %q", c, hint)
		}
	}
}

// TestUpgradeSudo checks that root does not start a daemon for the user of
// sudo.
func TestUpgradeSudo(t *testing.T) {
	u := newUpgradeHost(t)
	u.rel.Add(t, "0.2.0")
	u.startDaemon()
	u.probes.uid = func() int { return 0 }
	u.env["SUDO_USER"] = "user"
	u.answers()
	u.mustRun(0, "upgrade")
	has(t, u.errs(), "Sandpit 0.2.0 is installed", "restart it with no sudo")
	if len(u.svc.calls) != 0 {
		t.Errorf("service calls %q", u.svc.calls)
	}
}

// TestUpgradePackage checks the .deb and the .rpm package.
func TestUpgradePackage(t *testing.T) {
	rpmArch := map[string]string{"amd64": "x86_64", "arm64": "aarch64"}[runtime.GOARCH]
	if rpmArch == "" {
		t.Skip("no packages for " + runtime.GOARCH)
	}
	for _, c := range []struct{ kind, asks, file, cmd string }{
		{"deb", "dpkg-query", "sandpit_0.2.0_" + runtime.GOARCH + ".deb", "apt-get install "},
		{"rpm", "rpm", "sandpit-0.2.0-1." + rpmArch + ".rpm", "dnf install "},
	} {
		t.Run(c.kind, func(t *testing.T) {
			u := newUpgradeHost(t)
			u.rel.Set("0.2.0", c.file, []byte("a package"))
			u.rel.Add(t, "0.2.0")
			u.probes.executable = func() (string, error) { return "/usr/bin/sandpit", nil }
			u.probes.evalSymlinks = nil
			u.host.stats["/usr/bin/"+c.asks], u.host.stats["/usr/bin/sudo"], u.host.stats["/usr/bin/dnf"] = true, true, c.kind == "rpm"
			now := "0.1.0"
			u.host.run = func(name string, _ ...string) (string, error) {
				switch name {
				case c.asks:
					return "sandpit", nil
				case "/usr/bin/sandpit":
					return "sandpit version " + now + "\n", nil
				}
				return "", errors.New("exit status 1")
			}
			file := filepath.Join(u.paths.StateDir, "updates", c.file)
			line := "sudo " + c.cmd + file

			// With no terminal, the output is the command.
			u.mustRun(0, "upgrade")
			has(t, u.errs(), "The package is in "+file, "To install it, run this command:")
			if u.out() != line+"\n" {
				t.Errorf("stdout %q", u.out())
			}
			if data, err := os.ReadFile(file); err != nil || string(data) != "a package" {
				t.Errorf("the package: %q, %v", data, err)
			}
			u.mustRun(0, "upgrade", "--json")
			if r := u.result(); r.Command != line || r.Version != "0.1.0" || string(r.Install) != c.kind {
				t.Errorf("json %+v", r)
			}

			u.answers("n")
			u.mustRun(0, "upgrade")
			has(t, u.errs(), "  "+line+"\n", "Run it now? [Y/n]", "Nothing changed.")
			if len(u.ran) != 0 {
				t.Errorf("ran %q", u.ran)
			}

			// The package manager did nothing.
			u.answers("")
			u.mustRun(125, "upgrade")
			has(t, u.errs(), "/usr/bin/sandpit does not have the version 0.2.0")

			now = "0.2.0"
			u.answers("y")
			u.mustRun(0, "upgrade")
			has(t, u.errs(), "Sandpit 0.2.0 is installed.")
			if len(u.ran) != 2 || u.ran[1] != line {
				t.Errorf("ran %q", u.ran)
			}
			if _, err := os.Stat(filepath.Dir(file)); !errors.Is(err, os.ErrNotExist) {
				t.Errorf("the package stays: %v", err)
			}
			u.probes.terminal = func(context.Context, []string, io.Reader, io.Writer) error { return errors.New("exit status 100") }
			u.answers("y")
			u.mustRun(125, "upgrade")
			has(t, u.errs(), "the command failed (exit status 100): "+line)

			u.mustRun(125, "upgrade", "--rollback")
			has(t, u.errs(), "only an install from the tarball")
		})
	}
}

// TestUpgradeOther checks what upgrade says for the installs that it does
// not change.
func TestUpgradeOther(t *testing.T) {
	for _, c := range []struct {
		name, goos, program, version, text, command string
	}{
		{"Homebrew", "darwin", "/opt/homebrew/Cellar/sandpit/0.1.0/bin/sandpit", "0.1.0", "Homebrew installed Sandpit.", "brew upgrade sandpit"},
		{"Nix", "linux", "/nix/store/x-sandpit-0.1.0/bin/sandpit", "0.1.0", "Nix installed Sandpit.", ""},
		{"app", "darwin", "/Applications/Sandpit.app/Contents/MacOS/sandpit", "0.1.0", "go to Settings > Updates", ""},
		{"Windows", "windows", `C:\Program Files\Sandpit\sandpit.exe`, "0.1.0", "Or install the new MSI file", "winget upgrade --id Sandpit.Sandpit -e"},
		{"copy", "linux", "/opt/tools/sandpit", "0.1.0", "with the installer script", "/latest/download/install.sh | sh"},
		{"source", "linux", "/home/user/sandpit/bin/sandpit", "0.1.0-3-g0123456", "which is not a release. The latest release is 0.2.0", ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			u := newUpgradeHost(t)
			setVersion(t, c.version)
			u.rel.Add(t, "0.2.0")
			u.probes.goos, u.probes.evalSymlinks = c.goos, nil
			u.probes.executable = func() (string, error) { return c.program, nil }
			u.mustRun(0, "upgrade", "--check")
			has(t, u.out(), c.text, c.command)
			u.answers()
			u.mustRun(0, "upgrade")
			has(t, u.errs(), c.text, c.command)
			u.mustRun(0, "upgrade", "--check", "--json")
			if r := u.result(); !strings.HasSuffix(r.Command, c.command) || (r.Command == "") != (c.command == "") || r.UpdateAvailable != (c.name != "source") {
				t.Errorf("json %+v", r)
			}
			if len(u.ran) != 0 || len(u.svc.calls) != 0 {
				t.Errorf("ran %q, service calls %q", u.ran, u.svc.calls)
			}
		})
	}
}

// TestUpdateHint checks when the CLI looks for a new version, and when it
// shows the hint.
func TestUpdateHint(t *testing.T) {
	u := newUpgradeHost(t)
	u.rel.Add(t, "0.2.0")
	u.startDaemon()
	u.env["SANDPIT_HOST"] = "unix://" + u.paths.Socket()
	var started [][]string
	u.probes.start = func(c *exec.Cmd) error {
		started = append(started, c.Args[1:])
		return nil
	}
	term := true
	u.probes.errTerminal = func() bool { return term }
	file := update.StateFile(u.paths.StateDir)
	state := func(s update.State) {
		t.Helper()
		if err := s.Save(file); err != nil {
			t.Fatal(err)
		}
		started = nil
	}
	const hint = "Sandpit 0.2.0 is available. This is Sandpit 0.1.0. To update, run: sandpit upgrade"
	quiet := func(what string, args ...string) {
		t.Helper()
		u.mustRun(0, args...)
		if len(started) != 0 || strings.Contains(u.errs(), "is available") {
			t.Errorf("%s: started %q, stderr %q", what, started, u.errs())
		}
	}

	// The default is off: no look, no hint and no file.
	quiet("the default", "ls")
	if _, err := os.Stat(file); err == nil {
		t.Error("the CLI wrote the state with the default settings")
	}

	u.writeSettingsFile("updates:\n  check: true\n")
	u.mustRun(0, "ls")
	if want := [][]string{{"upgrade", "--background"}}; !slices.EqualFunc(started, want, slices.Equal) {
		t.Fatalf("started %q, want %q", started, want)
	}
	started = nil
	quiet("a second command on the same day", "ls")

	// The process in the background writes the version, and prints nothing.
	n := len(u.rel.Requests())
	u.mustRun(0, "upgrade", "--background")
	if u.out()+u.errs() != "" || update.LoadState(file).Latest != "0.2.0" || len(u.rel.Requests()) == n {
		t.Errorf("--background: out %q, err %q, state %+v", u.out(), u.errs(), update.LoadState(file))
	}
	u.mustRun(0, "ls")
	has(t, u.errs(), hint, "sandpit settings set updates.check false")
	quiet("the second command with a new version", "ls")

	// The next day.
	day := update.State{Checked: time.Now().Add(-25 * time.Hour), Hinted: time.Now().Add(-25 * time.Hour), Latest: "0.2.0"}
	state(day)
	u.mustRun(0, "ls")
	has(t, u.errs(), hint)
	if len(started) != 1 {
		t.Errorf("started %q", started)
	}

	// No hint in the output for a program, and none after an error.
	for _, args := range [][]string{{"ls", "--json"}, {"ls", "-q"}, {"ls", "--no-input"}, {"version"}, {"help"}, {"completion", "bash"}, {"upgrade", "--check"}} {
		state(day)
		u.mustRun(0, args...)
		if len(started) != 0 || strings.Contains(u.errs(), "is available") {
			t.Errorf("%q: started %q, stderr %q", args, started, u.errs())
		}
	}
	state(day)
	u.mustRun(125, "inspect", "none")
	if len(started) != 0 || strings.Contains(u.errs(), "is available") {
		t.Errorf("after an error: started %q, stderr %q", started, u.errs())
	}
	term = false
	quiet("no terminal", "ls")
	term = true
	u.env["CI"] = "true"
	quiet("CI", "ls")
	delete(u.env, "CI")
	setVersion(t, "0.1.0-dev")
	quiet("a build from source", "ls")
	setVersion(t, "0.2.0")
	state(update.State{Checked: time.Now(), Latest: "0.2.0"})
	quiet("the latest version", "ls")

	// No network: the next look is in a day.
	setVersion(t, "0.1.0")
	u.rel.SetStatus("/releases/latest/download/checksums.txt", http.StatusBadGateway)
	state(update.State{Checked: time.Now()})
	u.mustRun(0, "upgrade", "--background")
	if u.out()+u.errs() != "" {
		t.Errorf("--background with an error: %q %q", u.out(), u.errs())
	}
	quiet("after a look with an error", "ls")

	// A state folder that the CLI cannot write: no request for each command.
	if err := os.RemoveAll(u.paths.StateDir); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(u.paths.StateDir, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	quiet("no state folder", "ls")
}

// TestCommandNames checks that no two commands of a group have the same
// name or alias. Cobra takes them, and then runs the first one.
func TestCommandNames(t *testing.T) {
	var walk func(c *cobra.Command)
	walk = func(c *cobra.Command) {
		seen := map[string]string{}
		for _, s := range c.Commands() {
			for _, n := range append([]string{s.Name()}, s.Aliases...) {
				if other, ok := seen[n]; ok {
					t.Errorf("%q: the name %s is for %s and %s", c.CommandPath(), n, other, s.Name())
				}
				seen[n] = s.Name()
			}
			walk(s)
		}
	}
	walk(NewRootCommand(Deps{}))
}

// TestSetupUpdates checks the question about the hint in setup.
func TestSetupUpdates(t *testing.T) {
	const question = "Look for a new version of Sandpit one time each day? This asks GitHub for the latest release. It sends no data about you or this computer. [y/N]"
	setVersion(t, "0.1.0")
	s := newSetupHost(t)
	skip := []string{"setup", "--skip", "host,linger,preset,credentials,agent,template,completion,test"}
	key := func() string {
		data, err := os.ReadFile(s.paths.SettingsFile())
		if errors.Is(err, os.ErrNotExist) {
			return ""
		}
		if err != nil {
			t.Fatal(err)
		}
		return string(data)
	}

	// The default is no, and only an answer writes the key.
	for _, flag := range []string{"--yes", "--no-input"} {
		s.mustRun(0, append(slices.Clone(skip), flag)...)
		s.has("skip  updates: no hint about new versions. To look for one: sandpit upgrade --check")
		if key() != "" {
			t.Errorf("%s wrote %q", flag, key())
		}
	}
	s.answers("")
	s.mustRun(0, skip...)
	s.has(question, "skip  updates:")
	if key() != "updates:\n    check: false\n" && key() != "updates:\n  check: false\n" {
		t.Errorf("the answer no wrote %q", key())
	}
	// Setup asks one time.
	s.answers()
	s.mustRun(0, skip...)
	s.hasNot("Look for a new version")

	if err := os.Remove(s.paths.SettingsFile()); err != nil {
		t.Fatal(err)
	}
	s.answers("y")
	s.mustRun(0, skip...)
	s.has(question, "ok    updates: a command tells you when there is a new version")
	has(t, key(), "check: true")
	s.answers()
	s.mustRun(0, skip...)
	s.hasNot("Look for a new version")
	s.has("ok    updates:")

	if err := os.Remove(s.paths.SettingsFile()); err != nil {
		t.Fatal(err)
	}
	s.mustRun(0, append(slices.Clone(skip), "--no-input", "--check-updates")...)
	s.has("ok    updates:")
	has(t, key(), "check: true")

	// A build from source has no hint, so setup does not ask.
	if err := os.Remove(s.paths.SettingsFile()); err != nil {
		t.Fatal(err)
	}
	setVersion(t, "0.1.0-dev")
	s.answers()
	s.mustRun(0, skip...)
	s.hasNot("updates")
}
