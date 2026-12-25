package vmm

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	seccomp "github.com/elastic/go-seccomp-bpf"
	"golang.org/x/sys/unix"

	"github.com/itbm-labs/sandpit/internal/backend"
	"github.com/itbm-labs/sandpit/internal/userns"
)

func TestKeepSeccompPolicy(t *testing.T) {
	const pid = 4242
	p, archID, err := keepSeccompPolicy(pid)
	if err != nil {
		t.Fatal(err)
	}
	s := newSeccompSim(t, p, archID)
	allow, eperm := uint32(seccomp.ActionAllow), uint32(actionEPERM)
	for _, c := range []struct {
		name string
		args []uint64
		want uint32
	}{
		{"read", nil, allow},
		{"openat", nil, allow},
		{"open_tree", nil, allow},
		{"move_mount", nil, allow},
		{"inotify_add_watch", nil, allow},
		{"tgkill", []uint64{pid}, allow},
		{"tgkill", []uint64{pid + 1}, eperm},
		{"clone", []uint64{unix.CLONE_THREAD | unix.CLONE_VM}, allow},
		{"clone", []uint64{uint64(unix.SIGCHLD)}, eperm},
		{"mount", nil, eperm},
		{"umount2", nil, eperm},
		{"mount_setattr", nil, eperm},
		{"fsopen", nil, eperm},
		{"openat2", nil, eperm},
		{"open_by_handle_at", nil, eperm},
		{"linkat", nil, eperm},
		{"renameat2", nil, eperm},
		{"unlinkat", nil, eperm},
		{"socket", nil, eperm},
		{"connect", nil, eperm},
		{"execve", nil, eperm},
		{"setns", nil, eperm},
		{"unshare", nil, eperm},
		{"ptrace", nil, eperm},
		{"kill", []uint64{pid}, eperm},
		{"bpf", nil, eperm},
	} {
		if got := s.run(archID, c.name, c.args...); got != c.want {
			t.Errorf("%s%v = %#x, want %#x", c.name, c.args, got, c.want)
		}
	}
}

func init() { jailChildren["shadow-keep"] = shadowKeepChild }

// shadowKeepChild starts the shadow keeper as the helper does, binds the
// stage as runsc does, and jails itself. Then other processes change the
// workspace, as host programs do. It reports what the sandbox sees as JSON.
func shadowKeepChild() int {
	res := map[string]string{"mount": "ok"} // For runReviewChild.
	put := func(name string, err error) {
		if err == nil {
			res[name] = "ok"
		} else {
			res[name] = err.Error()
		}
	}
	base := os.Getenv("SANDPIT_REVIEW_BASE")
	ws, gofer := filepath.Join(base, "ws"), filepath.Join(base, "gofer")
	c := testConfig(false)
	c.Plan = userns.Plan{}
	c.RuntimeDir, c.DataDir = filepath.Join(base, "run"), filepath.Join(base, "data")
	c.Mounts = []backend.Mount{{Source: ws, Destination: "/work"}}
	c.Shadows = []backend.Shadow{
		{GuestPath: "/work/config/.env", HostDir: c.DataPath("shadow/0"), File: true},
		{GuestPath: "/work/node_modules", HostDir: c.DataPath("shadow/1")},
	}
	h := &helper{cfg: c, log: slog.New(slog.DiscardHandler)}
	if err := makeMountsPrivate(); err != nil {
		fmt.Println(err)
		return 1
	}
	put("start", h.startShadowKeeper())
	report := func() int {
		data, _ := json.Marshal(res)
		fmt.Println(string(data))
		return 0
	}
	if h.keeper == nil {
		return report()
	}
	pid := h.keeper.cmd.Process.Pid
	status, err := os.ReadFile(fmt.Sprintf("/proc/%d/status", pid))
	put("status", err)
	for l := range strings.Lines(string(status)) {
		if k, v, ok := strings.Cut(l, ":"); ok {
			res["status "+k] = strings.TrimSpace(v)
		}
	}
	// runsc binds the stage in the namespace of the gofer, which is a slave
	// of this one.
	put("bind", unix.Mount(c.StagePath(0), gofer, "", unix.MS_BIND|unix.MS_REC, ""))
	put("slave", unix.Mount("", gofer, "", unix.MS_SLAVE|unix.MS_REC, ""))
	host := func(name, script string) {
		cmd := exec.Command("sh", "-ec", `umount -l "$1" "$2"; `+script, "sh", gofer, c.StagePath(0))
		cmd.Dir = ws
		cmd.SysProcAttr = &syscall.SysProcAttr{Unshareflags: syscall.CLONE_NEWNS}
		out, err := cmd.CombinedOutput()
		if err != nil {
			err = fmt.Errorf("%w: %s", err, out)
		}
		put(name, err)
	}
	read := func(rel string) string {
		b, err := os.ReadFile(filepath.Join(gofer, rel))
		if errors.Is(err, fs.ErrNotExist) {
			return "-"
		}
		if err != nil {
			return err.Error()
		}
		return string(b)
	}
	see := func(when, rel, want string) {
		deadline := time.Now().Add(5 * time.Second)
		got := read(rel)
		for ; got != want && time.Now().Before(deadline); got = read(rel) {
			time.Sleep(time.Millisecond)
		}
		res[when+" "+rel] = got
	}
	see("start", "config/.env", "OWN=1")
	see("start", "node_modules/x", "-")
	host("replace", "printf SECRET=2 >.tmp; mv .tmp config/.env")
	see("replaced", "config/.env", "OWN=1")
	host("folder", "rm -rf config node_modules; mkdir config node_modules; printf SECRET=3 >config/.env; printf host >node_modules/x")
	see("new", "config/.env", "OWN=1")
	see("new", "node_modules/x", "-")
	b, _ := os.ReadFile(filepath.Join(ws, "config/.env"))
	res["host"] = string(b)
	h.keeper.close()
	res["ended"] = fmt.Sprint(errors.Is(unix.Access(fmt.Sprintf("/proc/%d", pid), 0), unix.ENOENT))
	return report()
}

