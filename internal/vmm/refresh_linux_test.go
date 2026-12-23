package vmm

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	seccomp "github.com/elastic/go-seccomp-bpf"
	"golang.org/x/sys/unix"

	"github.com/itbm-labs/sandpit/internal/helperproto"
	"github.com/itbm-labs/sandpit/internal/userns"
	"github.com/itbm-labs/sandpit/internal/vmm/vmmconf"
)

func TestRefreshSeccompPolicy(t *testing.T) {
	const pid = 4242
	p, archID, err := refreshSeccompPolicy(pid)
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
		{"write", nil, allow},
		{"futex", nil, allow},
		{"exit_group", nil, allow},
		{"fsconfig", []uint64{refreshContextFD, unix.FSCONFIG_CMD_RECONFIGURE}, allow},
		{"fsconfig", []uint64{refreshContextFD, unix.FSCONFIG_SET_FLAG}, eperm},
		{"fsconfig", []uint64{refreshContextFD, unix.FSCONFIG_SET_STRING}, eperm},
		{"fsconfig", []uint64{refreshContextFD, unix.FSCONFIG_SET_FD}, eperm},
		{"fsconfig", []uint64{refreshContextFD, unix.FSCONFIG_CMD_CREATE}, eperm},
		{"fsconfig", []uint64{refreshRequestFD, unix.FSCONFIG_CMD_RECONFIGURE}, eperm},
		{"tgkill", []uint64{pid}, allow},
		{"tgkill", []uint64{pid + 1}, eperm},
		{"clone", []uint64{unix.CLONE_THREAD | unix.CLONE_VM}, allow},
		{"clone", []uint64{uint64(unix.SIGCHLD)}, eperm},
		{"clone", []uint64{unix.CLONE_THREAD | unix.CLONE_NEWUSER}, eperm},
		{"clone3", nil, uint32(actionENOSYS)},
		{"fspick", nil, eperm},
		{"fsopen", nil, eperm},
		{"fsmount", nil, eperm},
		{"mount", nil, eperm},
		{"umount2", nil, eperm},
		{"move_mount", nil, eperm},
		{"open_tree", nil, eperm},
		{"openat", nil, eperm},
		{"openat2", nil, eperm},
		{"open_by_handle_at", nil, eperm},
		{"socket", nil, eperm},
		{"connect", nil, eperm},
		{"sendmsg", nil, eperm},
		{"recvmsg", nil, eperm},
		{"execve", nil, eperm},
		{"setns", nil, eperm},
		{"unshare", nil, eperm},
		{"ptrace", nil, eperm},
		{"pidfd_getfd", nil, eperm},
		{"kill", []uint64{pid}, eperm},
		{"bpf", nil, eperm},
		{"ioctl", nil, eperm},
		{"prctl", nil, eperm},
	} {
		if got := s.run(archID, c.name, c.args...); got != c.want {
			t.Errorf("%s%v = %#x, want %#x", c.name, c.args, got, c.want)
		}
	}
	if got := s.run(archID+1, "read"); got != eperm {
		t.Errorf("a call of another architecture = %#x", got)
	}
}

func TestRefreshAnswer(t *testing.T) {
	for _, c := range []struct {
		err  error
		want byte
	}{
		{nil, 0}, {unix.EBUSY, byte(unix.EBUSY)}, {errors.New("x"), byte(unix.EIO)}, {unix.Errno(1000), byte(unix.EIO)},
	} {
		if got := refreshAnswer(c.err); got != c.want {
			t.Errorf("refreshAnswer(%v) = %d, want %d", c.err, got, c.want)
		}
	}
}

// TestRefresherCloseDuringRefresh checks that close does not wait for the
// answer of a slow refresh.
func TestRefresherCloseDuringRefresh(t *testing.T) {
	reqR, reqW, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer reqR.Close()
	ansR, ansW, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer ansW.Close()
	// This process ends when its input ends, and never answers.
	cmd := exec.Command("cat")
	cmd.Stdin = reqR
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	r := &reviewRefresher{cmd: cmd, req: reqW, ans: ansR}
	res := make(chan error, 1)
	go func() { res <- r.refresh() }()
	for r.mu.TryLock() { // Wait until the refresh holds the lock.
		r.mu.Unlock()
		time.Sleep(time.Millisecond)
	}
	start := time.Now()
	r.close()
	if d := time.Since(start); d > killWait/2 {
		t.Errorf("close took %v", d)
	}
	if err := <-res; err == nil {
		t.Error("the refresh gave no error")
	}
	if cmd.ProcessState == nil {
		t.Error("the process did not end")
	}
}

func init() { jailChildren["review-refresh"] = reviewRefreshChild }

