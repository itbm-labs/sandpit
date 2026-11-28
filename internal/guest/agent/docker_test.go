package agent

import (
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/itbm/sandpit/internal/guestproto"
)

// fakeDockerd records its environment, its arguments and fd 3, accepts the
// waiting connection with a small Go-free trick (it only checks that fd 3
// is a socket), and runs until it gets SIGTERM.
const fakeDockerd = `#!/bin/sh
{
  echo "pid=$$"
  echo "listen_pid=$LISTEN_PID"
  echo "listen_fds=$LISTEN_FDS"
  echo "args=$*"
  echo "fd3=$(readlink /proc/$$/fd/3)"
} > "$FAKE_OUT.tmp"
mv "$FAKE_OUT.tmp" "$FAKE_OUT"
trap 'echo stopped >> "$FAKE_OUT"; exit 0' TERM
while :; do sleep 0.05; done
`

func TestDockerLazyStart(t *testing.T) {
	bin := t.TempDir()
	writeTestFile(t, filepath.Join(bin, "dockerd"), fakeDockerd, 0o755)
	out := filepath.Join(t.TempDir(), "dockerd.out")
	cfg := guestproto.Config{
		Docker:     true,
		DockerArgs: []string{"--storage-driver=vfs"},
		Env:        map[string]string{"FAKE_OUT": out},
	}
	g := startGuest(t, cfg, func(o *options) {
		o.imageEnv = []string{"PATH=" + bin + ":/usr/bin:/bin"}
		if err := os.MkdirAll(o.root.path("/bin"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink("/bin/sh", o.root.path("/bin/sh")); err != nil {
			t.Fatal(err)
		}
	})
	// Wait until the boot steps have made the socket.
	deadline := time.Now().Add(5 * time.Second)
	for {
		fi, err := os.Stat(g.opts.dockerSock)
		if err == nil {
			if fi.Mode()&os.ModeSocket == 0 || fi.Mode().Perm() != 0o660 {
				t.Fatalf("bad socket mode %v", fi.Mode())
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("no Docker socket")
		}
		time.Sleep(20 * time.Millisecond)
	}
	// dockerd does not run before the first client.
	time.Sleep(300 * time.Millisecond)
	if _, err := os.Stat(out); err == nil {
		t.Fatal("dockerd started before the first client")
	}
	c, err := net.Dial("unix", g.opts.dockerSock)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	var data string
	for deadline := time.Now().Add(5 * time.Second); ; {
		b, err := os.ReadFile(out)
		if err == nil {
			data = string(b)
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("dockerd did not start; log:\n%s", g.log.String())
		}
		time.Sleep(20 * time.Millisecond)
	}
	vals := map[string]string{}
	for _, line := range strings.Split(strings.TrimSpace(data), "\n") {
		k, v, _ := strings.Cut(line, "=")
		vals[k] = v
	}
	if vals["pid"] == "" || vals["pid"] != vals["listen_pid"] {
		t.Fatalf("LISTEN_PID is not the PID of dockerd: %q", data)
	}
	if vals["listen_fds"] != "1" {
		t.Fatalf("bad LISTEN_FDS: %q", data)
	}
	if vals["args"] != "-H fd:// --iptables=false --ip6tables=false --storage-driver=vfs" {
		t.Fatalf("bad args %q", vals["args"])
	}
	if !strings.HasPrefix(vals["fd3"], "socket:[") {
		t.Fatalf("fd 3 is %q", vals["fd3"])
	}
	pid, _ := strconv.Atoi(vals["pid"])
	if g.agent.docker == nil || g.agent.docker.pidOf() != pid {
		t.Fatal("the agent does not know the dockerd PID")
	}
	logData := readTestFile(t, g.opts.dockerLog)
	if !strings.Contains(logData, "starting dockerd") {
		t.Fatalf("bad dockerd log %q", logData)
	}
	g.stop()
	if b, _ := os.ReadFile(out); !strings.Contains(string(b), "stopped") {
		t.Fatalf("dockerd did not get SIGTERM: %q", b)
	}
}