// shadowTree makes the folders of shadowKeepChild and returns their base.
func shadowTree(t *testing.T) string {
	t.Helper()
	base := t.TempDir()
	for _, d := range []string{"ws/config", "ws/node_modules", "run", "data/shadow/1", "gofer"} {
		if err := os.MkdirAll(filepath.Join(base, d), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for p, s := range map[string]string{"ws/config/.env": "SECRET=1", "ws/node_modules/x": "host", "data/shadow/0": "OWN=1"} {
		if err := os.WriteFile(filepath.Join(base, p), []byte(s), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return base
}

func TestShadowKeeper(t *testing.T) {
	res := runReviewChild(t, shadowTree(t), "shadow-keep")
	for k, v := range map[string]string{
		"start": "ok", "bind": "ok", "slave": "ok", "replace": "ok", "folder": "ok",
		"start config/.env": "OWN=1", "start node_modules/x": "-",
		"replaced config/.env": "OWN=1",
		"new config/.env":      "OWN=1", "new node_modules/x": "-",
		// The keeper does not change the files of the host.
		"host": "SECRET=3",
		// CAP_SYS_ADMIN and CAP_DAC_READ_SEARCH.
		"status CapEff": "0000000000200004", "status CapPrm": "0000000000200004", "status CapInh": "0000000000000000",
		"status CapAmb": "0000000000000000", "status Seccomp": "2", "status NoNewPrivs": "1",
		"ended": "true",
	} {
		if res[k] != v {
			t.Errorf("%s = %q, want %q", k, res[k], v)
		}
	}
}

// TestShadowKeeperFails checks that a sandbox does not start when a shadow
// file cannot cover its path: the file could hide a secret.
func TestShadowKeeperFails(t *testing.T) {
	base := shadowTree(t)
	env := filepath.Join(base, "ws/config/.env")
	if err := os.Remove(env); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(env, 0o755); err != nil {
		t.Fatal(err)
	}
	res := runReviewChild(t, base, "shadow-keep")
	if !strings.Contains(res["start"], "hide the shadow files") || !strings.Contains(res["start"], "a folder is there now, and the shadow is a file") {
		t.Errorf("start = %q", res["start"])
	}
}
