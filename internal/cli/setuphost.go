package cli

import (
	"bufio"
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/itbm-labs/sandpit/internal/config"
	"github.com/itbm-labs/sandpit/internal/realpath"
	"github.com/itbm-labs/sandpit/internal/userns"
	"github.com/itbm-labs/sandpit/packaging/apparmor"
	"github.com/itbm-labs/sandpit/packaging/macos"
	"github.com/itbm-labs/sandpit/pkg/api"
)

// This file finds the problems of this computer that sandpit setup can
// correct, and the commands that correct them. The checks are the checks of
// sandpit doctor.

// hostProblem is a problem of this computer that stops the sandboxes, or
// that makes them slower.
type hostProblem struct {
	// name is a short stable name, for example "subids".
	name string
	// text tells what is wrong and what needs it.
	text string
	// cmds are the commands that correct the problem, in their order. They
	// have no sudo. With no command, setup only shows the hint.
	cmds [][]string
	// root tells that the commands need administrator rights.
	root bool
	// prepare makes the files that the commands need.
	prepare func() error
	// after tells what the user must do after the commands. The problem
	// then stays until the user does it.
	after string
	// hint tells what to do when there is no command, or when a command
	// fails.
	hint string
	// optional is true for a problem that does not stop the sandboxes.
	optional bool
}

// docInstall is the page of the documentation for the problems of the host.
const docInstall = "https://github.com/itbm-labs/sandpit/blob/main/docs/install.md"

// sysctlFile is the file of the kernel settings that setup writes.
const sysctlFile = "/etc/sysctl.d/60-sandpit.conf"

// hostProblems returns the problems of this computer. info is the state of
// a daemon that runs and that has no backend that works, or nil before the
// daemon runs.
func (a *app) hostProblems(info *api.SystemInfo) []hostProblem {
	switch a.probes.goos {
	case "darwin":
		return a.macProblems(info)
	case "windows":
		if c := a.checkWHP(); c.Status == checkFail {
			return []hostProblem{{name: "hypervisor", text: c.Message, hint: c.Hint}}
		}
		return nil
	}
	var out []hostProblem
	if a.needsGVisor(info) {
		// The AppArmor profile has the path of runsc, so runsc comes first.
		out = append(out, a.runscProblems()...)
		out = append(out, a.tunProblems()...)
	}
	if a.probes.uid() == 0 {
		// A daemon of root needs no user namespaces.
		return out
	}
	if a.needsGVisor(info) {
		out = append(out, a.idMapProblems()...)
		out = append(out, a.subIDProblems()...)
	}
	out = append(out, a.usernsProblems()...)
	return append(out, a.apparmorProblems(info)...)
}

// needsGVisor tells if the sandboxes need the gVisor backend: the settings
// select it, or the microVM backend cannot work.
func (a *app) needsGVisor(info *api.SystemInfo) bool {
	switch a.settingsBackend() {
	case "gvisor":
		return true
	case "", "auto":
		return info != nil || !a.kvmUsable()
	}
	return false
}

// settingsBackend returns the backend of settings.yaml, or "".
func (a *app) settingsBackend() string {
	p, err := a.d.Paths()
	if err != nil {
		return ""
	}
	s, err := config.Load(p.SettingsFile())
	if err != nil {
		return ""
	}
	return s.Backend
}

func (a *app) kvmUsable() bool {
	if _, err := a.probes.stat("/dev/kvm"); err != nil {
		return false
	}
	return a.probes.openRW("/dev/kvm") == nil
}

// tunDevice is the device with which gVisor makes the network of a sandbox.
const tunDevice = "/dev/net/tun"

// tunProblems checks the network device of gVisor. Almost all distributions
// give all users access to it.
func (a *app) tunProblems() []hostProblem {
	const why = " gVisor needs it for the network of each sandbox."
	if _, err := a.probes.stat(tunDevice); errors.Is(err, os.ErrNotExist) {
		return []hostProblem{{name: "tun", root: true, text: "this computer has no " + tunDevice + "." + why,
			cmds: [][]string{{"modprobe", "tun"}},
			hint: "In a container, give it the device: --device " + tunDevice}}
	} else if err != nil || a.probes.openRW(tunDevice) == nil {
		return nil // The check of the backend tells the other problems.
	}
	return []hostProblem{{name: "tun", root: true, text: "your user cannot open " + tunDevice + "." + why +
		" The command gives all users access to it, which is the usual setting.",
		cmds: [][]string{{"chmod", "0666", tunDevice}},
		hint: "Ask your administrator for read and write access to " + tunDevice + "."}}
}