// reviewRefreshChild mounts a review overlay in new namespaces, starts the
// refresher and jails itself, as the helper does. Then it changes the lower
// layer and refreshes the overlay with the control call of the daemon. It
// reports the views before and after the refresh as JSON.
func reviewRefreshChild() int {
	res := map[string]string{}
	put := func(name string, err error) {
		if err == nil {
			res[name] = "ok"
		} else {
			res[name] = err.Error()
		}
	}
	base := os.Getenv("SANDPIT_REVIEW_BASE")
	ws := filepath.Join(base, "ws")
	c := testConfig(false)
	c.Plan = userns.Plan{}
	c.RuntimeDir, c.DataDir = filepath.Join(base, "run"), filepath.Join(base, "data")
	c.Mounts, c.Shadows = nil, nil
	c.Review = &vmmconf.Review{Lower: ws, Target: "/work"}
	root, err := os.OpenRoot(c.RuntimeDir)
	if err != nil {
		fmt.Println(err)
		return 1
	}
	defer root.Close()
	h := &helper{cfg: c, root: root, log: slog.New(slog.DiscardHandler), runscDone: make(chan struct{})}
	if err := makeMountsPrivate(); err != nil {
		fmt.Println(err)
		return 1
	}
	refresh := func() error {
		if r := h.control(helperproto.ControlRequest{Op: helperproto.OpReviewRefresh}); !r.OK {
			return errors.New(r.Error)
		}
		return nil
	}
	put("no_refresher", refresh())
	put("prepare", h.prepareDirs())
	put("mount", h.mountReview())
	h.startRefresher()
	if h.refresher == nil {
		put("start", errors.New("no refresher"))
		data, _ := json.Marshal(res)
		fmt.Println(string(data))
		return 0
	}
	put("start", nil)
	// The jail of the refresher: only CAP_SYS_ADMIN (bit 21), and seccomp in
	// the filter mode.
	status, err := os.ReadFile(fmt.Sprintf("/proc/%d/status", h.refresher.cmd.Process.Pid))
	put("status", err)
	for l := range strings.Lines(string(status)) {
		if k, v, ok := strings.Cut(l, ":"); ok {
			res["status "+k] = strings.TrimSpace(v)
		}
	}
	merged := c.Path(vmmconf.ReviewDir)
	// The jail refuses to open this file later.
	mountinfo, err := os.Open("/proc/self/mountinfo")
	put("mountinfo", err)
	mountLine := func() string {
		_, _ = mountinfo.Seek(0, io.SeekStart)
		b, _ := io.ReadAll(mountinfo)
		for l := range strings.Lines(string(b)) {
			if f := strings.Fields(l); len(f) > 4 && f[4] == merged {
				return l
			}
		}
		return "no mount"
	}
	before := mountLine()
	// The jail lets the helper use only the runtime folder and the test
	// folder. The capabilities and the Landlock rules are those of the
	// helper, so a remount by this process fails.
	put("jail", func() error { _, err := applyJail([]string{base}, false); return err }())
	put("own_remount", unix.Mount("", merged, "", unix.MS_REMOUNT|unix.MS_NODEV|unix.MS_NOSUID, ""))

	see := func(when string) {
		for _, n := range []string{"replaced", "gone", "new", "dir/x", "open", "changed", "removed"} {
			b, err := os.ReadFile(filepath.Join(merged, n))
			switch {
			case errors.Is(err, fs.ErrNotExist):
				res[when+" "+n] = "-"
			case err != nil:
				res[when+" "+n] = err.Error()
			default:
				res[when+" "+n] = string(b)
			}
		}
	}
	// The changes of the sandbox.
	put("write", os.WriteFile(filepath.Join(merged, "changed"), []byte("sandbox"), 0o644))
	put("remove", os.Remove(filepath.Join(merged, "removed")))
	open, err := os.Open(filepath.Join(merged, "open"))
	put("open", err)
	wr, err := os.OpenFile(filepath.Join(merged, "log"), os.O_CREATE|os.O_RDWR, 0o644)
	put("open_write", err)
	put("unlink", os.WriteFile(filepath.Join(merged, "tmp"), []byte("tmp"), 0o644))
	tmp, err := os.Open(filepath.Join(merged, "tmp"))
	put("open_tmp", err)
	put("remove_tmp", os.Remove(filepath.Join(merged, "tmp")))
	see("start")
	// The changes of the host.
	for _, n := range []string{"replaced", "open", "changed", "removed"} {
		put("replace "+n, os.WriteFile(filepath.Join(ws, "t"), []byte("host"), 0o644))
		put("rename "+n, os.Rename(filepath.Join(ws, "t"), filepath.Join(ws, n)))
	}
	put("host_remove", os.Remove(filepath.Join(ws, "gone")))
	put("host_new", os.WriteFile(filepath.Join(ws, "new"), []byte("host"), 0o644))
	put("host_dir", os.RemoveAll(filepath.Join(ws, "dir")))
	put("host_mkdir", os.Mkdir(filepath.Join(ws, "dir"), 0o755))
	put("host_x", os.WriteFile(filepath.Join(ws, "dir", "x"), []byte("host"), 0o644))
	see("stale")
	// Refreshes at the same time as writes and removals in the overlay.
	var stop atomic.Bool
	var wg sync.WaitGroup
	for g := range 3 {
		wg.Go(func() {
			for i := 0; !stop.Load(); i++ {
				p := filepath.Join(merged, fmt.Sprintf("w%d-%d", g, i%7))
				want := strings.Repeat(fmt.Sprint(i), 100)
				err := os.WriteFile(p, []byte(want), 0o644)
				if err == nil {
					var b []byte
					if b, err = os.ReadFile(p); err == nil && string(b) != want {
						err = fmt.Errorf("%s has %d bytes", p, len(b))
					}
				}
				if err == nil {
					err = os.Remove(p)
				}
				if err != nil {
					stop.Store(true)
					put("load", err)
				}
			}
		})
	}
	var rerr error
	for range 200 {
		if rerr = refresh(); rerr != nil {
			break
		}
	}
	stop.Store(true)
	wg.Wait()
	put("refresh", rerr)
	see("after")
	b := make([]byte, 16)
	n, _ := open.ReadAt(b, 0)
	res["held"] = string(b[:n])
	n, _ = tmp.ReadAt(b, 0)
	res["held_tmp"] = string(b[:n])
	_, err = wr.WriteString("late")
	put("late_write", err)
	logged, _ := os.ReadFile(filepath.Join(merged, "log"))
	res["log"] = string(logged)
	open.Close()
	put("refresh_closed", refresh())
	see("closed")
	res["same_mount"] = fmt.Sprint(before == mountLine() && before != "no mount")
	pid := h.refresher.cmd.Process.Pid
	h.refresher.close()
	res["ended"] = fmt.Sprint(errors.Is(unix.Access(fmt.Sprintf("/proc/%d", pid), 0), unix.ENOENT))
	put("refresh_after_close", refresh())
	data, _ := json.Marshal(res)
	fmt.Println(string(data))
	return 0
}

