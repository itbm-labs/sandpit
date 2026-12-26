package cli

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/itbm-labs/sandpit/internal/backend/gvisor/runscpath"
	"github.com/itbm-labs/sandpit/internal/config"
	"github.com/itbm-labs/sandpit/internal/diskspace"
	"github.com/itbm-labs/sandpit/internal/settings"
	"github.com/itbm-labs/sandpit/internal/sshagent"
	"github.com/itbm-labs/sandpit/internal/termtext"
	"github.com/itbm-labs/sandpit/internal/userns"
	"github.com/itbm-labs/sandpit/internal/version"
	"github.com/itbm-labs/sandpit/internal/workspace"
	"github.com/itbm-labs/sandpit/pkg/api"
	"github.com/itbm-labs/sandpit/pkg/client"
)

// probes are the host checks of doctor and daemon start. Tests replace
// them.
type probes struct {
	lookPath   func(string) (string, error)
	readFile   func(string) ([]byte, error)
	stat       func(string) (fs.FileInfo, error)
	executable func() (string, error)
	// run runs a command and returns its combined output.
	run func(name string, args ...string) (string, error)
	// output runs a command and returns only its standard output. When it
	// is nil, stdout uses run.
	output func(name string, args ...string) (string, error)
	// terminal runs a command with the terminal of the user (see
	// runTerminal). When it is nil, setup uses runTerminal.
	terminal func(ctx context.Context, argv []string, stdin io.Reader, out io.Writer) error
	// start starts a command and does not wait.
	start func(*exec.Cmd) error
	uid   func() int
	// username returns the name of the current user.
	username func() string
	// hasFileCaps tells if a file has file capabilities.
	hasFileCaps func(path string) bool
	// openRW tells if the user can open a file for reading and writing.
	openRW func(path string) error
	// evalSymlinks resolves links. When it is nil, doctor resolves none.
	evalSymlinks func(string) (string, error)
	// gid returns the group ID. When it is nil, doctor uses uid.
	gid func() int
	// sshProbe probes the SSH agent of the host. When it is nil, doctor
	// uses sshagent.Probe.
	sshProbe func(ctx context.Context, configured string) sshagent.Info
	// sshDiscover finds the SSH agent socket of the host. When it is nil,
	// doctor uses sshagent.Discover.
	sshDiscover func(configured string) (sshagent.Socket, error)
	// homeFolders returns the home folders of the check for sensitive
	// folders (sensitive.go). When it is nil, the CLI has no check of its
	// own, and only the daemon checks.
	homeFolders func(p string) []string
	// goos is the operating system of the host, as runtime.GOOS. When it
	// is empty, doctor runs the checks of Linux.
	goos string
	// goarch is the architecture of the host, as runtime.GOARCH. When it is
	// empty, doctor uses runtime.GOARCH.
	goarch string
	// whp checks the Windows Hypervisor Platform (see checkHypervisor).
	// When it is nil, doctor uses checkHypervisor.
	whp func() error
	// hostClipboard returns the clipboard of this computer, or nil. When it
	// is nil, the CLI uses hostclip.Find.
	hostClipboard func() hostClipboard
	// sameContent tells if two files have the same bytes. When it is nil,
	// doctor uses sameFileContent.
	sameContent func(a, b string) (bool, error)
	// identity returns the names of the user and of this computer. When it
	// is nil, doctor uses hostIdentity.
	identity func() identity
	// errTerminal tells if stderr is a terminal. When it is nil, the CLI
	// looks at stderr itself.
	errTerminal func() bool
	// diskFree returns the free disk space of the file system of a folder.
	// When it is nil, doctor does not check the disk space.
	diskFree func(dir string) (int64, error)
}

func defaultProbes() *probes {
	return &probes{
		lookPath:   exec.LookPath,
		readFile:   os.ReadFile,
		stat:       os.Stat,
		executable: os.Executable,
		run: func(name string, args ...string) (string, error) {
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			out, err := exec.CommandContext(ctx, name, args...).CombinedOutput()
			return string(out), err
		},
		output: func(name string, args ...string) (string, error) {
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			out, err := exec.CommandContext(ctx, name, args...).Output()
			return string(out), err
		},
		start: func(c *exec.Cmd) error { return c.Start() },
		uid:   os.Getuid,
		username: func() string {
			if u, err := user.Current(); err == nil {
				return u.Username
			}
			return os.Getenv("USER")
		},
		homeFolders: workspace.HomeFolders,
		hasFileCaps: hasFileCaps,
		openRW: func(p string) error {
			f, err := os.OpenFile(p, os.O_RDWR, 0)
			if err != nil {
				return err
			}
			return f.Close()
		},
		evalSymlinks: filepath.EvalSymlinks,
		gid:          os.Getgid,
		goos:         runtime.GOOS,
		whp:          checkHypervisor,
		sameContent:  sameFileContent,
		diskFree:     diskspace.Free,
	}
}

// stdout runs a command and returns its standard output, with no text of
// the standard error.
func (p *probes) stdout(name string, args ...string) (string, error) {
	if p.output == nil {
		return p.run(name, args...)
	}
	return p.output(name, args...)
}

// Check statuses.
const (
	checkOK   = "ok"
	checkWarn = "warn"
	checkFail = "fail"
	checkInfo = "info"
)

// check is the result of one doctor check.
type check struct {
	// ID is the name for scripts. It does not change when the name for
	// people changes. When it is empty, it comes from the name (checkID).
	ID      string `json:"id"`
	Name    string `json:"name"`
	Status  string `json:"status"`
	Message string `json:"message"`
	Hint    string `json:"hint,omitempty"`
	// Keys are the public keys of the SSH agent check.
	Keys []sshKeyInfo `json:"keys,omitempty"`

	// backend is the backend of the check, when it has one, and down tells
	// that this backend does not work (see backendUse).
	backend string
	down    bool
}