// idMapProblems checks newuidmap and newgidmap.
func (a *app) idMapProblems() []hostProblem {
	const why = " gVisor needs it for the users in a sandbox."
	for _, n := range []string{"newuidmap", "newgidmap"} {
		c := a.checkIDMap(n, false)
		if c.Status != checkFail {
			continue
		}
		p := hostProblem{name: "uidmap", text: "the program " + n + " is not installed." + why, root: true, hint: c.Hint}
		if path, err := a.findIDMap(n); err == nil {
			p.text = path + " cannot write the ID maps, because it has no setuid bit." + why
			p.cmds = [][]string{{"chmod", "u+s", path}}
			if n == "newuidmap" {
				if g, err := a.findIDMap("newgidmap"); err == nil && a.checkIDMap("newgidmap", false).Status == checkFail {
					p.cmds[0] = append(p.cmds[0], g)
				}
			}
			return []hostProblem{p}
		}
		if cmd := a.uidmapPackage(); cmd != nil {
			p.cmds = [][]string{cmd}
		}
		return []hostProblem{p}
	}
	return nil
}

// uidmapPackage returns the command that installs newuidmap and newgidmap
// on this distribution, or nil when setup does not know it.
func (a *app) uidmapPackage() []string {
	return a.packageCommand(uidmapPackages)
}

// The packages with newuidmap and newgidmap, with git and with the
// completion of bash, for each package manager.
var (
	uidmapPackages         = map[string]string{"apt-get": "uidmap", "dnf": "shadow-utils", "pacman": "shadow", "zypper": "shadow", "apk": "shadow-uidmap"}
	bashCompletionPackages = map[string]string{"apt-get": "bash-completion", "dnf": "bash-completion", "pacman": "bash-completion",
		"zypper": "bash-completion", "apk": "bash-completion"}
	gitPackages = map[string]string{"apt-get": "git", "dnf": "git", "pacman": "git", "zypper": "git", "apk": "git"}
)

// packageCommand returns the command that installs a package on this
// distribution, or nil when Sandpit does not know it. names has the name of
// the package for each package manager.
func (a *app) packageCommand(names map[string]string) []string {
	for _, id := range a.distribution() {
		var cmd []string
		switch id {
		case "debian", "ubuntu":
			cmd = []string{"apt-get", "install", "-y"}
		case "fedora", "rhel", "centos":
			cmd = []string{"dnf", "install", "-y"}
		case "arch":
			cmd = []string{"pacman", "-S", "--needed", "--noconfirm"}
		case "suse", "opensuse":
			cmd = []string{"zypper", "--non-interactive", "install"}
		case "alpine":
			cmd = []string{"apk", "add"}
		default:
			continue
		}
		if _, err := a.probes.lookPath(cmd[0]); err == nil && names[cmd[0]] != "" {
			return append(cmd, names[cmd[0]])
		}
	}
	return nil
}

// packageHint returns the command of packageCommand for a hint, or the
// command for Debian and Ubuntu as an example.
func (a *app) packageHint(names map[string]string) string {
	if cmd := a.packageCommand(names); cmd != nil {
		return "Run: sudo " + strings.Join(cmd, " ")
	}
	return "Use the package manager of this computer, for example: sudo apt install " + names["apt-get"]
}

// distribution returns the ID of the Linux distribution, then the IDs that
// it is like.
func (a *app) distribution() []string {
	data, err := a.probes.readFile("/etc/os-release")
	if err != nil {
		return nil
	}
	vals := map[string]string{}
	sc := bufio.NewScanner(strings.NewReader(string(data)))
	for sc.Scan() {
		if k, v, ok := strings.Cut(strings.TrimSpace(sc.Text()), "="); ok {
			vals[k] = strings.Trim(v, `"'`)
		}
	}
	return strings.Fields(vals["ID"] + " " + vals["ID_LIKE"])
}

