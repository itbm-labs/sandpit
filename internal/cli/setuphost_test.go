package cli

import (
	"errors"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/itbm-labs/sandpit/pkg/api"
)

// hostApp returns an app on a fake Linux host where the user uses a daemon
// of the package. The host has no problem.
func hostApp(t *testing.T) (*app, *fakeHost, *harness) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("the paths are paths of Linux and macOS")
	}
	h := newHarness(t)
	host := newFakeHost(t)
	host.files["/etc/subgid"] = "user:100000:65536\n"
	host.files["/etc/group"] = "root:x:0:\nkvm:x:109:libvirt,qemu\n"
	host.files["/proc/sys/kernel/apparmor_restrict_unprivileged_userns"] = "0\n"
	delete(host.files, "/sys/kernel/security/apparmor/profiles")
	host.stats["/usr/bin/sandpitd"] = true
	a := newApp(h.deps())
	a.probes = host.probes(t)
	a.probes.goos = "linux"
	file, err := os.Stat(filepath.Join(filepath.Dir(testDaemon(t)), daemonExe()))
	if err != nil {
		t.Fatal(err)
	}
	stat := a.probes.stat
	a.probes.stat = func(p string) (fs.FileInfo, error) {
		fi, err := stat(p)
		if err == nil && strings.HasPrefix(filepath.Base(p), "sandpit") {
			return file, nil
		}
		return fi, err
	}
	a.probes.executable = func() (string, error) { return "/usr/bin/sandpit", nil }
	a.probes.openRW = denied("/dev/kvm", "/usr/bin/sandpit-vmm")
	return a, host, h
}

// denied returns an openRW that cannot open the files.
func denied(files ...string) func(string) error {
	return func(p string) error {
		if slices.Contains(files, p) {
			return errors.New("permission denied")
		}
		return nil
	}
}

func hostCommands(ps []hostProblem) []string {
	var out []string
	for _, p := range ps {
		for _, c := range p.cmds {
			out = append(out, p.name+": "+shellQuote(c))
		}
		if len(p.cmds) == 0 {
			out = append(out, p.name+": no command")
		}
	}
	return out
}