// TestReviewRefresh checks that the refresher makes the overlay show the
// files that a host program replaced, made or removed, also after the jail
// of the helper, and that it changes nothing else.
func TestReviewRefresh(t *testing.T) {
	base := t.TempDir()
	t.Cleanup(func() { makeRemovable(filepath.Join(base, "data")) })
	for _, d := range []string{"ws/dir", "run", "data"} {
		if err := os.MkdirAll(filepath.Join(base, d), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for _, n := range []string{"replaced", "gone", "dir/x", "open", "changed", "removed"} {
		if err := os.WriteFile(filepath.Join(base, "ws", n), []byte("old"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	res := runReviewChild(t, base, "review-refresh")
	want := map[string]string{
		"start": "ok", "jail": "ok", "refresh": "ok", "refresh_closed": "ok",
		"start replaced": "old", "start new": "-", "start changed": "sandbox", "start removed": "-",
		// The kernel keeps the old names. When this is no longer so, the
		// refresh is not necessary.
		"stale replaced": "old", "stale gone": "old", "stale new": "-",
		"after replaced": "host", "after gone": "-", "after new": "host", "after dir/x": "host",
		// The changes of the sandbox stay.
		"after changed": "sandbox", "after removed": "-",
		// An open file stays, and its name leads to it until it closes.
		"after open": "old", "held": "old", "held_tmp": "tmp", "late_write": "ok", "log": "late",
		"status CapEff": "0000000000200000", "status CapPrm": "0000000000200000", "status CapInh": "0000000000000000",
		"status CapAmb": "0000000000000000", "status Seccomp": "2", "status NoNewPrivs": "1",
		"closed open": "host", "same_mount": "true", "ended": "true",
	}
	for k, v := range want {
		if res[k] != v {
			t.Errorf("%s = %q, want %q", k, res[k], v)
		}
	}
	if v, ok := res["load"]; ok {
		t.Errorf("a write at the same time as the refresh: %s", v)
	}
	for _, k := range []string{"no_refresher", "own_remount", "refresh_after_close"} {
		if res[k] == "ok" || res[k] == "" {
			t.Errorf("%s = %q, want an error", k, res[k])
		}
	}
	// The upper layer has only the changes of the sandbox.
	var names []string
	entries, err := os.ReadDir(filepath.Join(base, "data", "review", "upper"))
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		names = append(names, e.Name())
	}
	if got := strings.Join(names, " "); got != "changed log removed" {
		t.Errorf("the upper layer has %q", got)
	}
}