func (a *app) doctorCmd() *cobra.Command {
	var (
		format, bundle, backend string
		isolation               bool
	)
	cmd := &cobra.Command{
		Use:   "doctor",
		Short: "Check the host for Sandpit",
		Long: `Doctor checks that the host can run sandboxes: gVisor (runsc), the
newuidmap and newgidmap helpers, subordinate IDs, user namespaces, the
Ubuntu AppArmor restriction, /dev/kvm, the Windows Hypervisor Platform,
Git and the Git remote helper git-remote-sandpit, the free disk space, the
settings, the daemon, the backends, the resource limits, the organisation
policy, the secret store, the secrets, the registry mirror, the proxy and
the SSH agent of the host. Each check shows ok, warn, fail or info, and a hint.

The last line tells what new sandboxes are, for example "Ready: new
sandboxes are microVMs (libkrun)." Doctor returns exit code 1 when a check
fails or when new sandboxes do not work.

A check fails only when you use the part. You use the backend of new
sandboxes and the backends of your sandboxes. A missing part of another
backend gives an info line. For example, a computer with KVM needs no
runsc. When no daemon runs, the settings and /dev/kvm tell doctor which
backend a daemon selects.

With --json, doctor prints a list of checks. The field "id" of a check
does not change in a later version, so use it in scripts.
See docs/troubleshooting.md for the IDs.

For a bug report, --format markdown prints the text for the bug form, and
--bundle writes an archive with the result of doctor, the versions, the
settings with no secrets, the last lines of the logs and the states of the
sandboxes. Both replace secrets, the name of the user, the names of the
sandboxes and private paths. Doctor sends nothing: look at the result, and
share it yourself. With these flags, the exit code does not tell the result
of the checks.

With --isolation, doctor starts two small sandboxes and tries to leave the
first one as root: it looks for the files, the servers and the kernel of this
computer, the metadata address of a cloud, the other sandbox, a blocked host
and the value of a secret. It prints a table with pass or fail for each
check, and removes the sandboxes. Exit code 1 tells that a check failed. The
result "skip" tells that a check could not prove something. See "Check the
isolation yourself" in docs/security.md.

The libkrun backend needs /dev/kvm, libkrun, the guest kernel (libkrunfw)
and the guest tools of the Sandpit release. The daemon checks them, and
the "backend libkrun" line shows the result. On Linux, the backend auto
selects libkrun when it works, else gVisor. On macOS, the daemon has only
the vz backend. Doctor fails when the daemon does not have the default
backend, for example the backend setting vz on Linux.

On macOS, doctor does not do the checks of runsc, newuidmap, newgidmap,
the subordinate IDs, the user namespaces, AppArmor and /dev/kvm. These
checks are for the Linux backends. The "backend vz" line shows if the vz
backend works.

On Windows, the daemon has only the openvmm backend: OpenVMM on the
Windows Hypervisor Platform (WHP). Doctor does not do the checks of the
Linux backends there. The "whp" line shows if the hypervisor runs. The
"backend openvmm" line shows if the daemon can boot a test VM in the jail
of a helper. The "openvmm", "guest kernel" and "jail" lines show the
openvmm.exe program, the guest kernel and the jail that the daemon uses.
The "pipe" line shows the named pipe of the daemon and the user of the
daemon. The release puts git-remote-sandpit.exe next to sandpit.exe as a
copy, because Windows has no symbolic links for all users.

Clone mode needs git on the host, and git-remote-sandpit in PATH: git
fetch runs it for a remote with a sandpit:: URL. The release packages and
make install add it as a link to sandpit. A missing helper gives a
warning, because only clone mode needs it.

The "disk space" line shows the free space of the disk with the data
folder: the templates and the disks of the sandboxes. Below 10 GiB it is a
warning. When the disk is full, it is a failure: a sandbox cannot start.

The "settings" lines show an error in settings.yaml, each value that is out
of its limits, and each key that Sandpit does not know, with its line
number. Such a key has no effect.

The "notifications" line shows which program tells you that an agent needs
you: the desktop app, the daemon, or only an attached terminal.

The "mirror" line shows if new sandboxes pull container images through
the registry mirror of the daemon, the size of its cache, and if the
mirror uses the registry credentials of the host. The mirror is not
available when its cache does not open. Then the daemon log tells why.

The "network log" line is there only when the daemon could not write some
records of the policy log to the disk. These records are lost.

A "sandbox" line names a sandbox that cannot start before a repair, for
example because the daemon stopped before the create finished, or because
the daemon cannot read the state file of the sandbox. The hint tells what
to do.

The SSH agent check shows the socket that the daemon forwards to sandboxes,
where the daemon found it, and the public keys of the agent. Give a
fingerprint or a comment of a key to run or create with --ssh-key. The
daemon does not read SSH_AUTH_SOCK. When the shell uses another agent,
the hint has the command that sets ssh_agent.socket.

On a remote host (--host), the host checks are for the server, so doctor
runs only the checks of the connection: the daemon, the versions of the
CLI and the daemon, the transport, the scope of the credentials and, for a
tcp:// host, the end dates of the client certificate and of the server
certificate. A certificate that ends in less than 14 days gives a warning.
Run sandpit doctor on the server for the host checks.`,
		Args: noArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			switch format {
			case "", "text":
				format = "table"
			case "table", "json", "markdown":
			default:
				return usagef(cmd, "unknown format %q: use table, json or markdown", format)
			}
			switch {
			case isolation && (format == "markdown" || cmd.Flags().Changed("bundle")):
				return usagef(cmd, "--isolation does not work with --bundle or --format markdown")
			case isolation:
				return a.isolationCmd(cmd, backend, format == "json")
			case backend != "":
				return usagef(cmd, "--backend needs --isolation")
			}
			if cmd.Flags().Changed("bundle") {
				if format == "markdown" {
					return usagef(cmd, "--bundle and --format markdown do not work together: run the command two times")
				}
				return a.writeBundle(cmd, bundle, format == "json")
			}
			if format == "markdown" {
				_, err := fmt.Fprint(a.out, a.markdown(a.newReport(cmd.Context())))
				return err
			}
			checks := a.doctorChecks(cmd.Context())
			if format == "json" {
				if err := a.printJSON(checks); err != nil {
					return err
				}
			} else {
				writeChecks(a.out, checks)
			}
			return checksError(checks, format != "table")
		},
	}
	cmd.Flags().StringVar(&format, "format", "table", "output format: table, json, or markdown for a bug report")
	cmd.Flags().StringVar(&bundle, "bundle", "", "write the diagnostics for a bug report to this new .tar.gz file, with no secrets")
	cmd.Flags().BoolVar(&isolation, "isolation", false, "start two small sandboxes, and check that the first one cannot reach this computer, the other sandbox, blocked hosts and secrets")
	cmd.Flags().StringVar(&backend, "backend", "", "backend of the sandboxes of --isolation (the default is the backend of new sandboxes)")
	return cmd
}

// writeChecks writes the checks as text. The last line is the check "ready".
func writeChecks(w io.Writer, checks []check) {
	width := 0
	for _, c := range checks {
		width = max(width, len(c.Name))
	}
	for _, c := range checks {
		if c.ID == readyID {
			fmt.Fprintf(w, "\n%s\n", readyLine(c))
			continue
		}
		fmt.Fprintf(w, "%-4s  %-*s  %s\n", c.Status, width, c.Name, oneLine(c.Message))
		for _, k := range c.Keys {
			fmt.Fprintf(w, "      %-*s  Key: %s\n", width, "", k.text())
		}
		if c.Hint != "" && c.Status != checkOK {
			fmt.Fprintf(w, "      %-*s  Hint: %s\n", width, "", oneLine(c.Hint))
		}
	}
}

// checksError returns the error of doctor when a check failed. With quiet, it
// has no text, because the output is for a program.
func checksError(checks []check, quiet bool) error {
	failed, ready := 0, true
	for _, c := range checks {
		switch {
		case c.Status != checkFail:
		case c.ID == readyID:
			ready = false
		default:
			failed++
		}
	}
	switch {
	case failed == 0 && ready:
		return nil
	case quiet:
		return &exitError{code: exitFailed}
	case failed == 0:
		return &stopError{code: exitFailed, msg: "new sandboxes do not work"}
	}
	return &stopError{code: exitFailed, msg: plural(failed, "check") + " failed"}
}

func (a *app) runChecks(ctx context.Context) []check {
	if a.remote() {
		return a.checkRemote(ctx, time.Now())
	}
	p := a.probes
	var out []check
	if p.goos == "windows" {
		// On Windows, the daemon has only the openvmm backend. The checks
		// of gVisor, the user namespaces and /dev/kvm are for Linux, so
		// doctor does not run them.
		out = append(out, check{Name: "host", Status: checkInfo,
			Message: "Windows: the daemon has only the openvmm backend. The line \"backend openvmm\" tells if it works."})
		out = append(out, a.checkWHP(), a.checkGit(), a.checkGitHelper())
		out = append(out, a.checkDiskSpace()...)
		out = append(out, a.checkSettings()...)
		return append(out, a.checkDaemon(ctx)...)
	}
	if p.goos == "darwin" {
		// On macOS, the daemon has only the vz backend. The checks of
		// gVisor, the user namespaces and /dev/kvm are for Linux, so
		// doctor does not run them. The backend vz line of the daemon
		// tells if the vz backend works.
		out = append(out, check{Name: "host", Status: checkInfo,
			Message: "macOS: the daemon has only the vz backend. The line \"backend vz\" tells if it works."})
		out = append(out, a.checkGit(), a.checkGitHelper())
		out = append(out, a.checkDiskSpace()...)
		out = append(out, a.checkSettings()...)
		return append(out, a.checkDaemon(ctx)...)
	}
	root := p.uid() == 0
	out = append(out, a.checkRunsc())
	for _, h := range []string{"newuidmap", "newgidmap"} {
		out = append(out, a.checkIDMap(h, root))
	}
	for _, f := range []string{"/etc/subuid", "/etc/subgid"} {
		out = append(out, a.checkSubIDs(f, root))
	}
	out = append(out, a.checkUserns(root))
	if c, ok := a.checkAppArmor(root); ok {
		out = append(out, c)
	}
	out = append(out, a.checkKVM())
	out = append(out, a.checkGit(), a.checkGitHelper())
	out = append(out, a.checkDiskSpace()...)
	out = append(out, a.checkSettings()...)
	out = append(out, a.checkDaemon(ctx)...)
	return out
}