// subIDProblems checks the subordinate IDs of the user.
func (a *app) subIDProblems() []hostProblem {
	flags := map[string]string{"/etc/subuid": "--add-subuids", "/etc/subgid": "--add-subgids"}
	user := a.probes.username()
	uids, uidErr := a.probes.readFile("/etc/subuid")
	gids, gidErr := a.probes.readFile("/etc/subgid")
	own := []int{a.probes.uid()}
	if a.probes.gid != nil {
		own = append(own, a.probes.gid())
	}
	r := userns.FreeRange(uids, gids, own...)
	ids := strconv.Itoa(r.Start) + "-" + strconv.Itoa(r.Start+r.Count-1)
	var missing []string
	cmd := []string{"usermod"}
	for _, f := range []string{"/etc/subuid", "/etc/subgid"} {
		if a.checkSubIDs(f, false).Status == checkFail {
			missing = append(missing, f)
			cmd = append(cmd, flags[f], ids)
		}
	}
	if len(missing) == 0 {
		return nil
	}
	p := hostProblem{name: "subids", root: true,
		text: "your user has no range of 65536 subordinate IDs in " + strings.Join(missing, " and ") + ". gVisor gives them to the users in a sandbox.",
		hint: "If usermod does not know your user, for example a user of a directory service, add the line " + user + ":" + strconv.Itoa(r.Start) + ":" + strconv.Itoa(r.Count) + " to " + strings.Join(missing, " and ") + "."}
	// usermod does not make the files.
	var absent []string
	for f, err := range map[string]error{"/etc/subuid": uidErr, "/etc/subgid": gidErr} {
		if errors.Is(err, os.ErrNotExist) {
			absent = append(absent, f)
		}
	}
	if len(absent) > 0 {
		slices.Sort(absent)
		slices.Reverse(absent)
		p.cmds = append(p.cmds, append([]string{"touch"}, absent...))
	}
	p.cmds = append(p.cmds, append(cmd, user))
	return []hostProblem{p}
}

// usernsProblems checks the kernel settings that turn off the user
// namespaces.
func (a *app) usernsProblems() []hostProblem {
	var lines []string
	if v, ok := a.readSysctl("/proc/sys/user/max_user_namespaces"); ok && v == "0" {
		lines = append(lines, "user.max_user_namespaces=15000")
	}
	if v, ok := a.readSysctl("/proc/sys/kernel/unprivileged_userns_clone"); ok && v == "0" {
		lines = append(lines, "kernel.unprivileged_userns_clone=1")
	}
	if len(lines) == 0 {
		return nil
	}
	p := hostProblem{name: "userns", root: true,
		text: "a kernel setting of this computer turns off user namespaces. A sandbox needs them. An administrator can have turned them off on purpose.",
		hint: "Look for the setting in /etc/sysctl.conf and /etc/sysctl.d."}
	for _, l := range lines {
		p.cmds = append(p.cmds, []string{"sh", "-c", "echo " + l + " >> " + sysctlFile})
	}
	p.cmds = append(p.cmds, []string{"sysctl", "-p", sysctlFile})
	return []hostProblem{p}
}

// The places of the binaries of a package, in the AppArmor profiles.
const (
	pkgDaemon = "/usr/bin/sandpitd"
	pkgLib    = "/usr/lib/sandpit/"
)

const apparmorDir = "/etc/apparmor.d/"

// safePath matches a path that needs no quotes in an AppArmor profile and
// that is no pattern.
var safePath = regexp.MustCompile(`^(/[A-Za-z0-9._+-]+)+$`)

// apparmorProblems checks the restriction of user namespaces by AppArmor,
// for example on Ubuntu 23.10 and later. Only root can read the list of the
// loaded profiles. So before the daemon runs, a profile file with the path
// of the daemon counts as loaded. When the daemon then has no backend that
// works (info), setup offers to load the profile again.
func (a *app) apparmorProblems(info *api.SystemInfo) []hostProblem {
	c, ok := a.checkAppArmor(false)
	if !ok || c.Status == checkOK {
		return nil
	}
	p := hostProblem{name: "apparmor", root: true,
		text: "AppArmor on this computer lets a program make user namespaces only with a profile. The profile of Sandpit permits them for sandpitd, sandpit-vmm and runsc only, and does not change other programs.",
		hint: "See the section AppArmor on Ubuntu in " + docInstall}
	bins, err := a.sandpitBinaries()
	if err != nil {
		p.hint = err.Error() + ". " + p.hint
		return []hostProblem{p}
	}
	name := "sandpit"
	if old, err := a.probes.readFile(apparmorDir + name); err == nil && !profileFor(string(old), bins) {
		// The file is for other binaries, for example the package. The
		// profiles of this user go in another file.
		if name = "sandpit-" + a.probes.username(); !safePath.MatchString("/" + name) {
			return []hostProblem{p}
		}
	}
	file := apparmorDir + name
	load := []string{"apparmor_parser", "-r", file}
	if old, err := a.probes.readFile(file); err == nil && profileFor(string(old), bins) {
		if info == nil {
			return nil
		}
		p.text = "AppArmor on this computer lets a program make user namespaces only with a profile. The file " + file + " has the profile of Sandpit, but it is possibly not loaded."
		p.cmds = [][]string{load}
		return []hostProblem{p}
	}
	if _, err := a.probes.stat(apparmorDir + "abi/4.0"); err != nil {
		return []hostProblem{p}
	}
	text := profileText(bins, strings.TrimPrefix(name, "sandpit"))
	src, err := a.setupFile(name+".apparmor", text)
	if err != nil {
		p.hint = err.Error()
		return []hostProblem{p}
	}
	p.prepare = src.write
	p.cmds = [][]string{{"install", "-m", "0644", src.path, file}, load}
	return []hostProblem{p}
}

