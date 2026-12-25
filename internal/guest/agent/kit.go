//go:build linux

package agent

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"golang.org/x/sys/unix"

	"github.com/itbm-labs/sandpit/internal/guestproto"
)

// The kit runtime of the guest (see guestproto/kit.go).
//
// The daemon puts the guest part of the kit plan in Config.Kit. The guest
// agent serves two operations for it:
//
//   - guestproto.OpKitInstall runs the install hooks, one at a time, and
//     stops at the first hook that fails. A second call in the same boot
//     runs nothing.
//   - guestproto.OpKitStart writes the kit files, runs the kit steps of the
//     other files of the guest agent (registerKitStep), applies the
//     confinement (applyConfine), and runs the startup hooks. A background
//     hook starts and keeps running. A second call in the same boot runs
//     nothing.
//
// The workload is the agent session (guestproto.AgentExecID). The daemon
// starts it after OpKitStart. Before OpKitStart succeeds, the guest agent
// refuses to start it, so that the workload never runs before the install
// hooks, the files and the startup hooks. The agent session runs
// Config.Kit.Launch with the Interactive tail, and Config.AgentCommand only
// when the kits have no launch command.
//
// With sbx@1 (KitConfig.ImageUser), the user of the image config runs the
// workload (kitusers.go), and bash starts it, so that bash reads the file
// of BASH_ENV. The runtime variables (KitConfig.RuntimeEnv) go into the
// environment of the workload and of each exec, after all other layers.
//
// The hooks (kitexec.go) run in the guest only. A hook gets only the
// baseline variables and its own variables, never the environment of the
// host or of sandpit-init.
//
// The kit files belong to the user of the workload. The guest agent
// writes them as root with no symbolic link in the path: each folder of
// the path must belong to that user or to root. A new folder gets mode
// 0700, and a file with no mode gets mode 0600. A file with Overwrite
// false stays when it exists.
//
// No log line of the kit runtime holds a command, an environment value, a
// file path, a file content or a hook output.

func init() { registerFeature(guestproto.FeatureKit) }

// Time limits of the kit steps when the request gives none.
const (
	kitInstallStepTimeout = 30 * time.Minute
	kitStartStepTimeout   = 10 * time.Minute
)

// kitStep is a part of OpKitStart that another file of the guest agent
// adds, for example the agent context files of a kit. It runs after the
// kit files and before the startup hooks. An error stops OpKitStart. The
// error text must not hold a file content or a private value.
type kitStep func(a *agent, kc *guestproto.KitConfig) error

var (
	// applyConfine applies the confinement of the workload
	// (KitConfig.Confine) before the startup hooks. The file of the
	// confinement sets it from an init function, and also registers
	// guestproto.FeatureKitConfine. When it is nil, the guest agent does
	// not apply a confinement, and the daemon does not ask for one.
	applyConfine func(*guestproto.KitConfine) error

	kitStepsMu sync.Mutex
	kitSteps   = map[string]kitStep{}

	// registerKitStep adds a kit step with a name. Call it from an init
	// function. The steps run in the order of their names.
	registerKitStep = func(name string, step kitStep) {
		if name == "" || step == nil {
			panic("agent: registerKitStep with an empty name or step")
		}
		kitStepsMu.Lock()
		defer kitStepsMu.Unlock()
		if _, ok := kitSteps[name]; ok {
			panic("agent: registerKitStep: the step " + name + " is registered twice")
		}
		kitSteps[name] = step
	}
)

// kitRuntime is the kit state of the guest agent for one boot.
type kitRuntime struct {
	// mu makes the kit operations run one at a time.
	mu sync.Mutex
	// installed tells that the install hooks ran in this boot.
	installed bool
	// started tells that OpKitStart succeeded in this boot.
	started atomic.Bool
	// agentName is the agent user of the config before the image user
	// took its place (sbx@1).
	agentName string
	// imageUser is the image user of sbx@1, or nil.
	imageUser *userInfo
	// userErr is the error of the image user of sbx@1.
	userErr error
}