// checkSettings checks settings.yaml: an error in the file, values that are
// out of their limits, and keys that have no effect. With no file, it has no
// line.
func (a *app) checkSettings() []check {
	p, err := a.d.Paths()
	if err != nil {
		// The daemon check gives this error.
		return nil
	}
	file := p.SettingsFile()
	if _, err := os.Stat(file); errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	c := check{Name: "settings"}
	s, err := config.Load(file)
	if err != nil {
		c.Status, c.Message = checkFail, "the settings file has an error: "+err.Error()
		c.Hint = "Correct the file with: sandpit settings edit. A daemon that runs keeps the old settings, and a new daemon does not start."
		if errors.Is(err, fs.ErrPermission) {
			c.Message, c.Hint = "cannot read the settings file: "+err.Error(), settingsAccessHint(file)+". A daemon that runs keeps the old settings, and a new daemon does not start."
		}
		return []check{c}
	}
	keys, err := config.UnknownKeys(file)
	if err != nil {
		c.Status, c.Message = checkInfo, err.Error()
		return []check{c}
	}
	var out []check
	c.Status = checkWarn
	for _, err := range s.LimitErrors() {
		c.Message, c.Hint = file+": "+err.Error(), "Correct the value: sandpit settings edit"
		out = append(out, c)
	}
	for _, k := range keys {
		c.Message, c.Hint = file+": "+k.String(), "Correct the key, or remove it. To see the keys, run: sandpit settings ls"
		out = append(out, c)
	}
	if n := len(out); n > maxSettingsLines {
		c.Message, c.Hint = fmt.Sprintf("%s has %d more problems", file, n-maxSettingsLines), ""
		return append(out[:maxSettingsLines], c)
	}
	if out == nil {
		c.Status, c.Message = checkOK, file
		out = append(out, c)
	}
	return out
}

// maxSettingsLines is the largest number of problems of the settings file
// that doctor shows one by one.
const maxSettingsLines = 10

// checkDiskSpace checks the free disk space of the folders of the daemon.
// The data folder always has a line. The other folders have a line only
// when their disk is full.
func (a *app) checkDiskSpace() []check {
	if a.probes.diskFree == nil {
		return nil
	}
	p, err := a.d.Paths()
	if err != nil {
		// The daemon check gives this error.
		return nil
	}
	c := check{Name: "disk space"}
	free, err := a.freeSpace(p.DataDir)
	if err != nil {
		c.Status, c.Message = checkInfo, "the free space for "+p.DataDir+" is not known: "+err.Error()
		return []check{c}
	}
	c.Message = fmt.Sprintf("%s free for the data folder %s", termtext.Size(free), p.DataDir)
	switch {
	case free < diskspace.FullBytes:
		c.Status, c.Message = checkFail, diskspace.Message+": "+c.Message
		c.Hint = diskspace.Hint
	case free < diskspace.LowBytes:
		c.Status = checkWarn
		c.Hint = "The templates and the disks of the sandboxes can need more. Free some disk space. To see what Sandpit uses, run: sandpit df"
	default:
		c.Status = checkOK
	}
	out := []check{c}
	if c.Status == checkFail {
		return out
	}
	for _, dir := range []string{p.ConfigDir, p.StateDir, p.RuntimeDir} {
		if free, err := a.freeSpace(dir); err == nil && free < diskspace.SmallFullBytes {
			out = append(out, check{Name: c.Name, Status: checkFail,
				Message: fmt.Sprintf("%s: %s free for the folder %s", diskspace.Message, termtext.Size(free), dir),
				Hint:    "Free some disk space in the file system of this folder, then restart the daemon."})
		}
	}
	return out
}

// freeSpace returns the free disk space for dir. A folder that does not
// exist yet gets the disk of its first parent folder that exists.
func (a *app) freeSpace(dir string) (int64, error) {
	for {
		n, err := a.probes.diskFree(dir)
		up := filepath.Dir(dir)
		if err == nil || !errors.Is(err, fs.ErrNotExist) || up == dir {
			return n, err
		}
		dir = up
	}
}

func (a *app) checkRunsc() check {
	c := check{Name: "runsc"}
	// The search is the one of the gVisor backend: runsc.path in the
	// settings (and nothing else when it is set), then PATH, then the
	// library folder of a tarball, then the package folder, then
	// /usr/local/bin. The first runsc with the gvisor-bin folder next to it
	// wins.
	explicit, _ := a.settingsRunsc()
	path, err := a.findRunsc(explicit)
	if err != nil {
		c.Status, c.Message = checkFail, clean(err.Error())
		var nse *runscpath.NoSidecarError
		switch {
		case explicit != "":
			c.Hint = "Correct the setting: " + setRunscPath + ". To use the runsc of Sandpit, or runsc from PATH or /usr/local/bin, remove it: sandpit settings unset runsc.path"
		case errors.As(err, &nse):
			c.Hint = "Install the complete gVisor release (runsc and " + runscpath.SidecarDir + ") in one folder, or select another runsc: " + setRunscPath + ". " + a.runscInstall().how
		default:
			c.Message = "gVisor (runsc) is not in PATH, the lib/sandpit folder next to sandpitd, " + runscpath.LibDir + " or /usr/local/bin"
			c.Hint = "Install gVisor " + runscpath.TestedRelease + ", the release that Sandpit is tested with, or give the path of runsc: " + setRunscPath + ". " + a.runscInstall().how
		}
		return c
	}
	return a.runscVersion(c, path)
}

// setRunscPath is the command that selects the runsc binary.
const setRunscPath = "sandpit settings set runsc.path /PATH/TO/runsc"

// findRunsc finds runsc as the daemon does. explicit is runsc.path of the
// settings.
func (a *app) findRunsc(explicit string) (string, error) {
	daemon, err := a.daemonBinary()
	if err != nil {
		daemon = ""
	}
	h := runscpath.Host{LookPath: a.probes.lookPath, Stat: a.probes.stat, EvalSymlinks: a.probes.evalSymlinks}
	return runscpath.Find(h, explicit, runscpath.Places(a.realPath(daemon)))
}

// settingsRunsc returns runsc.path from settings.yaml, if it is set.
func (a *app) settingsRunsc() (string, bool) {
	p, err := a.d.Paths()
	if err != nil {
		return "", false
	}
	s, err := config.Load(p.SettingsFile())
	if err != nil || s.Runsc.Path == "" {
		return "", false
	}
	return s.Runsc.Path, true
}

// runscVersion runs "runsc --version". As for the gVisor backend, a runsc
// that does not run, or that writes no version, fails the check.
func (a *app) runscVersion(c check, path string) check {
	v, err := a.probes.run(path, "--version")
	l := firstLine(strings.TrimSpace(v))
	if err == nil && l == "" {
		err = errors.New("no version output")
	}
	if err != nil {
		msg := err.Error()
		if l != "" {
			msg += ": " + l
		}
		c.Status, c.Message = checkFail, "runsc at "+path+" does not run: "+msg
		c.Hint = "Install the complete gVisor release again, or select another runsc: " + setRunscPath
		return c
	}
	c.Status, c.Message = checkOK, path+" ("+l+")"
	return c
}