// binaries are the real paths of the programs that need user namespaces.
type binaries struct{ daemon, vmm, runsc string }

// sandpitBinaries finds the binaries as the daemon does. A binary that is
// not there gets its place in a package.
func (a *app) sandpitBinaries() (binaries, error) {
	b := binaries{vmm: pkgLib + "sandpit-vmm", runsc: pkgLib + "runsc"}
	var err error
	if b.daemon, err = a.daemonBinary(); err != nil {
		return b, errors.New("cannot find sandpitd")
	}
	b.daemon = a.realPath(b.daemon)
	if p := a.findVMM(b.daemon); p != "" {
		b.vmm = p
	}
	explicit, _ := a.settingsRunsc()
	if p, err := a.findRunsc(explicit); err == nil {
		b.runsc = a.realPath(p)
	}
	for _, p := range []string{b.daemon, b.vmm, b.runsc} {
		if !safePath.MatchString(p) {
			return b, errors.New("the path " + clean(p) + " has a character that an AppArmor profile cannot have")
		}
	}
	return b, nil
}

// findVMM finds sandpit-vmm: next to the daemon, in PATH, then in the
// library folders of the daemon. It returns "" when there is none.
func (a *app) findVMM(daemon string) string {
	dir := filepath.Dir(daemon)
	places := []string{filepath.Join(dir, "sandpit-vmm")}
	if p, err := a.probes.lookPath("sandpit-vmm"); err == nil {
		places = append(places, p)
	}
	places = append(places, filepath.Join(dir, "lib", "sandpit", "sandpit-vmm"),
		filepath.Join(filepath.Dir(dir), "lib", "sandpit", "sandpit-vmm"), pkgLib+"sandpit-vmm")
	for _, p := range places {
		if fi, err := a.probes.stat(p); err == nil && !fi.IsDir() {
			return a.realPath(p)
		}
	}
	return ""
}

func (a *app) realPath(p string) string {
	if r, err := realpath.Eval(p); err == nil {
		return r
	}
	return p
}

// profileFor tells if the AppArmor profiles in text are for the binaries b.
func profileFor(text string, b binaries) bool {
	for _, p := range []string{b.daemon, b.vmm, b.runsc} {
		if !strings.Contains(text, " "+p+" ") {
			return false
		}
	}
	return true
}

// profileText returns the AppArmor profiles for the binaries b. The names
// of the profiles get the suffix, because a second profile with the same
// name replaces the first one.
func profileText(b binaries, suffix string) string {
	r := strings.NewReplacer(
		" "+pkgDaemon+" flags", " "+b.daemon+" flags",
		" "+pkgLib+"sandpit-vmm flags", " "+b.vmm+" flags",
		" "+pkgLib+"runsc flags", " "+b.runsc+" flags",
		" "+pkgLib+"gvisor-bin/* flags", " "+filepath.Join(filepath.Dir(b.runsc), "gvisor-bin")+"/* flags",
		"profile sandpitd", "profile sandpitd"+suffix,
		"profile sandpit-vmm", "profile sandpit-vmm"+suffix,
		"profile sandpit-runsc", "profile sandpit-runsc"+suffix,
		"profile sandpit-gvisor-bin", "profile sandpit-gvisor-bin"+suffix,
	)
	return r.Replace(apparmor.Profiles)
}

// setupFile is a file that a command of an administrator reads.
type setupFile struct{ path, text string }

// setupFile returns a file in the state folder. write makes it.
func (a *app) setupFile(name, text string) (setupFile, error) {
	p, err := a.d.Paths()
	if err != nil {
		return setupFile{}, err
	}
	return setupFile{filepath.Join(p.StateDir, "setup", name), text}, nil
}

func (f setupFile) write() error {
	if err := os.MkdirAll(filepath.Dir(f.path), 0o700); err != nil {
		return err
	}
	return os.WriteFile(f.path, []byte(f.text), 0o600)
}

