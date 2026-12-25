package vmm

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"

	seccomp "github.com/elastic/go-seccomp-bpf"
	"github.com/elastic/go-seccomp-bpf/arch"
	"golang.org/x/sys/unix"

	"github.com/itbm-labs/sandpit/internal/cover"
)

// The shadow keeper.
//
// runsc binds a shadow file or a shadow folder over its path in the mount
// namespace of the gofer. When a host program replaces that path, the kernel
// removes the mount, and the sandbox would see the file of the host: an
// editor that saves a .env file would show it to the sandbox.
//
// So the helper binds the workspace at <data>/stage/<i> first, as a shared
// mount, and runsc binds this stage. The mounts in the namespace of the
// gofer are slaves of it, so a new mount on the stage also comes to the
// gofer. The shadow keeper ("sandpit-vmm shadow-keep") mounts each shadow on
// the stage before runsc starts, and again when the path changes
// (internal/cover).
//
// The keeper is a process of its own, because Landlock refuses each mount to
// the helper after its jail. It drops all capabilities but CAP_SYS_ADMIN,
// which the kernel wants for a mount, and CAP_DAC_READ_SEARCH, which a root
// daemon needs to go through the folders of the user. Its seccomp filter
// allows no socket, no process and no program. It reads no file and no name
// of the workspace: it only opens the names of its configuration.
//
// The helper sends the configuration (keepConfig) as JSON on file descriptor
// 3, and keeps this pipe open. The keeper answers with keepAnswer as JSON on
// file descriptor 4 when all shadows are on the stage and its jail is ready.
// It stops when the helper closes its end or dies.

const (
	keepConfigFD = 3
	keepAnswerFD = 4

	// keepStartTimeout limits the time of the start of the keeper.
	keepStartTimeout = 20 * time.Second
	// maxKeepJSON is the largest keepConfig and keepAnswer.
	maxKeepJSON = 4 << 20
	// maxKeepLog is the largest number of log lines of the keeper.
	maxKeepLog = 200
)

// keepConfig is the configuration of the keeper.
type keepConfig struct {
	Shadows []keepShadow `json:"shadows"`
}

type keepShadow struct {
	// Stage is the stage mount, and Path the path in it.
	Stage string `json:"stage"`
	Path  string `json:"path"`
	// Source is the shadow file or the shadow folder.
	Source string `json:"source"`
	File   bool   `json:"file,omitempty"`
}

// keepAnswer is the answer of the keeper after its start.
type keepAnswer struct {
	Error string `json:"error,omitempty"`
}

// keepSyscalls are the system calls of the keeper, in addition to those of
// the Go runtime (refreshSyscalls).
var keepSyscalls = []string{
	"openat", "fstat", "fstat64", "newfstatat", "statx", "fcntl",
	"open_tree", "move_mount",
	"inotify_add_watch", "inotify_rm_watch", "poll", "ppoll",
}

// keepSeccompPolicy returns the seccomp policy of the keeper process pid,
// and the audit architecture of the native system calls.
func keepSeccompPolicy(pid int) (seccomp.Policy, uint32, error) {
	p, archID, err := refreshSeccompPolicy(pid)
	if err != nil {
		return p, 0, err
	}
	info, err := arch.GetInfo("")
	if err != nil {
		return p, 0, fmt.Errorf("seccomp: %w", err)
	}
	var names []string
	for _, n := range keepSyscalls {
		if _, ok := info.SyscallNames[n]; ok {
			names = append(names, n)
		}
	}
	p.Syscalls = append(p.Syscalls, seccomp.SyscallGroup{Action: seccomp.ActionAllow, Names: names})
	return p, archID, nil
}

// applyKeepJail restricts all threads of the keeper.
func applyKeepJail() error {
	if err := dropCapabilitiesExcept(1<<unix.CAP_SYS_ADMIN | 1<<unix.CAP_DAC_READ_SEARCH); err != nil {
		return fmt.Errorf("drop capabilities: %w", err)
	}
	p, archID, err := keepSeccompPolicy(os.Getpid())
	if err != nil {
		return err
	}
	if err := loadSeccomp(p, archID); err != nil {
		return fmt.Errorf("seccomp: %w", err)
	}
	return nil
}

// runShadowKeep is the command "shadow-keep": the keeper process.
func runShadowKeep(args []string) int {
	if len(args) != 0 {
		fmt.Fprintln(os.Stderr, "usage: sandpit-vmm shadow-keep")
		return 2
	}
	k, err := newShadowKeeper()
	if err == nil {
		err = k.Look()
	}
	if err == nil {
		err = applyKeepJail()
	}
	var a keepAnswer
	if err != nil {
		a.Error = err.Error()
	}
	answer := os.NewFile(keepAnswerFD, "answer")
	if werr := json.NewEncoder(answer).Encode(a); werr != nil && err == nil {
		err = werr
	}
	answer.Close()
	if err != nil {
		return fail(err)
	}
	if err := k.Run(); err != nil {
		return fail(err)
	}
	return 0
}