// findIDMap finds newuidmap or newgidmap in PATH or in its usual folders.
func (a *app) findIDMap(name string) (string, error) {
	path, err := a.probes.lookPath(name)
	if err == nil {
		return path, nil
	}
	for _, p := range []string{"/usr/bin/" + name, "/usr/sbin/" + name, "/bin/" + name} {
		if _, serr := a.probes.stat(p); serr == nil {
			return p, nil
		}
	}
	return "", err
}

func (a *app) checkIDMap(name string, root bool) check {
	c := check{Name: name}
	path, err := a.findIDMap(name)
	if err != nil {
		if root {
			c.Status, c.Message = checkInfo, "not found; not needed when the daemon runs as root"
			return c
		}
		c.Status, c.Message = checkFail, name+" is not found; rootless gVisor needs it"
		c.Hint = "Install the package with " + name + ". " + a.packageHint(uidmapPackages)
		return c
	}
	fi, err := a.probes.stat(path)
	switch {
	case err != nil:
		c.Status, c.Message = checkWarn, path+": "+err.Error()
	case fi.Mode()&fs.ModeSetuid != 0 && ownedByRoot(fi):
		c.Status, c.Message = checkOK, path+" (setuid root)"
	case a.probes.hasFileCaps(path):
		c.Status, c.Message = checkOK, path+" (file capabilities)"
	case root:
		c.Status, c.Message = checkOK, path+" (the daemon runs as root)"
	default:
		c.Status, c.Message = checkFail, path+" has no setuid bit and no file capabilities"
		c.Hint = "Run: sudo chmod u+s " + path + " (or sudo setcap cap_setuid+ep " + path + ")"
	}
	return c
}

func (a *app) checkSubIDs(file string, root bool) check {
	c := check{Name: strings.TrimPrefix(file, "/etc/")}
	if root {
		c.Status, c.Message = checkOK, "not needed when the daemon runs as root"
		return c
	}
	name := a.probes.username()
	uid := a.probes.uid()
	// The hint gives a range that no other user has in one of the files. A
	// file that the CLI cannot read counts as empty.
	uids, _ := a.probes.readFile("/etc/subuid")
	gids, _ := a.probes.readFile("/etc/subgid")
	own := []int{uid}
	if a.probes.gid != nil {
		own = append(own, a.probes.gid())
	}
	hint := "Run: sudo " + userns.AddCommand(name, userns.FreeRange(uids, gids, own...))
	data, err := a.probes.readFile(file)
	if err != nil {
		c.Status, c.Message, c.Hint = checkFail, "cannot read "+file+": "+err.Error(), hint
		return c
	}
	// The rule of the daemon (userns.NewPlan): one range of at least
	// userns.MinRange IDs that does not hold the ID of the user itself.
	hostID := uid
	if file == "/etc/subgid" && a.probes.gid != nil {
		hostID = a.probes.gid()
	}
	r, err := userns.PickRange(bytes.NewReader(data), file, name, uid, hostID)
	if err != nil {
		c.Status, c.Message, c.Hint = checkFail, clean(err.Error()), hint
		return c
	}
	c.Status, c.Message = checkOK, fmt.Sprintf("%d IDs for %s", r.Count, name)
	return c
}

func (a *app) readSysctl(path string) (string, bool) {
	b, err := a.probes.readFile(path)
	if err != nil {
		return "", false
	}
	return strings.TrimSpace(string(b)), true
}

func (a *app) checkUserns(root bool) check {
	c := check{Name: "user namespaces"}
	if v, ok := a.readSysctl("/proc/sys/user/max_user_namespaces"); ok && v == "0" {
		c.Status, c.Message = checkFail, "user.max_user_namespaces is 0"
		c.Hint = "Run: sudo sysctl -w user.max_user_namespaces=15000"
		if root {
			c.Status = checkWarn
		}
		return c
	}
	if v, ok := a.readSysctl("/proc/sys/kernel/unprivileged_userns_clone"); ok && v == "0" && !root {
		c.Status, c.Message = checkFail, "kernel.unprivileged_userns_clone is 0, so users cannot make user namespaces"
		c.Hint = "Run: sudo sysctl -w kernel.unprivileged_userns_clone=1"
		return c
	}
	c.Status, c.Message = checkOK, "unprivileged user namespaces are allowed"
	if root {
		c.Message = "the daemon runs as root"
	}
	return c
}

func (a *app) checkAppArmor(root bool) (check, bool) {
	v, ok := a.readSysctl("/proc/sys/kernel/apparmor_restrict_unprivileged_userns")
	if !ok {
		return check{}, false
	}
	c := check{Name: "apparmor userns"}
	if v != "1" {
		c.Status, c.Message = checkOK, "AppArmor does not restrict unprivileged user namespaces"
		return c, true
	}
	if root {
		c.Status, c.Message = checkOK, "restricted, but the daemon runs as root"
		return c, true
	}
	hint := "Install the Sandpit AppArmor profile for sandpit-vmm (packaging/apparmor), or run: sudo sysctl -w kernel.apparmor_restrict_unprivileged_userns=0"
	if prof, err := a.probes.readFile("/sys/kernel/security/apparmor/profiles"); err == nil {
		if strings.Contains(string(prof), "sandpit") {
			c.Status, c.Message = checkOK, "restricted, and the Sandpit AppArmor profile is loaded"
			return c, true
		}
		c.Status, c.Message, c.Hint = checkFail, "kernel.apparmor_restrict_unprivileged_userns is 1 and no Sandpit profile is loaded", hint
		return c, true
	}
	c.Status, c.Message, c.Hint = checkWarn, "kernel.apparmor_restrict_unprivileged_userns is 1; doctor cannot see if the Sandpit profile is loaded", hint
	return c, true
}

// checkKVM checks the KVM device that the libkrun backend needs. The
// gVisor backend does not need it, so the check is only information. The
// backend rows of the daemon tell if the libkrun backend works.
func (a *app) checkKVM() check {
	c := check{Name: "/dev/kvm", Status: checkInfo}
	if _, err := a.probes.stat("/dev/kvm"); err != nil {
		c.Message = "not present. The gVisor backend does not need it; the libkrun backend needs it."
		c.Hint = "To use the libkrun backend, turn on hardware virtualisation (in a VM: nested virtualisation), and load the kvm module (kvm_intel or kvm_amd)."
		return c
	}
	if err := a.probes.openRW("/dev/kvm"); err != nil {
		c.Message = "present, but this user cannot open it. The libkrun backend needs it."
		c.Hint = "Add the user to the kvm group: sudo usermod -aG kvm " + a.probes.username()
		return c
	}
	c.Message = "present and usable. The libkrun backend uses it."
	return c
}

// isMicroVM tells if b is a microVM backend. A daemon of an earlier
// version gives no kind; then the name decides.
func isMicroVM(b api.BackendInfo) bool {
	if b.Kind != nil {
		return *b.Kind == api.BackendInfoKindMicrovm
	}
	return b.Name == "libkrun" || b.Name == "vz" || b.Name == backendOpenVMM
}

// limitedHint returns the explanations of the limited features of a
// backend that the daemon gives in the details, or "".
func limitedHint(b api.BackendInfo) string {
	if b.Details == nil {
		return ""
	}
	details := *b.Details
	var out []string
	for _, f := range []struct{ feature, key, prefix string }{
		{"file-ownership", "file_ownership", "File ownership: "},
		{"helper-jail", "landlock", "Landlock: "},
		{"helper-jail", "appcontainer", "AppContainer: "},
	} {
		if v := details[f.key]; v != "" && slices.Contains(strs(b.Limited), f.feature) {
			out = append(out, f.prefix+clean(v)+".")
		}
	}
	return strings.Join(out, " ")
}