// kitConfig returns the valid kit config of the sandbox.
func (a *agent) kitConfig() (*guestproto.KitConfig, error) {
	kc := a.cfg.Kit
	if kc == nil {
		return nil, errors.New("the sandbox has no kits")
	}
	if err := kc.Validate(); err != nil {
		// The error of Validate can quote a file path, and a path can
		// hold a kit argument value. Keep it out of the log and of the
		// answer. The daemon checks the same config before it sends it.
		return nil, errors.New("the kit configuration is not valid")
	}
	return kc, nil
}

// kitDeadline returns the end of a kit step: the time limit of the
// request, else def.
func kitDeadline(req guestproto.Request, def time.Duration) time.Time {
	d := def
	if req.TimeoutMS > 0 {
		d = time.Duration(req.TimeoutMS) * time.Millisecond
	}
	return time.Now().Add(d)
}

// kitInstall handles guestproto.OpKitInstall.
func (a *agent) kitInstall(req guestproto.Request, st net.Conn) {
	_ = guestproto.WriteJSON(st, a.runKitInstall(req))
}

// runKitInstall runs the install hooks and returns the answer.
func (a *agent) runKitInstall(req guestproto.Request) guestproto.Response {
	kc, err := a.kitConfig()
	if err != nil {
		a.log.printf("kit install: %v", err)
		return errResp("%v", err)
	}
	// The trust store hooks of Debian use dpkg, and so do most install
	// hooks. dpkg refuses a second process, so the hooks go first.
	a.waitTrust(trustToolTimeout)
	a.kit.mu.Lock()
	defer a.kit.mu.Unlock()
	// The SSH agent of an install grant of ssh-agent@1 ends with the
	// install hooks (sshagent.go).
	defer a.endKitSSHInstall(kc)
	if a.kit.installed {
		a.log.printf("kit install: the install hooks ran already in this boot")
		return guestproto.Response{OK: true}
	}
	if err := a.checkKitPlatform(kc); err != nil {
		a.log.printf("kit install: %v", err)
		return errResp("%v", err)
	}
	if err := a.applyKitGitIdentity(kc); err != nil {
		return errResp("%v", err)
	}
	// The install hooks of open-url@1 need the xdg-open helper (openurl.go).
	if err := a.checkKitOpenURL(kc); err != nil {
		a.log.printf("kit install: %v", err)
		return errResp("%v", err)
	}
	// The install hooks of clipboard@1 need the clipboard helpers
	// (clipboard.go).
	if err := a.checkKitClipboard(kc); err != nil {
		a.log.printf("kit install: %v", err)
		return errResp("%v", err)
	}
	// The install hooks of docker-auth@1 need the Docker configuration
	// (dockerauth.go).
	if err := a.applyKitDockerAuth(kc); err != nil {
		a.log.printf("kit install: %v", err)
		return errResp("%v", err)
	}
	deadline := kitDeadline(req, kitInstallStepTimeout)
	var results []guestproto.KitHookResult
	for i, h := range kc.Install {
		r := a.runKitHook("install", i, h, kitInstallHookTimeout, deadline)
		results = append(results, r)
		if r.Exit != 0 {
			return guestproto.Response{
				Error: fmt.Sprintf("install hook %d ended with the exit code %d", i+1, r.Exit),
				Kit:   fitKitResults(results),
			}
		}
	}
	a.kit.installed = true
	return guestproto.Response{OK: true, Kit: fitKitResults(results)}
}

// kitStart handles guestproto.OpKitStart.
func (a *agent) kitStart(req guestproto.Request, st net.Conn) {
	_ = guestproto.WriteJSON(st, a.runKitStart(req))
}