func TestHostProblemsLinux(t *testing.T) {
	for _, tc := range []struct {
		name string
		set  func(a *app, f *fakeHost)
		info *api.SystemInfo
		want []string
	}{
		{name: "no problem", set: func(*app, *fakeHost) {}},
		{name: "root", set: func(a *app, f *fakeHost) {
			a.probes.uid = func() int { return 0 }
			f.files["/etc/subuid"] = ""
		}},
		{name: "subordinate IDs", set: func(_ *app, f *fakeHost) {
			f.files["/etc/subuid"], f.files["/etc/subgid"] = "other:100000:65536\n", ""
		}, want: []string{"subids: usermod --add-subuids 165536-231071 --add-subgids 165536-231071 user"}},
		{name: "only subgid", set: func(_ *app, f *fakeHost) { f.files["/etc/subgid"] = "" },
			want: []string{"subids: usermod --add-subgids 165536-231071 user"}},
		{name: "no files", set: func(_ *app, f *fakeHost) {
			delete(f.files, "/etc/subuid")
			delete(f.files, "/etc/subgid")
		}, want: []string{"subids: touch /etc/subuid /etc/subgid", "subids: usermod --add-subuids 100000-165535 --add-subgids 100000-165535 user"}},
		{name: "KVM works, so gVisor is not necessary", set: func(a *app, f *fakeHost) {
			a.probes.openRW = func(string) error { return nil }
			f.files["/etc/subuid"] = ""
		}},
		{name: "KVM works, but no backend does", set: func(a *app, f *fakeHost) {
			a.probes.openRW = func(string) error { return nil }
			f.files["/etc/subuid"] = ""
		}, info: &api.SystemInfo{}, want: []string{"subids: usermod --add-subuids 165536-231071 user"}},
		{name: "no access to the network device", set: func(a *app, _ *fakeHost) {
			a.probes.openRW = denied("/dev/kvm", tunDevice)
		}, want: []string{"tun: chmod 0666 /dev/net/tun"}},
		{name: "no network device", set: func(_ *app, f *fakeHost) { delete(f.stats, tunDevice) },
			want: []string{"tun: modprobe tun"}},
		{name: "uidmap on Ubuntu", set: func(a *app, f *fakeHost) {
			noIDMap(a, f)
			f.files["/etc/os-release"] = "NAME=\"Pop\"\nID=pop\nID_LIKE=\"ubuntu debian\"\n"
			f.stats["/usr/bin/apt-get"] = true
		}, want: []string{"uidmap: apt-get install -y uidmap"}},
		{name: "uidmap on an unknown system", set: func(a *app, f *fakeHost) {
			noIDMap(a, f)
			f.files["/etc/os-release"] = "ID=other\n"
		}, want: []string{"uidmap: no command"}},
		{name: "no setuid bit", set: func(a *app, _ *fakeHost) {
			a.probes.hasFileCaps = func(string) bool { return false }
		}, want: []string{"uidmap: chmod u+s /usr/bin/newuidmap /usr/bin/newgidmap"}},
		{name: "user namespaces", set: func(_ *app, f *fakeHost) {
			f.files["/proc/sys/user/max_user_namespaces"] = "0\n"
			f.files["/proc/sys/kernel/unprivileged_userns_clone"] = "0\n"
		}, want: []string{"userns: sh -c 'echo user.max_user_namespaces=15000 >> /etc/sysctl.d/60-sandpit.conf'",
			"userns: sh -c 'echo kernel.unprivileged_userns_clone=1 >> /etc/sysctl.d/60-sandpit.conf'", "userns: sysctl -p /etc/sysctl.d/60-sandpit.conf"}},
		{name: "AppArmor with no version 4.0", set: func(_ *app, f *fakeHost) { restrict(f, "") },
			want: []string{"apparmor: no command"}},
		{name: "AppArmor with the profile of the package", set: func(_ *app, f *fakeHost) { restrict(f, pkgProfile) }},
		{name: "AppArmor with a profile that is not loaded", set: func(_ *app, f *fakeHost) { restrict(f, pkgProfile) }, info: &api.SystemInfo{},
			want: []string{"apparmor: apparmor_parser -r /etc/apparmor.d/sandpit"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a, f, _ := hostApp(t)
			tc.set(a, f)
			got := a.hostProblems(tc.info)
			if g, w := strings.Join(hostCommands(got), "\n"), strings.Join(tc.want, "\n"); g != w {
				t.Errorf("commands:\n%s\nwant:\n%s", g, w)
			}
			for _, p := range got {
				if p.text == "" || p.hint == "" || !p.root {
					t.Errorf("problem %+v", p)
				}
			}
		})
	}
}

// TestRunscProblem checks the commands for a computer with no runsc.
func TestRunscProblem(t *testing.T) {
	a, f, h := hostApp(t)
	a.probes.goarch = "amd64"
	noRunsc(a.probes, f)
	ps := a.hostProblems(nil)
	if len(ps) != 1 || ps[0].name != "runsc" || len(ps[0].cmds) != 0 || !strings.Contains(ps[0].hint, "In the source folder of Sandpit, run: scripts/fetch-runsc.sh -a amd64 bin/gvisor && ") {
		t.Errorf("a daemon of a package: %+v", ps)
	}
	// Root needs runsc too, and nothing else.
	uid := a.probes.uid
	a.probes.uid = func() int { return 0 }
	f.files["/etc/subuid"] = ""
	if ps = a.hostProblems(nil); len(ps) != 1 || ps[0].name != "runsc" {
		t.Errorf("root: %+v", ps)
	}
	a.probes.uid = uid
	f.files["/etc/subuid"] = f.files["/etc/subgid"]

	// The daemon of make build in the source folder.
	f.stats["/src/bin/sandpitd"], f.stats["/src/scripts/fetch-runsc.sh"] = true, true
	a.probes.executable = func() (string, error) { return "/src/bin/sandpit", nil }
	ps = a.hostProblems(nil)
	want := []string{"runsc: /src/scripts/fetch-runsc.sh -a amd64 /src/bin/gvisor", "runsc: mkdir -p /src/bin/lib/sandpit",
		"runsc: cp -r /src/bin/gvisor/amd64/runsc /src/bin/gvisor/amd64/gvisor-bin /src/bin/lib/sandpit"}
	if got := hostCommands(ps); strings.Join(got, "\n") != strings.Join(want, "\n") || ps[0].root {
		t.Errorf("a source folder: %q, %+v", got, ps)
	}
	// The daemon finds the new runsc, and the AppArmor profile gets its path.
	f.stats["/src/bin/lib/sandpit/runsc"], f.stats["/src/bin/lib/sandpit/gvisor-bin"] = true, true
	restrict(f, "")
	f.stats["/etc/apparmor.d/abi/4.0"] = true
	ps = a.hostProblems(nil)
	if len(ps) != 1 || ps[0].name != "apparmor" || ps[0].prepare() != nil {
		t.Fatalf("after the install: %+v", ps)
	}
	if b, err := os.ReadFile(filepath.Join(h.paths.StateDir, "setup", "sandpit.apparmor")); err != nil || !strings.Contains(string(b), " /src/bin/lib/sandpit/runsc flags") {
		t.Errorf("the profile has not the path of runsc: %v\n%s", err, b)
	}

	// A path of the settings has no commands: setup does not change it.
	h.writeSettingsFile("runsc: {path: /opt/runsc}\n")
	restrict(f, pkgProfile)
	ps = a.hostProblems(nil)
	if i := len(ps); i == 0 || ps[0].name != "runsc" || len(ps[0].cmds) != 0 || !strings.Contains(ps[0].hint, "Correct the setting: "+setRunscPath) {
		t.Errorf("runsc.path: %+v", ps)
	}
}