// checkDefaultBackend returns a failed check when the default backend is
// not a backend of the daemon, for example the setting vz on Linux. Each
// create with no backend then fails. It returns false when the daemon has
// the default backend: its backend line tells if it works.
func checkDefaultBackend(info *api.SystemInfo) (check, bool) {
	def := info.DefaultBackend
	if def == "" || slices.ContainsFunc(info.Backends, func(b api.BackendInfo) bool { return b.Name == def }) {
		return check{}, false
	}
	return check{Name: "default backend", Status: checkFail, Message: "the daemon has no backend " + clean(def) + " on this host",
		Hint: "Run: sandpit settings set backend auto. Or give a backend of the daemon to run and create with --backend."}, true
}

// checkMicroVMFiles returns the check of the files of an available libkrun
// backend: the libkrun library and the guest kernel (libkrunfw) that the
// daemon found. It returns false when the daemon does not tell.
func checkMicroVMFiles(b api.BackendInfo) (check, bool) {
	if b.Details == nil || b.Name != "libkrun" {
		return check{}, false
	}
	details := *b.Details
	lib, fw := details["libkrun"], details["libkrunfw"]
	if lib == "" || fw == "" {
		return check{}, false
	}
	return check{Name: "libkrun", Status: checkOK, Message: clean(lib) + "; guest kernel " + clean(fw)}, true
}

// backendOpenVMM is the name of the backend of the daemon on Windows.
const backendOpenVMM = "openvmm"

// The results of checkHypervisor.
var (
	// errWHPMissing tells that WinHvPlatform.dll does not load, because
	// the Windows feature "Windows Hypervisor Platform" is off.
	errWHPMissing = errors.New("the Windows Hypervisor Platform is not installed")
	// errHypervisorOff tells that the Windows Hypervisor Platform is
	// installed, but the hypervisor does not run.
	errHypervisorOff = errors.New("the hypervisor does not run")
)

// checkWHP checks the Windows Hypervisor Platform, which the openvmm
// backend needs. The daemon has no other backend on Windows, so a host
// with no hypervisor fails the check. The "backend openvmm" line of the
// daemon tells if a test VM boots.
func (a *app) checkWHP() check {
	c := check{Name: "whp"}
	f := a.probes.whp
	if f == nil {
		f = checkHypervisor
	}
	err := f()
	switch {
	case err == nil:
		c.Status, c.Message = checkOK, "the Windows Hypervisor Platform runs"
	case errors.Is(err, errWHPMissing):
		c.Status, c.Message = checkFail, "the Windows Hypervisor Platform is not installed. The openvmm backend needs it."
		c.Hint = `Turn on the Windows feature "Windows Hypervisor Platform", or select the WHP feature of the Sandpit installer. Then restart Windows. ` +
			"In PowerShell as an administrator, the command is: Enable-WindowsOptionalFeature -Online -FeatureName HypervisorPlatform -All"
	case errors.Is(err, errHypervisorOff):
		c.Status, c.Message = checkFail, "the Windows Hypervisor Platform is installed, but the hypervisor does not run"
		c.Hint = "Turn on the virtualisation support of the processor (Intel VT-x or AMD-V) in the firmware settings. Then restart Windows. " +
			"In a virtual machine, turn on nested virtualisation."
	default:
		c.Status, c.Message = checkFail, "cannot check the Windows Hypervisor Platform: "+clean(err.Error())
		c.Hint = `Make sure that the Windows feature "Windows Hypervisor Platform" is on. Then restart Windows.`
	}
	return c
}

// checkOpenVMM returns the lines of the files and the jail of the openvmm
// backend, from the details of its check in the daemon. The daemon gives
// a detail only for a file that it found and that is correct. Thus the
// lines also show for a backend that does not work. They tell which files
// the daemon uses. The reason of the backend line tells the problems.
func checkOpenVMM(b api.BackendInfo) []check {
	if b.Details == nil || b.Name != backendOpenVMM {
		return nil
	}
	details := *b.Details
	var out []check
	if exe := details["openvmm"]; exe != "" {
		msg := clean(exe)
		if v := details["openvmm_version"]; v != "" {
			msg += " (" + clean(truncate(v, 80)) + ")"
		}
		out = append(out, check{Name: "openvmm", Status: checkOK, Message: msg})
	}
	if k := details["kernel"]; k != "" {
		out = append(out, check{Name: "guest kernel", Status: checkOK, Message: clean(k)})
	}
	if ac, ok := details["appcontainer"]; ok {
		jail := check{Name: "jail", Status: checkOK,
			Message: "a restricted token and a job object restrict the helper of each sandbox, and an AppContainer with no capabilities too"}
		if ac != "on" {
			jail.Status = checkInfo
			jail.Message = "a restricted token and a job object restrict the helper of each sandbox. The AppContainer is off, so the helper has the file access of this user."
			jail.Hint = "When the openvmm backend works with it, run: sandpit settings set microvm.windows_appcontainer true. The change applies at the next start of a sandbox."
		}
		out = append(out, jail)
	}
	return out
}

// checkPipe returns the line of the named pipe of the daemon on Windows.
// Before the first request, the client checked that the process on the
// pipe runs as this user. The access list of the pipe lets only this user
// and LocalSystem connect.
func checkPipe(socket string, info *api.SystemInfo) check {
	c := check{Name: "pipe", Status: checkOK, Message: clean(socket)}
	if info.UserSid != nil && *info.UserSid != "" {
		c.Message += "; the daemon runs as this user (SID " + clean(*info.UserSid) + ")"
	}
	return c
}

// sameFileContent tells if the files a and b have the same bytes. It
// compares the sizes, then the SHA-256 sums.
func sameFileContent(a, b string) (bool, error) {
	sum := func(p string) ([sha256.Size]byte, error) {
		var s [sha256.Size]byte
		f, err := os.Open(p)
		if err != nil {
			return s, err
		}
		defer f.Close()
		h := sha256.New()
		if _, err := io.Copy(h, f); err != nil {
			return s, err
		}
		copy(s[:], h.Sum(nil))
		return s, nil
	}
	fa, err := os.Stat(a)
	if err != nil {
		return false, err
	}
	fb, err := os.Stat(b)
	if err != nil {
		return false, err
	}
	if fa.Size() != fb.Size() {
		return false, nil
	}
	sa, err := sum(a)
	if err != nil {
		return false, err
	}
	sb, err := sum(b)
	if err != nil {
		return false, err
	}
	return sa == sb, nil
}

// checkGit checks that git is on the host. Only clone mode needs it, so a
// missing git gives a warning.
func (a *app) checkGit() check {
	c := check{Name: "git"}
	path, err := a.probes.lookPath("git")
	if err != nil {
		c.Status, c.Message = checkWarn, "git is not in PATH. Clone mode needs it on the host."
		switch a.probes.goos {
		case "windows":
			c.Hint = "Install Git for Windows, for example: winget install --id Git.Git -e"
		case "darwin":
			c.Hint = "Install the command line tools of macOS. Run: xcode-select --install"
		default:
			c.Hint = "Install Git. " + a.packageHint(gitPackages)
		}
		return c
	}
	c.Status, c.Message = checkOK, path
	v, err := a.probes.run(path, "--version")
	if err != nil && a.probes.goos == "darwin" {
		// /usr/bin/git of macOS is there on each Mac, but it works only with
		// the command line tools.
		c.Status, c.Message = checkWarn, path+" does not work. Clone mode needs Git on the host."
		if l := firstLine(strings.TrimSpace(v)); l != "" {
			// Git can also fail for another reason, for example because the
			// user did not accept the licence of Xcode.
			c.Message += " Git says: " + clean(truncate(l, 200))
		}
		c.Hint = "Install the command line tools of macOS. Run: xcode-select --install"
		return c
	}
	if l := firstLine(strings.TrimSpace(v)); err == nil && l != "" {
		c.Message += " (" + clean(truncate(l, 80)) + ")"
	}
	return c
}