// runKitStart writes the kit files, runs the kit steps and the startup
// hooks, and returns the answer. The answer has a result for each startup
// hook that is not a background hook and that ran.
func (a *agent) runKitStart(req guestproto.Request) guestproto.Response {
	kc, err := a.kitConfig()
	if err != nil {
		a.log.printf("kit start: %v", err)
		return errResp("%v", err)
	}
	a.kit.mu.Lock()
	defer a.kit.mu.Unlock()
	if a.kit.started.Load() {
		a.log.printf("kit start: the kits started already in this boot")
		return guestproto.Response{OK: true}
	}
	if err := a.checkKitPlatform(kc); err != nil {
		a.log.printf("kit start: %v", err)
		return errResp("%v", err)
	}
	if err := a.applyKitGitIdentity(kc); err != nil {
		return errResp("%v", err)
	}
	if err := a.writeKitFiles(kc.Files); err != nil {
		return errResp("write the kit files: %v", err)
	}
	if err := a.runKitSteps(kc); err != nil {
		return errResp("%v", err)
	}
	if applyConfine != nil && !kitConfineZero(kc.Confine) {
		if err := applyConfine(&kc.Confine); err != nil {
			a.log.printf("kit start: apply the confinement: %v", err)
			return errResp("apply the confinement of the workload: %v", err)
		}
	}
	deadline := kitDeadline(req, kitStartStepTimeout)
	var results []guestproto.KitHookResult
	for i, h := range kc.Startup {
		if h.Background {
			if err := a.startBackgroundHook(i, h); err != nil {
				a.log.printf("kit startup hook %d: cannot start: %v", i+1, err)
				return guestproto.Response{
					Error: fmt.Sprintf("startup hook %d could not start in the background", i+1),
					Kit:   fitKitResults(results),
				}
			}
			continue
		}
		r := a.runKitHook("startup", i, h, kitStartupHookTimeout, deadline)
		results = append(results, r)
		if r.Exit != 0 {
			return guestproto.Response{
				Error: fmt.Sprintf("startup hook %d ended with the exit code %d", i+1, r.Exit),
				Kit:   fitKitResults(results),
			}
		}
	}
	a.kit.started.Store(true)
	a.log.printf("kit start: done; the workload can start")
	return guestproto.Response{OK: true, Kit: fitKitResults(results)}
}

// runKitSteps runs the registered kit steps in the order of their names.
func (a *agent) runKitSteps(kc *guestproto.KitConfig) error {
	kitStepsMu.Lock()
	names := make([]string, 0, len(kitSteps))
	steps := make(map[string]kitStep, len(kitSteps))
	for name, s := range kitSteps {
		names = append(names, name)
		steps[name] = s
	}
	kitStepsMu.Unlock()
	slices.Sort(names)
	for _, name := range names {
		if err := steps[name](a, kc); err != nil {
			a.log.printf("kit start: the step %s failed: %v", name, err)
			return fmt.Errorf("the kit step %s failed: %w", name, err)
		}
	}
	return nil
}

// kitConfineZero tells that a confinement changes nothing.
func kitConfineZero(c guestproto.KitConfine) bool {
	return len(c.Caps) == 0 && len(c.Devices) == 0 &&
		(c.Seccomp == "" || c.Seccomp == guestproto.KitSeccompDefault) &&
		(c.PIDNS == "" || c.PIDNS == guestproto.KitPIDNSInitial)
}

// checkKitPlatform checks what sbx@1 needs before a hook or the workload
// runs: the image user, and a /bin/sh and a /bin/bash that the image user
// can run. Without sbx@1, it checks nothing.
func (a *agent) checkKitPlatform(kc *guestproto.KitConfig) error {
	if !kc.ImageUser {
		return nil
	}
	u, err := a.imageUser()
	if err != nil {
		return err
	}
	for _, sh := range []string{"/bin/sh", "/bin/bash"} {
		if err := executableBy(a.sys.path(sh), u); err != nil {
			return fmt.Errorf("sbx@1 needs %s, and the image user cannot run it: %w", sh, err)
		}
	}
	return nil
}