func noIDMap(a *app, f *fakeHost) {
	delete(f.stats, "/usr/bin/newuidmap")
	delete(f.stats, "/usr/bin/newgidmap")
	look := a.probes.lookPath
	a.probes.lookPath = func(n string) (string, error) {
		if n == "newuidmap" || n == "newgidmap" {
			return "", exec.ErrNotFound
		}
		return look(n)
	}
}

var pkgProfile = profileText(binaries{pkgDaemon, pkgLib + "sandpit-vmm", "/usr/bin/runsc"}, "")

// restrict makes AppArmor restrict the user namespaces. profile is the text
// of /etc/apparmor.d/sandpit.
func restrict(f *fakeHost, profile string) {
	f.files["/proc/sys/kernel/apparmor_restrict_unprivileged_userns"] = "1\n"
	if profile != "" {
		f.files["/etc/apparmor.d/sandpit"] = profile
	}
}

// TestApparmorProfile checks the profile of binaries that are not in the
// places of a package.
func TestApparmorProfile(t *testing.T) {
	a, f, h := hostApp(t)
	restrict(f, "")
	f.stats["/etc/apparmor.d/abi/4.0"] = true
	f.stats["/home/user/.local/bin/sandpitd"] = true
	f.stats["/home/user/.local/bin/sandpit-vmm"] = true
	a.probes.executable = func() (string, error) { return "/home/user/.local/bin/sandpit", nil }
	src := filepath.Join(h.paths.StateDir, "setup", "sandpit.apparmor")
	ps := a.hostProblems(nil)
	if got, want := strings.Join(hostCommands(ps), "\n"), "apparmor: install -m 0644 "+src+" /etc/apparmor.d/sandpit\napparmor: apparmor_parser -r /etc/apparmor.d/sandpit"; got != want {
		t.Fatalf("commands:\n%s\nwant:\n%s", got, want)
	}
	if err := ps[0].prepare(); err != nil {
		t.Fatal(err)
	}
	text, err := os.ReadFile(src)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"\nprofile sandpitd /home/user/.local/bin/sandpitd flags=(unconfined) {",
		"\nprofile sandpit-vmm /home/user/.local/bin/sandpit-vmm flags=(unconfined) {",
		"\nprofile sandpit-runsc /usr/bin/runsc flags=(unconfined) {",
		"\nprofile sandpit-gvisor-bin /usr/bin/gvisor-bin/* flags=(unconfined) {",
	} {
		if !strings.Contains(string(text), want) {
			t.Errorf("the profile has no %q:\n%s", want, text)
		}
	}

	// The file of a package stays. The profiles of the user go in another
	// file, with other names.
	f.files["/etc/apparmor.d/sandpit"] = pkgProfile
	ps = a.hostProblems(nil)
	if got := strings.Join(hostCommands(ps), "\n"); !strings.Contains(got, " /etc/apparmor.d/sandpit-user\n") {
		t.Fatalf("commands:\n%s", got)
	}
	if err := ps[0].prepare(); err != nil {
		t.Fatal(err)
	}
	if text, err = os.ReadFile(filepath.Join(h.paths.StateDir, "setup", "sandpit-user.apparmor")); err != nil || !strings.Contains(string(text), "\nprofile sandpitd-user /home/user/.local/bin/sandpitd flags") {
		t.Errorf("%v, %s", err, text)
	}
	f.files["/etc/apparmor.d/sandpit-user"] = string(text)
	if ps = a.hostProblems(nil); len(ps) != 0 {
		t.Errorf("after the install: %+v", ps)
	}

	// A path that could change the profile gives no command.
	f.stats["/home/a {b/sandpitd"] = true
	a.probes.executable = func() (string, error) { return "/home/a {b/sandpit", nil }
	if ps = a.hostProblems(nil); len(ps) != 1 || len(ps[0].cmds) != 0 || !strings.Contains(ps[0].hint, "/home/a {b/sandpitd has a character") {
		t.Errorf("unsafe path: %+v", ps)
	}
}