// checkGitHelper checks that git finds the Git remote helper
// git-remote-sandpit, and that it is this sandpit. git fetch from a sandbox
// in clone mode runs it.
func (a *app) checkGitHelper() check {
	if a.probes.goos == "windows" {
		return a.checkGitHelperCopy()
	}
	c := check{Name: "git helper"}
	exe, exeErr := a.probes.executable()
	link := "ln -s $(command -v sandpit) /usr/local/bin/" + GitRemoteHelper
	if exeErr == nil && exe != "" {
		link = "ln -s " + exe + " " + filepath.Join(filepath.Dir(exe), GitRemoteHelper)
	}
	path, err := a.probes.lookPath(GitRemoteHelper)
	if err != nil {
		c.Status = checkWarn
		c.Message = GitRemoteHelper + " is not in PATH, so git fetch from a sandbox in clone mode does not work"
		c.Hint = "Install Sandpit from a release package or with make install, or add the link: " + link
		return c
	}
	c.Status, c.Message = checkOK, path
	if exeErr != nil || exe == "" {
		return c
	}
	real := func(p string) string {
		if a.probes.evalSymlinks == nil {
			return p
		}
		if r, err := a.probes.evalSymlinks(p); err == nil {
			return r
		}
		return p
	}
	if rh, rx := real(path), real(exe); rh != rx {
		c.Status = checkWarn
		c.Message = fmt.Sprintf("%s at %s is not this sandpit (%s); its version can be different", GitRemoteHelper, path, exe)
		c.Hint = "Make it a link to this sandpit: ln -sf " + exe + " " + path
		return c
	}
	c.Message = path + ", a link to " + exe
	return c
}

// checkGitHelperCopy is checkGitHelper on Windows. A program on Windows
// cannot see the name of a link to it, and only some users can make
// symbolic links. Thus git-remote-sandpit.exe is a copy of sandpit.exe.
// The check compares the bytes of the two files.
func (a *app) checkGitHelperCopy() check {
	c := check{Name: "git helper"}
	exe, exeErr := a.probes.executable()
	path, err := a.probes.lookPath(GitRemoteHelper)
	if err != nil {
		c.Status = checkWarn
		c.Message = GitRemoteHelper + ".exe is not in PATH, so git fetch from a sandbox in clone mode does not work"
		c.Hint = "Install Sandpit with the installer or with winget."
		if exeErr == nil && exe != "" {
			c.Hint += " Or copy sandpit.exe in PowerShell: Copy-Item '" + exe + "' '" + filepath.Join(filepath.Dir(exe), GitRemoteHelper+".exe") + "'"
		}
		return c
	}
	c.Status, c.Message = checkOK, path
	if exeErr != nil || exe == "" {
		return c
	}
	same := a.probes.sameContent
	if same == nil {
		same = sameFileContent
	}
	ok, err := same(path, exe)
	switch {
	case err != nil:
		c.Status = checkWarn
		c.Message = fmt.Sprintf("cannot compare %s with this sandpit (%s): %s", path, exe, clean(err.Error()))
	case !ok:
		c.Status = checkWarn
		c.Message = fmt.Sprintf("%s at %s is not a copy of this sandpit (%s); its version can be different", GitRemoteHelper, path, exe)
		c.Hint = "Copy this sandpit over it in PowerShell: Copy-Item -Force '" + exe + "' '" + path + "'"
	default:
		c.Message = path + ", a copy of " + exe
	}
	return c
}

// featureResourceLimits is the limited feature of a backend that does not
// apply the CPU, memory and process limits of a sandbox.
const featureResourceLimits = "resource-limits"

// checkLimits tells if a backend applies the CPU, memory and process limits
// of its sandboxes. It returns false when the backend does not tell.
func checkLimits(b api.BackendInfo) (check, bool) {
	var details map[string]string
	if b.Details != nil {
		details = *b.Details
	}
	if !slices.Contains(strs(b.Limited), featureResourceLimits) {
		v, ok := details["resource_limits"]
		if !ok {
			return check{}, false
		}
		return check{Name: "resource limits", Status: checkOK, Message: clean(v), backend: b.Name}, true
	}
	msg := "not enforced on the " + b.Name + " backend"
	if why := strings.TrimPrefix(details["resource_limits"], "not enforced: "); why != "" {
		msg += ": " + why
	}
	hint := "A sandbox can use all the CPUs and all the memory of the host. The disk limit still applies. "
	if details["mode"] == "rootless" {
		hint += "To apply the limits, run the daemon as the systemd user service on a host with cgroup v2. See \"A rootless sandbox has no resource limits\" in docs/troubleshooting.md."
	} else {
		hint += "To apply the limits, let runsc write to the cgroup file system (in a container, mount /sys/fs/cgroup read-write)."
	}
	return check{Name: "resource limits", Status: checkWarn, Message: msg, Hint: hint, backend: b.Name}, true
}