// executableBy checks that p, after its symbolic links, is a regular
// file that the user u can run.
func executableBy(p string, u userInfo) error {
	var st unix.Stat_t
	err := unix.Stat(p, &st)
	switch {
	case errors.Is(err, unix.ENOENT):
		return errors.New("it does not exist")
	case err != nil:
		return fmt.Errorf("examine it: %w", err)
	case st.Mode&unix.S_IFMT != unix.S_IFREG:
		return errors.New("it is not a regular file")
	}
	perm := st.Mode & 0o777
	switch {
	case u.UID == 0:
		if perm&0o111 != 0 {
			return nil
		}
	case int(st.Uid) == u.UID:
		if perm&0o100 != 0 {
			return nil
		}
	case int(st.Gid) == u.GID || slices.Contains(u.Groups, st.Gid):
		if perm&0o010 != 0 {
			return nil
		}
	default:
		if perm&0o001 != 0 {
			return nil
		}
	}
	return errors.New("it has no execute permission for the user")
}

// kitSessionReady tells if the agent session can start: in a kit sandbox
// only after OpKitStart succeeded in this boot.
func (a *agent) kitSessionReady() error {
	if a.cfg.Kit != nil && !a.kit.started.Load() {
		return errors.New("the kits of the sandbox did not start yet; the agent session starts after them")
	}
	return nil
}

// agentCommand returns the command of the agent session: the workload of
// the kits, else Config.AgentCommand.
func (a *agent) agentCommand() []string {
	if argv := kitLaunch(a.cfg.Kit); argv != nil {
		return argv
	}
	return a.cfg.AgentCommand
}

// writeKitFiles writes the kit files for the user of the workload. It
// stops at the first error. The error and the log give the number of the
// file, never its path or its content.
func (a *agent) writeKitFiles(files []guestproto.KitFile) error {
	if len(files) == 0 {
		return nil
	}
	u, err := a.workloadUser()
	if err != nil {
		return err
	}
	root := a.sys.path("/")
	for i, f := range files {
		written, err := writeKitFile(root, u.UID, u.GID, f)
		switch {
		case err != nil:
			a.log.printf("kit file %d: %v", i, err)
			return fmt.Errorf("file %d: %w", i, err)
		case written:
			a.log.printf("kit file %d: written", i)
		default:
			a.log.printf("kit file %d: kept, because it exists and the kit does not replace it", i)
		}
	}
	return nil
}

// writeKitFile writes the kit file f below the folder root (a real path),
// for uid and gid. f must be valid. It returns false when it keeps a file
// that exists (KitFile.Overwrite false). It refuses a folder of another user
// than uid or root, but root can write to the folder of each user: for
// example, the image user of a kit is root and the path is in /home/agent.
func writeKitFile(root string, uid, gid int, f guestproto.KitFile) (bool, error) {
	if !path.IsAbs(f.Path) || path.Clean(f.Path) != f.Path || f.Path == "/" {
		return false, errors.New("the path is not an absolute, clean path")
	}
	dirfd, err := unix.Open(root, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return false, fmt.Errorf("open the root folder: %w", err)
	}
	defer func() { unix.Close(dirfd) }()
	openDir := openAgentDir
	if uid == 0 {
		openDir = openOrMakeDir
	}
	if dir := path.Dir(f.Path); dir != "/" {
		for _, name := range strings.Split(strings.TrimPrefix(dir, "/"), "/") {
			next, err := openDir(dirfd, name, uid, gid)
			if err != nil {
				return false, fmt.Errorf("a folder of the path: %w", err)
			}
			unix.Close(dirfd)
			dirfd = next
		}
	}
	name := path.Base(f.Path)
	var st unix.Stat_t
	switch err := unix.Fstatat(dirfd, name, &st, unix.AT_SYMLINK_NOFOLLOW); {
	case err == nil:
		if !f.Overwrite {
			return false, nil
		}
		if st.Mode&unix.S_IFMT == unix.S_IFDIR {
			return false, errors.New("a folder has the path of the file")
		}
	case !errors.Is(err, unix.ENOENT):
		return false, fmt.Errorf("examine the file: %w", err)
	}
	perm := f.Mode
	if perm == 0 {
		perm = 0o600
	}
	return writeKitFileAt(dirfd, name, f.Content, perm, uid, gid, !f.Overwrite)
}