// kvmProblem returns the problem of a user who cannot open /dev/kvm. The
// sandboxes work with no KVM, but with KVM each sandbox is a microVM.
func (a *app) kvmProblem() (hostProblem, bool) {
	if a.probes.goos != "linux" && a.probes.goos != "" || a.probes.uid() == 0 {
		return hostProblem{}, false
	}
	if b := a.settingsBackend(); b == "gvisor" {
		return hostProblem{}, false
	}
	if _, err := a.probes.stat("/dev/kvm"); err != nil || a.probes.openRW("/dev/kvm") == nil {
		return hostProblem{}, false
	}
	user := a.probes.username()
	p := hostProblem{name: "kvm", root: true, optional: a.settingsBackend() == "" || a.settingsBackend() == "auto",
		text:  "this computer has KVM, but your user cannot use /dev/kvm. With KVM, each sandbox is a microVM with its own Linux kernel.",
		after: "Log out and log in again. When the sandboxes keep running after a logout (lingering), restart the computer."}
	members, ok := a.group("kvm")
	switch {
	case !ok:
		p.hint = "Ask your administrator for access to /dev/kvm."
	case slices.Contains(members, user):
		p.text = "your user is in the group kvm now, but this session started before that."
		p.hint, p.after = p.after, ""
	default:
		p.cmds = [][]string{{"usermod", "-aG", "kvm", user}}
	}
	return p, true
}

// group returns the members of a group of /etc/group.
func (a *app) group(name string) ([]string, bool) {
	data, err := a.probes.readFile("/etc/group")
	if err != nil {
		return nil, false
	}
	for line := range strings.Lines(string(data)) {
		if f := strings.Split(strings.TrimSpace(line), ":"); len(f) == 4 && f[0] == name {
			return strings.Split(f[3], ","), true
		}
	}
	return nil, false
}

// vmmEntitlement lets a program on macOS start virtual machines.
const vmmEntitlement = "com.apple.security.virtualization"

// macProblems checks the version of macOS and the signature of sandpit-vmm.
func (a *app) macProblems(*api.SystemInfo) []hostProblem {
	var out []hostProblem
	if v, err := a.probes.stdout("sw_vers", "-productVersion"); err == nil {
		v = strings.TrimSpace(v)
		major, _, _ := strings.Cut(v, ".")
		if n, err := strconv.Atoi(major); err == nil && n < 13 {
			out = append(out, hostProblem{name: "macos", text: "this computer has macOS " + clean(v) + ". The sandboxes need macOS 13 or later.",
				hint: "Update macOS in System Settings > General > Software Update."})
		}
	}
	daemon, err := a.daemonBinary()
	if err != nil {
		return out
	}
	vmm := a.findVMM(a.realPath(daemon))
	if vmm == "" {
		return out
	}
	if _, err := a.probes.lookPath("codesign"); err != nil {
		return out
	}
	if ent, err := a.probes.run("codesign", "-d", "--entitlements", "-", "--xml", vmm); err == nil && strings.Contains(ent, vmmEntitlement) {
		return out
	}
	p := hostProblem{name: "entitlement", root: a.probes.openRW(vmm) != nil,
		text: vmm + " has no signature with the virtualisation entitlement, so macOS does not let it start a virtual machine. The command signs it on this computer.",
		hint: "See the section macOS in " + docInstall}
	src, err := a.setupFile("vz.entitlements", macos.VMMEntitlements)
	if err != nil {
		p.hint = err.Error()
		return append(out, p)
	}
	p.prepare = src.write
	p.cmds = [][]string{{"codesign", "--force", "--sign", "-", "--entitlements", src.path, vmm}}
	return append(out, p)
}

// asRoot adds sudo to a command, or doas when there is no sudo. With no
// question possible, sudo stops when it needs a password. ok is false when
// the user has no way to run the command as root here.
func (a *app) asRoot(argv []string, ask bool) (cmd []string, ok bool) {
	if a.probes.uid() == 0 {
		return argv, true
	}
	for _, s := range []string{"sudo", "doas"} {
		if _, err := a.probes.lookPath(s); err != nil {
			continue
		}
		cmd = []string{s}
		if !ask {
			cmd = append(cmd, "-n")
		}
		return append(cmd, argv...), true
	}
	return argv, false
}

// runTerminal runs a command that can ask the user a question, for example
// the password of sudo. All its output goes to out. When ctx ends, the
// command gets an interrupt, and runTerminal waits for its end: a package
// manager must not stop in the middle of its work.
func runTerminal(ctx context.Context, argv []string, stdin io.Reader, out io.Writer) error {
	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
	if f, ok := stdin.(*os.File); ok {
		cmd.Stdin = f
	}
	cmd.Stdout, cmd.Stderr = out, out
	cmd.Cancel = func() error { return cmd.Process.Signal(os.Interrupt) }
	return cmd.Run()
}