func TestKVMProblem(t *testing.T) {
	a, f, h := hostApp(t)
	p, ok := a.kvmProblem()
	if !ok || !p.optional || strings.Join(hostCommands([]hostProblem{p}), "\n") != "kvm: usermod -aG kvm user" || !strings.Contains(p.after, "Log out") {
		t.Errorf("problem %+v, %v", p, ok)
	}
	// After the command, the session has the old groups.
	f.files["/etc/group"] = "kvm:x:109:libvirt,user\n"
	if p, ok = a.kvmProblem(); !ok || len(p.cmds) != 0 || !strings.Contains(p.hint, "Log out") {
		t.Errorf("in the group: %+v, %v", p, ok)
	}
	if err := os.MkdirAll(h.paths.ConfigDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(h.paths.SettingsFile(), []byte("backend: gvisor\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if p, ok = a.kvmProblem(); ok {
		t.Errorf("the setting gvisor: %+v", p)
	}
	if err := os.Remove(h.paths.SettingsFile()); err != nil {
		t.Fatal(err)
	}
	delete(f.stats, "/dev/kvm")
	if p, ok = a.kvmProblem(); ok {
		t.Errorf("no KVM: %+v", p)
	}
}

func TestHostProblemsMac(t *testing.T) {
	a, f, h := hostApp(t)
	a.probes.goos = "darwin"
	f.stats["/usr/bin/sandpit-vmm"], f.stats["/usr/bin/codesign"] = true, true
	version, entitlements := "26.1\n", vmmEntitlement
	f.run = func(name string, _ ...string) (string, error) {
		switch name {
		case "sw_vers":
			return version, nil
		case "codesign":
			if entitlements == "" {
				return "code object is not signed at all", errors.New("exit status 1")
			}
			return "<key>" + entitlements + "</key>", nil
		}
		return "", errors.New("exit status 1")
	}
	if ps := a.hostProblems(nil); len(ps) != 0 {
		t.Errorf("no problem: %+v", ps)
	}
	version, entitlements = "12.7.6\n", ""
	ps := a.hostProblems(nil)
	src := filepath.Join(h.paths.StateDir, "setup", "vz.entitlements")
	if got, want := strings.Join(hostCommands(ps), "\n"), "macos: no command\nentitlement: codesign --force --sign - --entitlements "+src+" /usr/bin/sandpit-vmm"; got != want {
		t.Fatalf("commands:\n%s\nwant:\n%s", got, want)
	}
	if err := ps[1].prepare(); err != nil {
		t.Fatal(err)
	}
	if text, err := os.ReadFile(src); err != nil || !strings.Contains(string(text), "<key>"+vmmEntitlement+"</key>") {
		t.Errorf("%v, %s", err, text)
	}
	if !ps[1].root {
		t.Error("a file that the user cannot write needs sudo")
	}
}

func TestAsRoot(t *testing.T) {
	a, f, _ := hostApp(t)
	argv := []string{"usermod", "-aG", "kvm", "user"}
	if _, ok := a.asRoot(argv, true); ok {
		t.Error("no sudo: ok")
	}
	f.stats["/usr/bin/doas"] = true
	if c, ok := a.asRoot(argv, true); !ok || shellQuote(c) != "doas usermod -aG kvm user" {
		t.Errorf("doas: %q, %v", c, ok)
	}
	f.stats["/usr/bin/sudo"] = true
	if c, ok := a.asRoot(argv, false); !ok || shellQuote(c) != "sudo -n usermod -aG kvm user" {
		t.Errorf("sudo with no question: %q, %v", c, ok)
	}
	a.probes.uid = func() int { return 0 }
	if c, ok := a.asRoot(argv, true); !ok || shellQuote(c) != "usermod -aG kvm user" {
		t.Errorf("root: %q, %v", c, ok)
	}
}