// writeKitFileAt writes data to a temporary file in the folder dirfd,
// gives it to uid and gid with the mode perm, and renames it to name. With
// keep, it does not replace a file that exists: it returns false.
func writeKitFileAt(dirfd int, name string, data []byte, perm uint32, uid, gid int, keep bool) (bool, error) {
	var rnd [8]byte
	_, _ = rand.Read(rnd[:])
	tmp := ".sandpit-kit-file-" + hex.EncodeToString(rnd[:])
	fd, err := unix.Openat(dirfd, tmp, unix.O_WRONLY|unix.O_CREAT|unix.O_EXCL|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0o600)
	if err != nil {
		return false, fmt.Errorf("make a temporary file: %w", err)
	}
	file := os.NewFile(uintptr(fd), tmp)
	_, werr := file.Write(data)
	if werr == nil && os.Geteuid() == 0 {
		werr = file.Chown(uid, gid)
	}
	if werr == nil {
		// Chmod after Chown: chown clears the set-ID bits.
		werr = file.Chmod(os.FileMode(perm))
	}
	if werr == nil {
		werr = file.Sync()
	}
	if cerr := file.Close(); werr == nil {
		werr = cerr
	}
	if werr != nil {
		_ = unix.Unlinkat(dirfd, tmp, 0)
		return false, fmt.Errorf("write the file: %w", werr)
	}
	if keep {
		err := unix.Renameat2(dirfd, tmp, dirfd, name, unix.RENAME_NOREPLACE)
		switch {
		case err == nil:
			return true, nil
		case errors.Is(err, unix.EEXIST):
			_ = unix.Unlinkat(dirfd, tmp, 0)
			return false, nil
		case !errors.Is(err, unix.EINVAL) && !errors.Is(err, unix.ENOSYS):
			_ = unix.Unlinkat(dirfd, tmp, 0)
			return false, fmt.Errorf("rename the file: %w", err)
		}
		// The file system cannot refuse to replace a file. Check again,
		// and rename.
		var st unix.Stat_t
		if err := unix.Fstatat(dirfd, name, &st, unix.AT_SYMLINK_NOFOLLOW); err == nil {
			_ = unix.Unlinkat(dirfd, tmp, 0)
			return false, nil
		}
	}
	if err := unix.Renameat(dirfd, tmp, dirfd, name); err != nil {
		_ = unix.Unlinkat(dirfd, tmp, 0)
		return false, fmt.Errorf("rename the file: %w", err)
	}
	return true, nil
}

// bootKitDir is the boot step of the kit folder. In the gVisor backend,
// guestproto.KitDir is a tmpfs. In a microVM, it is a folder in the /run
// tmpfs, and this step makes it.
func (a *agent) bootKitDir() {
	if err := makeKitDir(a.sys.path(guestproto.KitDir)); err != nil {
		a.log.printf("make the kit folder %s: %v", guestproto.KitDir, err)
	}
}

// makeKitDir makes the folder dir, or uses the folder that is there. It
// refuses a symbolic link. Then it sets the owner to the user of the guest
// agent and the mode to 0700, so that only root can open the folder.
func makeKitDir(dir string) error {
	if err := os.MkdirAll(filepath.Dir(dir), 0o755); err != nil {
		return err
	}
	if err := os.Mkdir(dir, 0o700); err != nil && !errors.Is(err, fs.ErrExist) {
		return err
	}
	fd, err := openDirNoFollow(dir)
	if err != nil {
		return err
	}
	defer unix.Close(fd)
	var st unix.Stat_t
	if err := unix.Fstat(fd, &st); err != nil {
		return fmt.Errorf("examine %s: %w", dir, err)
	}
	if int(st.Uid) != os.Geteuid() || int(st.Gid) != os.Getegid() {
		if err := unix.Fchown(fd, os.Geteuid(), os.Getegid()); err != nil {
			return fmt.Errorf("set the owner of %s: %w", dir, err)
		}
	}
	if err := unix.Fchmod(fd, 0o700); err != nil {
		return fmt.Errorf("set the mode of %s: %w", dir, err)
	}
	return nil
}