func (a *app) checkDaemon(ctx context.Context) []check {
	d := check{Name: "daemon"}
	cl, err := a.client()
	if err != nil {
		d.Status, d.Message = checkFail, err.Error()
		return []check{d, a.checkSSHAgent(ctx, nil)}
	}
	// The state comes from a health check, which a daemon that works
	// answers at once: a daemon that hangs is not a missing daemon.
	state, err := probeDaemon(ctx, cl, answerWait)
	var info *api.SystemInfo
	if err == nil {
		cctx, cancel := context.WithTimeout(ctx, answerWait)
		defer cancel()
		info, err = cl.SystemInfo(cctx)
	}
	if err != nil {
		var fe *client.ForeignDaemonError
		if errors.As(err, &fe) {
			// The client sent nothing: the process at the daemon address is
			// another user, or on Windows a process with less access.
			d.Status, d.Message = checkFail, clean(fe.Error())
			d.Hint = "Stop that process. Then start the daemon with: sandpit daemon start"
			return []check{d, a.checkSSHAgent(ctx, nil)}
		}
		var long *sandpitError
		if a.isLocal(cl) && errors.As(a.checkRuntimeDir(), &long) {
			d.Status, d.Message, d.Hint = checkFail, clean(long.msg), long.hint
			return []check{d, a.checkSSHAgent(ctx, nil)}
		}
		switch state {
		case daemonMissing:
			d.Status, d.Message, d.Hint = checkWarn, "does not run: no process listens at "+cl.Socket(), "Start the daemon with: sandpit daemon start"
			if a.newComputer() {
				d.Hint += ". " + setupHint
			}
		case daemonHangs:
			d.Status, d.Message, d.Hint = checkFail, "runs, but it did not answer within "+answerWait.String()+" at "+cl.Socket(), "Restart it with: sandpit daemon restart. The sandboxes keep running."
			if pid := a.daemonPID(); pid > 0 {
				d.Message = fmt.Sprintf("runs with PID %d, but it did not answer within %s at %s", pid, answerWait, cl.Socket())
			}
		default:
			_, msg, _ := classify(err)
			d.Status, d.Message, d.Hint = checkWarn, "not reachable at "+cl.Socket()+": "+msg, "Look at the log: sandpit daemon logs --tail 20"
		}
		return []check{d, a.checkSSHAgent(ctx, nil)}
	}
	a.sysInfo = info
	d.Status, d.Message = checkOK, fmt.Sprintf("version %s at %s", info.Version, cl.Socket())
	out := []check{d}
	if a.isLocal(cl) && info.Version != version.Version {
		out = append(out, check{Name: "version", Status: checkWarn, Hint: versionHint,
			Message: fmt.Sprintf("the CLI has version %s and the daemon has version %s", version.Version, info.Version)})
	}
	if a.isLocal(cl) && a.probes.uid() == 0 {
		out = append(out, check{Name: "daemon user", Status: checkWarn, Message: "the daemon runs as root", Hint: rootDaemonHint})
	}
	if a.probes.goos == "windows" {
		out = append(out, checkPipe(cl.Socket(), info))
	}
	for _, b := range info.Backends {
		bc := check{Name: "backend " + b.Name, backend: b.Name, down: !b.Available}
		switch {
		case b.Available:
			bc.Status, bc.Message = checkOK, "available"
			if l := strs(b.Limited); len(l) > 0 {
				bc.Status, bc.Message = checkWarn, "available; these features work only partly: "+strings.Join(l, ", ")
				bc.Hint = limitedHint(b)
			}
		case b.Name == info.DefaultBackend:
			bc.Status, bc.Message = checkFail, "not available: "+str(b.Reason)
			switch {
			case b.Name == backendOpenVMM:
				bc.Hint = "Correct the problems. The daemon has no other backend on Windows."
			case isMicroVM(b):
				bc.Hint = "Correct the problems, or use another backend: sandpit settings set backend auto"
			}
		default:
			bc.Status, bc.Message = checkInfo, "not available: "+str(b.Reason)
			if isMicroVM(b) {
				bc.Hint = "The backend auto selects this microVM backend when it works."
			}
		}
		out = append(out, bc)
		out = append(out, checkOpenVMM(b)...)
		if b.Available {
			if fc, ok := checkMicroVMFiles(b); ok {
				out = append(out, fc)
			}
			if lc, ok := checkLimits(b); ok {
				out = append(out, lc)
			}
		}
	}
	if c, ok := checkDefaultBackend(info); ok {
		out = append(out, c)
	}
	sc := check{Name: "secret store"}
	switch info.SecretStore {
	case "keychain":
		sc.Status, sc.Message = checkOK, "the OS keychain"
		if a.probes.goos == "windows" {
			sc.Message = "the Windows Credential Manager"
		}
	case "file+systemd-creds":
		sc.Status, sc.Message = checkOK, "a file encrypted with systemd-creds"
	case "file+dpapi":
		// The daemon uses this file on Windows when the Credential Manager
		// does not work, for example in an OpenSSH session with key
		// authentication.
		sc.Status, sc.Message = checkOK, "a file encrypted with the Windows data protection API (DPAPI) for this user"
	case "file":
		sc.Status, sc.Message = checkWarn, "a mode-0600 file that is not encrypted"
		// A daemon with no root needs the per-user key of systemd-creds
		// (--user, systemd 256 and later). The host key of older versions
		// needs root.
		sc.Hint = "Run a Secret Service (for example gnome-keyring) to use the keychain, or install systemd 256 or later for systemd-creds --user."
		switch a.probes.goos {
		case "darwin":
			sc.Hint = "The daemon cannot use the login keychain. Unlock the login keychain, then restart the daemon."
		case "windows":
			sc.Message = "a file that is not encrypted"
			sc.Hint = "The daemon cannot use the Credential Manager or DPAPI in this logon session, for example an OpenSSH session with key authentication. " +
				"Sign in to Windows with a password, then restart the daemon. The daemon then encrypts the file with DPAPI."
		}
	default:
		sc.Status, sc.Message = checkInfo, info.SecretStore
	}
	out = append(out, a.checkDaemonSettings(cl, info)...)
	out = append(out, checkHTTPListener(ctx, cl, info)...)
	out = append(out, a.checkProxy(ctx, cl)...)
	out = append(out, checkOrgPolicy(info)...)
	// An older daemon does not tell about the SSH agent. Then doctor
	// probes the agent itself.
	out = append(out, sc)
	out = append(out, secretChecks(ctx, cl)...)
	out = append(out, checkMirror(info.Mirror), a.checkSSHAgent(ctx, info.SshAgent))
	if n := info.Notifications; n != nil {
		out = append(out, checkNotifications(n))
	}
	out = append(out, checkNetworkLog(info)...)
	return append(out, checkRepairs(ctx, cl)...)
}

// checkHTTPListener checks the HTTP listener of the daemon. The daemon
// starts also when the listener does not start, for example because another
// program has the port. When the listener is off in the settings, there is no
// line. When the setting changed after the start of the daemon,
// checkDaemonSettings has the line.
func checkHTTPListener(ctx context.Context, cl *client.Client, info *api.SystemInfo) []check {
	ra, err := cl.RemoteAccess(ctx)
	if err != nil || ra.Http == nil {
		return nil // An older daemon has no HTTP listener.
	}
	c := check{Name: "HTTP listener"}
	if ra.Http.Enabled {
		c.Status, c.Message = checkOK, "on at "+clean(str(ra.Http.Listen))
		return []check{c}
	}
	if slices.ContainsFunc(strs(info.SettingsRestartKeys), func(k string) bool { return strings.HasPrefix(k, "remote.http") }) {
		return nil
	}
	list, err := cl.Settings(ctx)
	if err != nil {
		return nil
	}
	set, err := settings.Find(list.Settings, "remote.http.listen")
	if err != nil || set.Text == "" {
		return nil
	}
	c.Status, c.Message = checkWarn, "it does not run, and remote.http.listen is "+clean(set.Text)
	c.Hint = "Another program can have the port. Look at the log: sandpit daemon logs. Then stop that program or change the setting, and restart the daemon: " + restartCommand
	return []check{c}
}

// maxSecretChecks limits the lines of doctor for the secrets.
const maxSecretChecks = 10

// secretChecks returns a check for each secret that does not work: a server
// refused it, its credential helper failed, or its login needs a new
// sign-in. The daemon knows only what happened since its start. Doctor sends
// no request to a service and runs no helper.
func secretChecks(ctx context.Context, cl *client.Client) []check {
	list, err := cl.ListSecrets(ctx)
	if err != nil || len(list) == 0 {
		return nil
	}
	var out []check
	bad := 0
	for i := range list {
		msg, hint := secretProblem(&list[i])
		if msg == "" {
			continue
		}
		if bad++; bad <= maxSecretChecks {
			out = append(out, check{ID: "secrets", Name: "secret " + oneLine(list[i].Name), Status: checkWarn,
				Message: "for " + oneLine(scopeName(list[i].Scope)) + ": " + oneLine(msg), Hint: oneLine(hint)})
		}
	}
	switch {
	case bad == 0:
		return []check{{Name: "secrets", Status: checkOK, Message: plural(len(list), "secret") + ", and the daemon knows of no problem with them"}}
	case bad > maxSecretChecks:
		out = append(out, check{Name: "secrets", Status: checkWarn, Message: fmt.Sprintf("%d more secrets do not work", bad-maxSecretChecks), Hint: "Run: sandpit secret ls"})
	}
	return out
}

// remoteCertWarn is the time before the end of a certificate from which
// doctor warns.
const remoteCertWarn = 14 * 24 * time.Hour

// maxBundleFile limits the client bundle file that doctor reads.
const maxBundleFile = 1 << 20