// newShadowKeeper reads the configuration and opens the files of the keeper.
func newShadowKeeper() (*cover.Keeper, error) {
	var c keepConfig
	// The pipe stays open: its end stops the keeper.
	if err := json.NewDecoder(io.LimitReader(fdReader(keepConfigFD), maxKeepJSON)).Decode(&c); err != nil {
		return nil, fmt.Errorf("read the configuration of the shadow keeper: %w", err)
	}
	roots := map[string]int{}
	var covers []*cover.Cover
	for _, s := range c.Shadows {
		root, ok := roots[s.Stage]
		if !ok {
			var err error
			root, err = unix.Open(s.Stage, unix.O_PATH|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
			if err != nil {
				return nil, fmt.Errorf("open the stage %s: %w", s.Stage, err)
			}
			roots[s.Stage] = root
		}
		cv, err := cover.New(root, cover.Item{Path: s.Path, File: s.File}, s.Source)
		if err != nil {
			return nil, err
		}
		covers = append(covers, cv)
	}
	log := slog.New(slog.NewTextHandler(os.Stderr, nil))
	lines := 0
	return cover.NewKeeper(covers, cover.Options{
		Watch: true,
		Stop:  keepConfigFD,
		Log: func(format string, args ...any) {
			if lines++; lines <= maxKeepLog {
				log.Info("shadow keeper: " + fmt.Sprintf(format, args...))
			}
		},
	})
}

// fdReader reads from a file descriptor and never closes it.
type fdReader int

func (r fdReader) Read(b []byte) (int, error) {
	n, err := readRetry(int(r), b)
	if err != nil {
		return 0, err
	}
	if n == 0 && len(b) > 0 {
		return 0, io.EOF
	}
	return n, nil
}

// shadowKeeper is the helper side of the keeper process.
type shadowKeeper struct {
	cmd  *exec.Cmd
	stop *os.File
}

// startShadowKeeper mounts the stages and starts the keeper. It does nothing
// when no shadow is in a mount of the host (vmmconf.Config.StagePath). The
// helper calls it before runsc and before its jail.
func (h *helper) startShadowKeeper() error {
	c := h.cfg
	var kc keepConfig
	for i, m := range c.Mounts {
		stage := c.StagePath(i)
		if stage == "" {
			continue
		}
		if err := mountStage(m.Source, stage); err != nil {
			return err
		}
		for _, s := range c.Shadows {
			if c.ShadowMount(s.GuestPath) == i {
				kc.Shadows = append(kc.Shadows, keepShadow{
					Stage: stage, Path: strings.TrimPrefix(s.GuestPath, m.Destination+"/"), Source: s.HostDir, File: s.File,
				})
			}
		}
	}
	if len(kc.Shadows) == 0 {
		return nil
	}
	k, err := startKeeper(kc)
	if err != nil {
		if slices.ContainsFunc(kc.Shadows, func(s keepShadow) bool { return s.File }) {
			// A shadow file can hide a secret, so the sandbox does not start.
			return fmt.Errorf("hide the shadow files: %w", err)
		}
		h.log.Warn("the shadow keeper did not start; the sandbox sees the folder of the host when the host replaces a shadow folder", "err", err)
		return nil
	}
	h.keeper = k
	h.log.Info("shadow keeper started", "shadows", len(kc.Shadows))
	return nil
}

// mountStage binds source at stage and shares the mount.
func mountStage(source, stage string) error {
	if err := ensureDir(filepath.Dir(stage), 0o700); err != nil {
		return fmt.Errorf("prepare %s: %w", filepath.Dir(stage), err)
	}
	if err := ensureDir(stage, 0o700); err != nil {
		return fmt.Errorf("prepare %s: %w", stage, err)
	}
	if err := unix.Mount(source, stage, "", unix.MS_BIND|unix.MS_REC, ""); err != nil {
		return fmt.Errorf("bind %s at %s: %w", source, stage, err)
	}
	if err := unix.Mount("", stage, "", unix.MS_SHARED|unix.MS_REC, ""); err != nil {
		return fmt.Errorf("share the mount %s: %w", stage, err)
	}
	return nil
}

// startKeeper starts the keeper process and waits until the shadows are on
// the stages.
func startKeeper(kc keepConfig) (*shadowKeeper, error) {
	confR, confW, err := os.Pipe()
	if err != nil {
		return nil, err
	}
	defer confR.Close()
	ansR, ansW, err := os.Pipe()
	if err != nil {
		confW.Close()
		return nil, err
	}
	defer ansR.Close()
	defer ansW.Close()
	cmd := exec.Command("/proc/self/exe", keepCommand)
	cmd.Env = runscEnv
	cmd.Dir = "/"
	cmd.Stderr = os.Stderr
	cmd.ExtraFiles = []*os.File{confR, ansW} // File descriptors 3 and 4.
	cmd.SysProcAttr = &syscall.SysProcAttr{Pdeathsig: syscall.SIGKILL}
	if err := cmd.Start(); err != nil {
		confW.Close()
		return nil, err
	}
	k := &shadowKeeper{cmd: cmd, stop: confW}
	ansW.Close() // So that the read ends when the keeper stops.
	if err := k.handshake(kc, ansR); err != nil {
		k.close()
		return nil, err
	}
	return k, nil
}

// handshake sends the configuration and reads the answer.
func (k *shadowKeeper) handshake(kc keepConfig, ans *os.File) error {
	deadline := time.Now().Add(keepStartTimeout)
	if err := k.stop.SetWriteDeadline(deadline); err != nil {
		return err
	}
	if err := json.NewEncoder(k.stop).Encode(kc); err != nil {
		return fmt.Errorf("send the configuration of the shadow keeper: %w", err)
	}
	if err := ans.SetReadDeadline(deadline); err != nil {
		return err
	}
	var a keepAnswer
	if err := json.NewDecoder(io.LimitReader(ans, maxKeepJSON)).Decode(&a); err != nil {
		return fmt.Errorf("the shadow keeper did not start: %w", err)
	}
	if a.Error != "" {
		return errors.New(a.Error)
	}
	return nil
}

// close stops the keeper and waits for its end. The keeper holds the mount
// namespace, so it must not outlive the helper.
func (k *shadowKeeper) close() {
	k.stop.Close()
	done := make(chan struct{})
	go func() {
		_ = k.cmd.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(killWait):
	}
}
