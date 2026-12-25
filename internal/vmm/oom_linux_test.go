package vmm

import (
	"os/exec"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"github.com/itbm-labs/sandpit/internal/vmm/vmmconf"
)

const oomTestID = "0123456789ab"

// newOOMFiles makes the counters of a sandbox with the PID 10 in f.
func newOOMFiles(f *fakeMem, limit, kills string) {
	if f.kind == "v2" {
		f.proc(10, "cgroup", "0::/sandpit/"+oomTestID+"\n")
	} else {
		f.proc(10, "cgroup", "9:name=systemd:/\n4:memory:/sandpit/"+oomTestID+"\n0::/\n")
	}
	setOOMFiles(f, limit, kills)
}

func setOOMFiles(f *fakeMem, limit, kills string) {
	if f.kind == "v2" {
		f.write(f.paths.cgroup, "sandpit/"+oomTestID+"/memory.events",
			"low 0\nhigh 0\nmax 731\noom "+limit+"\noom_kill "+kills+"\noom_group_kill 0\n")
		return
	}
	dir := "memory/sandpit/" + oomTestID
	f.write(f.paths.cgroup, dir+"/memory.failcnt", limit+"\n")
	f.write(f.paths.cgroup, dir+"/memory.oom_control", "oom_kill_disable 0\nunder_oom 0\noom_kill "+kills+"\n")
}

func TestOOMStat(t *testing.T) {
	for _, kind := range []string{"v1", "v2"} {
		f := newFakeMem(t, kind)
		newOOMFiles(f, "3", "1")
		o := openOOMStat(f.paths, oomTestID, 10)
		if o == nil {
			t.Fatalf("%s: no counters", kind)
		}
		if c, ok := o.read(); !ok || c != (oomCounts{limit: 3, kills: 1}) {
			t.Errorf("%s: read = %+v, %v", kind, c, ok)
		}
		setOOMFiles(f, "4", "bad")
		if c, ok := o.read(); ok {
			t.Errorf("%s: read of a bad value = %+v", kind, c)
		}
		o.close()

		// The cgroup of another sandbox or no sandbox process.
		if o := openOOMStat(f.paths, "0123456789ac", 10); o != nil {
			t.Errorf("%s: counters of the cgroup of another sandbox", kind)
		}
		if o := openOOMStat(f.paths, oomTestID, 0); o != nil {
			t.Errorf("%s: counters with no process", kind)
		}
	}
	// An old kernel has no oom_kill in memory.oom_control.
	f := newFakeMem(t, "v1")
	newOOMFiles(f, "0", "0")
	f.write(f.paths.cgroup, "memory/sandpit/"+oomTestID+"/memory.oom_control", "oom_kill_disable 0\nunder_oom 0\n")
	if o := openOOMStat(f.paths, oomTestID, 10); o != nil {
		t.Error("counters with no oom_kill line")
	}
}

// The watch reads the counters when the sandbox process ends.
func TestWatchOOM(t *testing.T) {
	for _, tc := range []struct {
		name, limit, kills, want string
	}{
		{"memory limit", "2", "1", vmmconf.StopMemoryLimit},
		{"memory of the host", "1", "1", vmmconf.StopHostMemory},
		{"limit reached, nothing killed", "9", "0", ""},
		{"nothing", "1", "0", ""},
		{"no counters any more", "", "", ""},
	} {
		for _, kind := range []string{"v1", "v2"} {
			t.Run(tc.name+" "+kind, func(t *testing.T) {
				f := newFakeMem(t, kind)
				newOOMFiles(f, "1", "0")
				o := openOOMStat(f.paths, oomTestID, 10)
				if o == nil {
					t.Fatal("no counters")
				}
				defer o.close()
				start, ok := o.read()
				if !ok {
					t.Fatal("cannot read the counters")
				}
				cmd := exec.Command("sleep", "60")
				if err := cmd.Start(); err != nil {
					t.Skipf("sleep does not start: %v", err)
				}
				defer cmd.Wait()
				defer cmd.Process.Kill()
				fd, err := unix.PidfdOpen(cmd.Process.Pid, 0)
				if err != nil {
					t.Skipf("pidfd_open: %v", err)
				}
				defer unix.Close(fd)
				got := make(chan string, 1)
				go func() { got <- o.watchOOM(fd, start) }()
				select {
				case r := <-got:
					t.Fatalf("the watch ended before the process: %q", r)
				case <-time.After(20 * time.Millisecond):
				}
				setOOMFiles(f, tc.limit, tc.kills)
				_ = cmd.Process.Kill()
				select {
				case r := <-got:
					if r != tc.want {
						t.Errorf("reason %q, want %q", r, tc.want)
					}
				case <-time.After(10 * time.Second):
					t.Fatal("the watch did not end")
				}
			})
		}
	}
}

func TestParseKeyed(t *testing.T) {
	for _, tc := range []struct {
		data, key string
		want      int64
		ok        bool
	}{
		{"oom 1\noom_kill 2\n", "oom", 1, true},
		{"oom 1\noom_kill 2\n", "oom_kill", 2, true},
		{"oom_kill 2", "oom_kill", 2, true},
		{"oom_kill 2\n", "oom", 0, false},
		{"oom_kill -2\n", "oom_kill", 0, false},
		{"oom_kill\n", "oom_kill", 0, false},
		{"oom_kill 1 2\n", "oom_kill", 0, false},
		{"", "oom", 0, false},
	} {
		if got, ok := parseKeyed([]byte(tc.data), tc.key); got != tc.want || ok != tc.ok {
			t.Errorf("parseKeyed(%q, %q) = %d, %v; want %d, %v", tc.data, tc.key, got, ok, tc.want, tc.ok)
		}
	}
}
