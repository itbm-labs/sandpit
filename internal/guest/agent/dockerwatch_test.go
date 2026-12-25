//go:build linux

package agent

import (
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"github.com/itbm-labs/sandpit/internal/guestproto"
)

// The user installs dockerd, and later iptables-legacy, in a sandbox that
// runs. Both work with no restart.
func TestDockerInstalledLater(t *testing.T) {
	cfg := guestproto.Config{DockerSNAT: true, DockerLegacyIPTables: true, DockerAnnounce: true}
	var bin string
	g := startDockerGuest(t, cfg, func(root sysRoot) {
		writeTestFile(t, root.path(ipForwardPath), "0\n", 0o644)
		for _, d := range []string{"/usr/bin", "/usr/sbin"} {
			if err := os.MkdirAll(root.path(d), 0o755); err != nil {
				t.Fatal(err)
			}
		}
		bin = root.path("/usr/bin")
		// The template has the programs of the fake dockerd, but no
		// dockerd. The host of the test can have one in its PATH.
		for _, n := range []string{"mv", "readlink", "sleep"} {
			p, err := exec.LookPath(n)
			if err != nil {
				t.Skip(err)
			}
			if err := os.Symlink(p, filepath.Join(bin, n)); err != nil {
				t.Fatal(err)
			}
		}
	}, func(o *options) { o.imageEnv = []string{"PATH=" + bin + ":/none"} })
	time.Sleep(200 * time.Millisecond)
	if _, err := os.Stat(g.opts.dockerSock); err == nil {
		t.Fatal("there is a Docker socket with no dockerd")
	}
	if g.agent.dockerSup() != nil {
		t.Fatal("dockerd can start with no dockerd")
	}

	// A package manager writes a temporary file, and renames it.
	writeTestFile(t, filepath.Join(bin, "dockerd.new"), fakeDockerd, 0o755)
	if err := os.Rename(filepath.Join(bin, "dockerd.new"), filepath.Join(bin, "dockerd")); err != nil {
		t.Fatal(err)
	}
	g.waitSocket()
	if !g.agent.limited.has(guestproto.LimitedDockerNetwork) || !strings.Contains(g.log.String(), "install iptables-legacy") {
		t.Errorf("limited %q, log:\n%s", g.agent.limited.list(), g.log.String())
	}
	if vals := g.startDockerd(); !strings.HasPrefix(vals["path"], dockerBinDir+":") {
		t.Errorf("the PATH of dockerd is %q", vals["path"])
	}

	setupIPTables(t, g.agent.sys, "iptables-legacy")
	for deadline := time.Now().Add(10 * time.Second); g.agent.limited.has(guestproto.LimitedDockerNetwork); {
		if time.Now().After(deadline) {
			t.Fatalf("the network of the containers has no set-up; log:\n%s", g.log.String())
		}
		time.Sleep(50 * time.Millisecond)
	}
	if got := readTestFile(t, filepath.Join(g.root, "ipt.log")); strings.Count(got, "SNAT") != 2 {
		t.Errorf("iptables calls:\n%s", got)
	}
	if got, err := os.Readlink(g.agent.sys.path(dockerBinDir + "/iptables")); err != nil || got != "/usr/sbin/iptables-legacy" {
		t.Errorf("iptables link %q (%v)", got, err)
	}
	// The fake dockerd does not answer, so it can have containers.
	waitFor(t, "the hint for dockerd", func() bool { return strings.Contains(g.log.String(), "pkill dockerd") })
	if data := readTestFile(t, g.out); strings.Contains(data, "stopped") {
		t.Error("sandpit-init stopped a dockerd that can have containers")
	}
}

// A dockerd with no container stops when its programs change, and starts
// again at its next use. A dockerd with a container does not stop.
func TestDockerUseNewPrograms(t *testing.T) {
	for _, c := range []struct {
		body  string
		stops bool
	}{{"[]\n", true}, {`[{"Id":"1"}]`, false}} {
		g := startDockerGuest(t, guestproto.Config{}, nil)
		g.waitSocket()
		g.startDockerd()
		// The test answers in the place of the fake dockerd, on the same
		// listening socket.
		d := g.agent.dockerSup()
		fd, err := unix.Dup(d.lfd)
		if err != nil {
			t.Fatal(err)
		}
		f := os.NewFile(uintptr(fd), "socket")
		ln, err := net.FileListener(f)
		f.Close()
		if err != nil {
			t.Fatal(err)
		}
		srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != "/containers/json" {
				w.WriteHeader(http.StatusNotFound)
			}
			_, _ = io.WriteString(w, c.body)
		})}
		go srv.Serve(ln)
		pid := d.pidOf()
		d.useNewPrograms()
		if c.stops {
			waitFor(t, "the end of dockerd", func() bool { return strings.Contains(readTestFile(t, g.out), "stopped") })
		} else if !strings.Contains(g.log.String(), "pkill dockerd") {
			t.Errorf("no hint for a dockerd with containers; log:\n%s", g.log.String())
		}
		srv.Close()
		if !c.stops {
			continue
		}
		if err := os.Remove(g.out); err != nil {
			t.Fatal(err)
		}
		if vals := g.startDockerd(); vals["pid"] == strconv.Itoa(pid) {
			t.Error("dockerd did not start again")
		}
	}
}

// A dockerd that the user started keeps its socket.
func TestDockerInstalledAndStarted(t *testing.T) {
	var bin string
	g := startDockerGuest(t, guestproto.Config{}, func(root sysRoot) {
		bin = root.path("/usr/bin")
		if err := os.MkdirAll(bin, 0o755); err != nil {
			t.Fatal(err)
		}
	}, func(o *options) { o.imageEnv = []string{"PATH=" + bin} })
	if err := os.MkdirAll(filepath.Dir(g.opts.dockerSock), 0o755); err != nil {
		t.Fatal(err)
	}
	ln, err := net.Listen("unix", g.opts.dockerSock)
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	writeTestFile(t, filepath.Join(bin, "dockerd"), fakeDockerd, 0o755)
	c, err := ln.Accept() // the check of sandpit-init
	if err != nil {
		t.Fatal(err)
	}
	c.Close()
	time.Sleep(200 * time.Millisecond)
	if g.agent.dockerSup() != nil {
		t.Error("sandpit-init took the socket of a dockerd that runs")
	}
}

// The agent user is not in a group "docker" that comes with dockerd, so the
// socket belongs to the group of the agent user.
func TestLateDockerGroup(t *testing.T) {
	const passwd = "root:x:0:0::/root:/bin/sh\nagent:x:1000:1001::/home/agent:/bin/sh\n"
	for _, c := range []struct {
		name, group, user string
		want              int
	}{
		{"new group", "root:x:0:\nagent:x:1001:\ndocker:x:998:\n", "agent", 1001},
		{"member", "root:x:0:\nagent:x:1001:\ndocker:x:998:agent\n", "agent", 998},
		{"no group", "root:x:0:\nagent:x:1001:\n", "agent", 1001},
		{"root", "root:x:0:\ndocker:x:998:\n", "root", 998},
		{"no user", "root:x:0:\n", "other", -1},
	} {
		root := sysRoot(t.TempDir())
		writeTestFile(t, root.path("/etc/passwd"), passwd, 0o644)
		writeTestFile(t, root.path("/etc/group"), c.group, 0o644)
		a := &agent{sys: root, cfg: guestproto.Config{AgentUser: c.user}}
		if got := a.lateDockerGroup(); got != c.want {
			t.Errorf("%s: group %d, want %d", c.name, got, c.want)
		}
	}
}