// checkRemote is doctor for a daemon on a remote host. The host checks are
// for the computer of the daemon, so doctor runs only the checks of the
// API: the connection, the versions, the transport, the scope of the
// credentials and, for a tcp:// host, the end dates of the certificates.
func (a *app) checkRemote(ctx context.Context, now time.Time) []check {
	out := []check{{Name: "host", Status: checkInfo,
		Message: "The daemon is on a remote host, so doctor checks only the connection to it.",
		Hint:    "Run sandpit doctor on the server for the host checks."}}
	d := check{Name: "daemon"}
	cl, err := a.client()
	if err != nil {
		_, msg, hint := classify(err)
		d.Status, d.Message, d.Hint = checkFail, msg, hint
		return append(out, d)
	}
	cctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	info, err := cl.SystemInfo(cctx)
	if err != nil {
		_, msg, hint := classify(err)
		d.Status, d.Message, d.Hint = checkFail, "not reachable at "+daemonAddress(cl)+": "+msg, hint
		return append(out, d)
	}
	a.sysInfo = info
	d.Status, d.Message = checkOK, fmt.Sprintf("version %s at %s", info.Version, daemonAddress(cl))
	out = append(out, d)

	vc := check{Name: "version", Status: checkOK, Message: "the CLI and the daemon have version " + version.Version}
	if info.Version != version.Version {
		vc.Status = checkWarn
		vc.Message = fmt.Sprintf("the CLI has version %s and the daemon has version %s", version.Version, info.Version)
		vc.Hint = "Install the same Sandpit version on this computer and on the server."
	}
	out = append(out, vc)

	if ca := info.Client; ca != nil {
		tc := check{Name: "transport", Status: checkOK}
		switch ca.Transport {
		case api.ClientAccessTransportSSH:
			tc.Message = "SSH to the remote socket of the daemon"
		case api.ClientAccessTransportTLS:
			tc.Message = "TLS with a client certificate"
			if sub := str(ca.CertificateSubject); sub != "" {
				tc.Message += " (" + sub + ")"
			}
		case api.ClientAccessTransportHTTP:
			tc.Message = "HTTP to the HTTP listener of the daemon"
			if strings.HasPrefix(cl.Host(), "https://") {
				tc.Message = "HTTPS to the server in front of the HTTP listener of the daemon"
			}
		default:
			tc.Message = string(ca.Transport)
		}
		out = append(out, tc)
		sc := check{Name: "scope", Status: checkOK, Message: fmt.Sprintf("the %s scope", ca.Scope)}
		if name := str(ca.TokenName); name != "" {
			sc.Message += " (token " + name + ")"
		}
		if ca.Scope != api.TokenScopeAdmin {
			sc.Status = checkInfo
			sc.Hint = "The commands that change the policy, the secrets or the settings, and sandpit move, need the admin scope."
		} else if strings.HasPrefix(cl.Host(), "https://") {
			sc.Status = checkInfo
			sc.Hint = "The server in front of the daemon can read and use this token. If you do not need the admin scope, use a run token."
		}
		out = append(out, sc)
	}
	out = append(out, secretChecks(cctx, cl)...)
	if strings.HasPrefix(cl.Host(), "tcp://") {
		out = append(out, a.checkRemoteCerts(cctx, cl, now)...)
	}
	out = append(out, a.checkDaemonSettings(cl, info)...)
	return append(out, checkOrgPolicy(info)...)
}

// checkRemoteCerts checks the end dates of the client certificate of a
// tcp:// host and of the server certificate of the daemon. The bundle has
// the private key and the token: doctor reads only the certificate, and
// no check has a part of the bundle.
func (a *app) checkRemoteCerts(ctx context.Context, cl *client.Client, now time.Time) []check {
	var out []check
	cc := check{Name: "client certificate"}
	data, err := a.clientBundle()
	if err == nil && len(data) > 0 {
		var b *api.TLSClientBundle
		if b, err = client.ParseTLSBundle(data); err == nil {
			var cfg *tls.Config
			if cfg, err = client.TLSBundleConfig(b); err == nil {
				if len(cfg.Certificates) == 0 || len(cfg.Certificates[0].Certificate) == 0 {
					err = errors.New("the bundle has no client certificate")
				} else {
					var leaf *x509.Certificate
					if leaf, err = x509.ParseCertificate(cfg.Certificates[0].Certificate[0]); err == nil {
						cc = certCheck(cc.Name, leaf.NotAfter, now,
							"Make a new client bundle on the server with: sandpit system tls client create NAME. Then add the host again with the new bundle.")
					}
				}
			}
		}
		wipe(data)
	}
	switch {
	case err != nil:
		cc.Status, cc.Message = checkWarn, "cannot read the client certificate: "+oneLine(err.Error())
		out = append(out, cc)
	case cc.Status != "":
		out = append(out, cc)
	}
	if ra, err := cl.RemoteAccess(ctx); err == nil && ra.Tls.ServerNotAfter != nil {
		out = append(out, certCheck("server certificate", *ra.Tls.ServerNotAfter, now,
			"The daemon makes a new server certificate at its start when the certificate has less than 30 days. Restart the daemon on the server."))
	}
	return out
}

// clientBundle returns the client bundle of the tcp:// host of the CLI:
// the file of SANDPIT_TLS_BUNDLE, else the saved bundle of the host. It
// returns nil when the CLI has no bundle. The caller wipes the data.
func (a *app) clientBundle() ([]byte, error) {
	if p := a.d.Getenv(client.EnvTLSBundle); p != "" {
		return readSmallFile(p, maxBundleFile)
	}
	if a.tgt.name == "" {
		return nil, nil
	}
	hs, err := a.hostStore()
	if err != nil {
		return nil, err
	}
	h, err := hs.Get(a.tgt.name)
	if err != nil {
		return nil, err
	}
	c, err := hs.Credentials(h)
	if err != nil {
		return nil, err
	}
	return c.Bundle, nil
}

// certCheck checks the end date notAfter of a certificate: fail after the
// end, warn in the last 14 days.
func certCheck(name string, notAfter, now time.Time, hint string) check {
	c := check{Name: name, Status: checkOK, Message: "valid until " + notAfter.UTC().Format(time.RFC3339)}
	switch left := notAfter.Sub(now); {
	case left <= 0:
		c.Status, c.Message, c.Hint = checkFail, "expired at "+notAfter.UTC().Format(time.RFC3339), hint
	case left < remoteCertWarn:
		when := plural(int(left.Hours()/24), "day")
		if left < 24*time.Hour {
			when = "less than 1 day"
		}
		c.Status, c.Hint = checkWarn, hint
		c.Message = fmt.Sprintf("expires at %s, in %s", notAfter.UTC().Format(time.RFC3339), when)
	}
	return c
}

// checkNotifications tells how the user hears of an agent that waits. An
// older daemon has no notifications.
func checkNotifications(n *api.NotificationInfo) check {
	c := check{Name: "notifications", Status: checkOK}
	switch {
	case len(n.Events) == 0:
		c.Status, c.Message = checkInfo, "off"
		c.Hint = "The list notifications.events is empty. To get the default events, run: sandpit settings unset notifications.events"
	case n.ShownBy == api.NotificationInfoShownByApp:
		c.Message = "the desktop app shows them"
	case n.ShownBy == api.NotificationInfoShownByDesktop:
		c.Message = "the daemon shows them on this desktop"
	default:
		c.Status, c.Message = checkInfo, "only an attached terminal shows them"
		c.Hint = str(n.Reason)
	}
	return c
}

// checkMirror checks the registry mirror of the daemon. m is nil when the
// daemon has no mirror: its cache did not open, or the daemon is older.
// A mirror that is off gives an info line, because sandboxes then pull
// images from the registries themselves.
func checkMirror(m *api.MirrorInfo) check {
	c := check{Name: "mirror"}
	switch {
	case m == nil:
		c.Status, c.Message = checkWarn, "not available"
		c.Hint = "Sandboxes pull images from the registries themselves. Look for the cause in the daemon log (sandpit daemon logs), then restart the daemon."
	case !m.Enabled:
		c.Status, c.Message = checkInfo, "off; "+mirrorCache(m)
		c.Hint = "Turn it on: sandpit settings set mirror.enabled true. A sandbox then pulls images through the mirror after its next start."
	case m.MaxBytes <= 0:
		c.Status, c.Message = checkInfo, "on at "+m.Url+"; no cache"
		c.Hint = "The mirror gets each image from the registry again. To keep a cache, run: sandpit settings set mirror.max_size 20GiB"
	default:
		c.Status, c.Message = checkOK, "on at "+m.Url+"; "+mirrorCache(m)
	}
	if m != nil {
		if m.HostCredentials {
			c.Message += "; uses the registry credentials of the host"
		} else {
			c.Message += "; uses no registry credentials"
		}
	}
	return c
}

// mirrorCache describes the cache of the registry mirror.
func mirrorCache(m *api.MirrorInfo) string {
	if m.MaxBytes <= 0 {
		return "no cache"
	}
	return fmt.Sprintf("cache %s of %s", humanSize(m.Bytes), humanSize(m.MaxBytes))
}
