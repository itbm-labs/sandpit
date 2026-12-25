//go:build linux

package agent

import (
	"net"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/itbm-labs/sandpit/internal/guest/runcwrap"
	"github.com/itbm-labs/sandpit/internal/guestproto"
	"github.com/itbm-labs/sandpit/internal/waittest"
)

// fakeDockerd records its environment, its arguments and fd 3, accepts the
// waiting connection with a small Go-free trick (it only checks that fd 3
// is a socket), and runs until it gets SIGTERM. It shows its record only
// when it can take the signal, because a test can stop the guest at once.
const fakeDockerd = `#!/bin/sh
trap 'echo stopped >> "$FAKE_OUT"; exit 0' TERM
{
  echo "pid=$$"
  echo "listen_pid=$LISTEN_PID"
  echo "listen_fds=$LISTEN_FDS"
  echo "args=$*"
  echo "fd3=$(readlink /proc/$$/fd/3)"
  echo "path=$PATH"
  echo "notify=$NOTIFY_SOCKET"
} > "$FAKE_OUT.tmp"
mv "$FAKE_OUT.tmp" "$FAKE_OUT"
while :; do sleep 0.05; done
`

// fakeIPTables records its arguments in ipt.log at the top of the test
// root (the program is in <root>/usr/sbin). It exits with the code in
// ipt.code when that file exists.
const fakeIPTables = `#!/bin/sh
root="${0%/*}/../.."
echo "${0##*/} $*" >> "$root/ipt.log"
[ -f "$root/ipt.code" ] && exit "$(cat "$root/ipt.code")"
exit 0
`

// dockerTest is a guest with Docker on, a fake dockerd in the image PATH,
// and /bin/sh in the test root.
type dockerTest struct {
	*testGuest
	out string // the record of the fake dockerd
}

// startDockerGuest starts a guest with Docker on. setup can add files to
// the test root before the agent starts, and opts can change the options.
func startDockerGuest(t *testing.T, cfg guestproto.Config, setup func(root sysRoot), opts ...func(*options)) *dockerTest {
	t.Helper()
	bin := t.TempDir()
	writeTestFile(t, filepath.Join(bin, "dockerd"), fakeDockerd, 0o755)
	out := filepath.Join(t.TempDir(), "dockerd.out")
	cfg.Docker = true
	cfg.Env = map[string]string{"FAKE_OUT": out}
	g := startGuest(t, cfg, func(o *options) {
		o.imageEnv = []string{"PATH=" + bin + ":/usr/bin:/bin"}
		if err := os.MkdirAll(o.root.path("/bin"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink("/bin/sh", o.root.path("/bin/sh")); err != nil {
			t.Fatal(err)
		}
		if setup != nil {
			setup(o.root)
		}
		for _, f := range opts {
			f(o)
		}
	})
	return &dockerTest{testGuest: g, out: out}
}

// waitSocket waits until the boot steps have made the Docker socket. The
// file comes before its mode and before listen, so the log line tells that
// the socket is ready.
func (g *dockerTest) waitSocket() {
	g.t.Helper()
	waittest.Until(g.t, "the guest makes the Docker socket", func() bool {
		return strings.Contains(g.log.String(), "dockerd starts on the first use")
	})
	fi, err := os.Stat(g.opts.dockerSock)
	if err != nil {
		g.t.Fatalf("no Docker socket: %v; log:\n%s", err, g.log.String())
	}
	if fi.Mode()&os.ModeSocket == 0 || fi.Mode().Perm() != 0o660 {
		g.t.Fatalf("bad socket mode %v", fi.Mode())
	}
}

// startDockerd connects to the Docker socket and returns the record of
// the fake dockerd. The cleanup closes the connection.
func (g *dockerTest) startDockerd() map[string]string {
	g.t.Helper()
	c, err := net.Dial("unix", g.opts.dockerSock)
	if err != nil {
		g.t.Fatal(err)
	}
	g.t.Cleanup(func() { c.Close() })
	return g.waitDockerd()
}

// waitDockerd waits for the start of the fake dockerd, and returns its
// record.
func (g *dockerTest) waitDockerd() map[string]string {
	g.t.Helper()
	var data string
	for deadline := time.Now().Add(5 * time.Second); ; {
		b, err := os.ReadFile(g.out)
		if err == nil {
			data = string(b)
			break
		}
		if time.Now().After(deadline) {
			g.t.Fatalf("dockerd did not start; log:\n%s", g.log.String())
		}
		time.Sleep(20 * time.Millisecond)
	}
	vals := map[string]string{}
	for _, line := range strings.Split(strings.TrimSpace(data), "\n") {
		k, v, _ := strings.Cut(line, "=")
		vals[k] = v
	}
	return vals
}

func TestDockerLazyStart(t *testing.T) {
	g := startDockerGuest(t, guestproto.Config{DockerArgs: []string{"--storage-driver=vfs"}}, nil)
	g.waitSocket()
	// dockerd does not run before the first client.
	time.Sleep(300 * time.Millisecond)
	if _, err := os.Stat(g.out); err == nil {
		t.Fatal("dockerd started before the first client")
	}
	vals := g.startDockerd()
	if vals["pid"] == "" || vals["pid"] != vals["listen_pid"] {
		t.Fatalf("LISTEN_PID is not the PID of dockerd: %q", vals)
	}
	if vals["listen_fds"] != "1" {
		t.Fatalf("bad LISTEN_FDS: %q", vals)
	}
	// With no registry mirror, the arguments come only from the config:
	// the agent adds no flags.
	if vals["args"] != "-H fd:// --storage-driver=vfs" {
		t.Fatalf("bad args %q", vals["args"])
	}
	if !strings.HasPrefix(vals["fd3"], "socket:[") {
		t.Fatalf("fd 3 is %q", vals["fd3"])
	}
	// With no network steps, dockerd has the PATH of the image.
	if strings.Contains(vals["path"], dockerBinDir) {
		t.Fatalf("PATH %q has %s with no legacy iptables step", vals["path"], dockerBinDir)
	}
	pid, _ := strconv.Atoi(vals["pid"])
	if d := g.agent.dockerSup(); d == nil || d.pidOf() != pid {
		t.Fatal("the agent does not know the dockerd PID")
	}
	logData := readTestFile(t, g.opts.dockerLog)
	if !strings.Contains(logData, "starting dockerd") {
		t.Fatalf("bad dockerd log %q", logData)
	}
	if l := g.call(guestproto.Request{Op: guestproto.OpHello}).Limited; len(l) != 0 {
		t.Fatalf("hello lists the limits %q with no network steps", l)
	}
	if b, err := os.ReadFile(filepath.Join(g.root, "ipt.log")); err == nil {
		t.Fatalf("an iptables program ran with no network steps: %q", b)
	}
	g.stop()
	if b, _ := os.ReadFile(g.out); !strings.Contains(string(b), "stopped") {
		t.Fatalf("dockerd did not get SIGTERM: %q", b)
	}
}

// setupIPTables puts fake legacy iptables programs in the test root, and
// the switch of IP forwarding with the value 0.
func setupIPTables(t *testing.T, root sysRoot, names ...string) {
	t.Helper()
	for _, n := range names {
		writeTestFile(t, root.path("/usr/sbin/"+n), fakeIPTables, 0o755)
	}
	writeTestFile(t, root.path(ipForwardPath), "0\n", 0o644)
}

// The network steps turn on IP forwarding, add the source NAT rules with
// iptables-legacy, and put the legacy links first in the PATH of dockerd.
func TestDockerNetworkSteps(t *testing.T) {
	cfg := guestproto.Config{
		DockerArgs:           []string{"--iptables=false", "--mtu=1500"},
		DockerSNAT:           true,
		DockerLegacyIPTables: true,
	}
	g := startDockerGuest(t, cfg, func(root sysRoot) {
		setupIPTables(t, root, "iptables-legacy", "iptables-legacy-save", "iptables-legacy-restore")
		// A link of an earlier boot whose program is gone.
		if err := os.MkdirAll(root.path(dockerBinDir), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink("/usr/sbin/ip6tables-legacy", root.path(dockerBinDir+"/ip6tables")); err != nil {
			t.Fatal(err)
		}
	})
	// The steps end before the agent listens, so each answer has them.
	if l := g.call(guestproto.Request{Op: guestproto.OpHello}).Limited; len(l) != 0 {
		t.Fatalf("hello lists the limits %q, want none", l)
	}
	if got := readTestFile(t, filepath.Join(g.root, ipForwardPath)); got != "1\n" {
		t.Errorf("ip_forward = %q, want 1", got)
	}
	want := ""
	for _, proto := range []string{"tcp", "udp"} {
		want += "iptables-legacy " + strings.Join(snatArgs(proto), " ") + "\n"
	}
	if got := readTestFile(t, filepath.Join(g.root, "ipt.log")); got != want {
		t.Errorf("iptables calls:\n%s\nwant:\n%s", got, want)
	}
	if want := "-t nat -A POSTROUTING -o eth0 -p tcp -j SNAT --to-source 192.168.127.2"; strings.Join(snatArgs("tcp"), " ") != want {
		t.Errorf("SNAT rule %q, want %q", snatArgs("tcp"), want)
	}
	links := map[string]string{
		"iptables":         "/usr/sbin/iptables-legacy",
		"iptables-save":    "/usr/sbin/iptables-legacy-save",
		"iptables-restore": "/usr/sbin/iptables-legacy-restore",
	}
	entries, err := os.ReadDir(g.agent.sys.path(dockerBinDir))
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != len(links) {
		t.Errorf("%s has %d entries, want %d (the stale ip6tables link must go)", dockerBinDir, len(entries), len(links))
	}
	for name, target := range links {
		if got, err := os.Readlink(g.agent.sys.path(dockerBinDir + "/" + name)); err != nil || got != target {
			t.Errorf("link %s -> %q (%v), want %s", name, got, err, target)
		}
	}
	g.waitSocket()
	vals := g.startDockerd()
	if vals["args"] != "-H fd:// --iptables=false --mtu=1500" {
		t.Errorf("bad args %q", vals["args"])
	}
	if !strings.HasPrefix(vals["path"], dockerBinDir+":") {
		t.Errorf("the PATH of dockerd %q does not start with %s", vals["path"], dockerBinDir)
	}
	if l := g.call(guestproto.Request{Op: guestproto.OpHealth}).Limited; len(l) != 0 {
		t.Errorf("health lists the limits %q, want none", l)
	}
}

// A template with no iptables-legacy gets the docker-network limit at the
// first answer. dockerd still starts, with the PATH of the image.
func TestDockerNoLegacyIPTables(t *testing.T) {
	cfg := guestproto.Config{DockerSNAT: true, DockerLegacyIPTables: true}
	g := startDockerGuest(t, cfg, func(root sysRoot) {
		writeTestFile(t, root.path(ipForwardPath), "0\n", 0o644)
	})
	want := []string{guestproto.LimitedDockerNetwork}
	for _, op := range []string{guestproto.OpHello, guestproto.OpHealth} {
		if l := g.call(guestproto.Request{Op: op}).Limited; !slices.Equal(l, want) {
			t.Errorf("%s lists the limits %q, want %q", op, l, want)
		}
	}
	if got := readTestFile(t, filepath.Join(g.root, ipForwardPath)); got != "0\n" {
		t.Errorf("ip_forward = %q with no iptables-legacy, want 0", got)
	}
	if g.agent.sys.exists(dockerBinDir) {
		t.Errorf("%s exists with no iptables-legacy", dockerBinDir)
	}
	if !strings.Contains(g.log.String(), "no iptables-legacy") {
		t.Errorf("the log does not tell about iptables-legacy:\n%s", g.log.String())
	}
	g.waitSocket()
	vals := g.startDockerd()
	if strings.Contains(vals["path"], dockerBinDir) {
		t.Errorf("PATH %q has %s", vals["path"], dockerBinDir)
	}
}

// A failed source NAT rule gives the docker-network limit. The links are
// still made.
func TestDockerSNATFails(t *testing.T) {
	cfg := guestproto.Config{DockerSNAT: true, DockerLegacyIPTables: true}
	g := startDockerGuest(t, cfg, func(root sysRoot) {
		setupIPTables(t, root, "iptables-legacy")
		writeTestFile(t, root.path("/ipt.code"), "3", 0o644)
	})
	if l := g.call(guestproto.Request{Op: guestproto.OpHello}).Limited; !slices.Equal(l, []string{guestproto.LimitedDockerNetwork}) {
		t.Errorf("hello lists the limits %q, want docker-network", l)
	}
	if !strings.Contains(g.log.String(), "exited with code 3") {
		t.Errorf("the log does not tell the exit code:\n%s", g.log.String())
	}
	if got, err := os.Readlink(g.agent.sys.path(dockerBinDir + "/iptables")); err != nil || got != "/usr/sbin/iptables-legacy" {
		t.Errorf("iptables link %q (%v)", got, err)
	}
	// One failed rule stops the steps of the rule: no UDP rule follows.
	if got := readTestFile(t, filepath.Join(g.root, "ipt.log")); strings.Count(got, "\n") != 1 {
		t.Errorf("iptables calls after a failure:\n%s", got)
	}
}

// The link of the runc wrapper is there when the config asks for its work,
// also with no iptables programs. The boot removes the CA files of the
// containers of an earlier boot.
func TestDockerRuncLink(t *testing.T) {
	stale := runcwrap.StoreDir + "/old/ca-certificates.crt"
	for name, cfg := range map[string]guestproto.Config{
		"CA":       {DockerContainerCA: true},
		"announce": {DockerAnnounce: true},
		"off":      {},
	} {
		t.Run(name, func(t *testing.T) {
			g := startDockerGuest(t, cfg, func(root sysRoot) {
				writeTestFile(t, root.path(stale), "old", 0o644)
				writeTestFile(t, root.path(dockerBinDir+"/runc"), "an old copy", 0o755)
			})
			g.waitSocket()
			vals := g.startDockerd()
			link := g.agent.sys.path(dockerBinDir + "/runc")
			if name == "off" {
				if _, err := os.Lstat(link); err == nil {
					t.Error("the runc link is there with the settings off")
				}
				if strings.Contains(vals["path"], dockerBinDir) {
					t.Errorf("PATH %q has %s", vals["path"], dockerBinDir)
				}
			} else {
				exe, err := os.Executable()
				if err != nil {
					t.Fatal(err)
				}
				if got, err := os.Readlink(link); err != nil || got != exe {
					t.Errorf("the runc link goes to %q (%v), want %s", got, err, exe)
				}
				if !strings.HasPrefix(vals["path"], dockerBinDir+":") {
					t.Errorf("the PATH of dockerd %q does not start with %s", vals["path"], dockerBinDir)
				}
			}
			if g.agent.sys.exists(runcwrap.StoreDir) {
				t.Errorf("%s of an earlier boot is still there", runcwrap.StoreDir)
			}
		})
	}
}

// The links are not made through a symbolic link in the path of their
// folder, for example to a host folder.
func TestDockerLinksRefuseSymlink(t *testing.T) {
	outside := t.TempDir()
	cfg := guestproto.Config{DockerLegacyIPTables: true, DockerContainerCA: true}
	g := startDockerGuest(t, cfg, func(root sysRoot) {
		setupIPTables(t, root, "iptables-legacy")
		if err := os.MkdirAll(root.path("/var/lib"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(outside, root.path("/var/lib/sandpit")); err != nil {
			t.Fatal(err)
		}
	})
	if l := g.call(guestproto.Request{Op: guestproto.OpHello}).Limited; !slices.Equal(l, []string{guestproto.LimitedDockerNetwork}) {
		t.Errorf("hello lists the limits %q, want docker-network", l)
	}
	if entries, _ := os.ReadDir(outside); len(entries) != 0 {
		t.Errorf("the links went through the symbolic link: %v", entries)
	}
	// No SNAT step: IP forwarding stays off.
	if got := readTestFile(t, filepath.Join(g.root, ipForwardPath)); got != "0\n" {
		t.Errorf("ip_forward = %q with no SNAT step", got)
	}
	g.waitSocket()
	if vals := g.startDockerd(); strings.Contains(vals["path"], dockerBinDir) {
		t.Errorf("PATH %q has %s after a failed link step", vals["path"], dockerBinDir)
	}
}

// The boot removes the pid files and the state folders of an earlier
// dockerd and containerd. It keeps other files, mount points, and the
// targets of symbolic links.
func TestCleanDockerState(t *testing.T) {
	root := sysRoot(t.TempDir())
	outside := t.TempDir()
	writeTestFile(t, filepath.Join(outside, "keep"), "host data", 0o644)
	for _, p := range []string{
		"/run/docker.pid",
		"/run/docker/containerd/containerd.pid",
		"/run/docker/netns/default",
		"/run/containerd/io.containerd.runtime.v2.task/moby/abc/config.json",
		"/run/containerd/containerd.sock.ttrpc",
		"/run/containerd/mnt/rootfs/file",
		"/var/run/docker.pid",
	} {
		writeTestFile(t, root.path(p), "x", 0o644)
	}
	writeTestFile(t, root.path("/run/other.pid"), "x", 0o644)
	writeTestFile(t, root.path("/run/sandpit/agent.sock"), "x", 0o644)
	if err := os.Symlink(outside, root.path("/run/docker/link")); err != nil {
		t.Fatal(err)
	}
	log := &testWriter{}
	a := &agent{sys: root, log: newLogger(log)}
	r, err := os.OpenRoot(root.path("/"))
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	c := stateCleaner{root: r, sys: root, mounts: map[string]bool{root.path("/run/containerd/mnt"): true}}
	fi, err := realDir(r, "run")
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range dockerStateNames {
		c.remove("run/"+name, statDev(fi), 0)
	}
	for _, gone := range []string{"/run/docker.pid", "/run/docker", "/run/containerd/io.containerd.runtime.v2.task", "/run/containerd/containerd.sock.ttrpc"} {
		if root.exists(gone) {
			t.Errorf("%s is still there", gone)
		}
	}
	// The mount point and its contents stay, and so its parent stays.
	if !root.exists("/run/containerd/mnt/rootfs/file") {
		t.Error("the clean-up went into a mount point")
	}
	if c.kept == 0 || c.removed == 0 {
		t.Errorf("removed %d, kept %d", c.removed, c.kept)
	}
	if !root.exists("/run/other.pid") || !root.exists("/run/sandpit/agent.sock") {
		t.Error("the clean-up removed other files of /run")
	}
	if readTestFile(t, filepath.Join(outside, "keep")) != "host data" {
		t.Error("the clean-up followed a symbolic link")
	}

	// The boot step itself: /var/run is a real folder here, so its pid
	// file goes too.
	a.cleanDockerState()
	if root.exists("/var/run/docker.pid") {
		t.Error("/var/run/docker.pid is still there")
	}
	if !strings.Contains(log.String(), "files and folders of an old dockerd") {
		t.Errorf("log:\n%s", log.String())
	}

	// A /var/run that is a link to another folder is not cleaned.
	writeTestFile(t, filepath.Join(outside, "docker.pid"), "x", 0o644)
	if err := os.RemoveAll(root.path("/var/run")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, root.path("/var/run")); err != nil {
		t.Fatal(err)
	}
	a.cleanDockerState()
	if _, err := os.Stat(filepath.Join(outside, "docker.pid")); err != nil {
		t.Errorf("the clean-up went through the /var/run link: %v", err)
	}
}

// The state of an earlier dockerd is gone before the agent listens.
func TestDockerBootCleansState(t *testing.T) {
	g := startDockerGuest(t, guestproto.Config{}, func(root sysRoot) {
		writeTestFile(t, root.path("/var/run/docker.pid"), "11", 0o644)
		writeTestFile(t, root.path("/run/containerd/containerd.pid"), "12", 0o644)
	})
	for _, p := range []string{"/var/run/docker.pid", "/run/containerd"} {
		if g.agent.sys.exists(p) {
			t.Errorf("%s is still there after the boot", p)
		}
	}
}

func TestWithPathFirst(t *testing.T) {
	env := []string{"A=1", "PATH=/usr/bin:/bin"}
	got := withPathFirst(env, "/x")
	if !slices.Equal(got, []string{"A=1", "PATH=/x:/usr/bin:/bin"}) || env[1] != "PATH=/usr/bin:/bin" {
		t.Errorf("withPathFirst = %q (input %q)", got, env)
	}
	if got := withPathFirst([]string{"A=1"}, "/x"); !slices.Equal(got, []string{"A=1", "PATH=/x:" + defaultPath}) {
		t.Errorf("withPathFirst with no PATH = %q", got)
	}
}

const testMirrorURL = "http://registry.sandpit.internal:5000"

// mirrorAgent returns an agent with a test root and the registry mirror
// URL in its config.
func mirrorAgent(t *testing.T, mirrorURL string) (*agent, sysRoot, *testWriter) {
	t.Helper()
	root := sysRoot(t.TempDir())
	log := &testWriter{}
	return &agent{sys: root, log: newLogger(log), cfg: guestproto.Config{RegistryMirror: mirrorURL}}, root, log
}

const mirrorHostsPath = mirrorHostsDir + "/" + mirrorHostsName

// A guest with Docker and the mirror writes hosts.toml before the agent
// listens, and dockerd gets the mirror flags after the flags of the
// backend.
func TestDockerMirror(t *testing.T) {
	cfg := guestproto.Config{DockerArgs: []string{"--mtu=1500"}, RegistryMirror: testMirrorURL}
	g := startDockerGuest(t, cfg, nil)
	want := mirrorMarker + "\n" +
		"# Docker Engine sends image pulls for all registries to the Sandpit\n" +
		"# registry mirror first. When the mirror does not have an image, Docker\n" +
		"# Engine pulls it from the registry itself.\n" +
		"[host.\"http://registry.sandpit.internal:5000\"]\n" +
		"  capabilities = [\"pull\", \"resolve\"]\n"
	if got := readTestFile(t, g.agent.sys.path(mirrorHostsPath)); got != want {
		t.Errorf("hosts.toml:\n%s\nwant:\n%s", got, want)
	}
	if fi, err := os.Stat(g.agent.sys.path(mirrorHostsPath)); err != nil || fi.Mode().Perm() != 0o644 {
		t.Errorf("hosts.toml mode %v (%v), want 0644", fi.Mode(), err)
	}
	g.waitSocket()
	vals := g.startDockerd()
	if want := "-H fd:// --mtu=1500 --registry-mirror=http://registry.sandpit.internal:5000 --insecure-registry=registry.sandpit.internal:5000"; vals["args"] != want {
		t.Errorf("args %q, want %q", vals["args"], want)
	}
}

// hosts.toml cases: a new file, a file of an earlier boot, a file of the
// template, links, and the mirror turned off.
func TestConfigureMirrorHosts(t *testing.T) {
	marked := mirrorMarker + "\n[host.\"http://old.example:5000\"]\n"
	template := "[host.\"https://mirror.corp.example\"]\n  capabilities = [\"pull\"]\n"
	cases := []struct {
		name  string
		url   string
		setup func(t *testing.T, root sysRoot, outside string)
		// want is the content of hosts.toml after the step, or "" when
		// the file must not exist.
		want string
		// log must be in the log.
		log string
		// outside, when set, is the content that the file outside the
		// root must keep.
		outside string
	}{
		{name: "new file", url: testMirrorURL, want: string(mirrorHostsTOML(&url.URL{Scheme: "http", Host: "registry.sandpit.internal:5000"})), log: "sends image pulls to the registry mirror"},
		{name: "file of an earlier boot", url: testMirrorURL,
			setup: func(t *testing.T, root sysRoot, _ string) {
				writeTestFile(t, root.path(mirrorHostsPath), marked, 0o600)
			},
			want: string(mirrorHostsTOML(&url.URL{Scheme: "http", Host: "registry.sandpit.internal:5000"}))},
		{name: "file of the template", url: testMirrorURL,
			setup: func(t *testing.T, root sysRoot, _ string) {
				writeTestFile(t, root.path(mirrorHostsPath), template, 0o644)
			},
			want: template, log: "kept " + mirrorHostsPath + " of the template"},
		{name: "marker not on the first line", url: testMirrorURL,
			setup: func(t *testing.T, root sysRoot, _ string) {
				writeTestFile(t, root.path(mirrorHostsPath), "# x\n"+marked, 0o644)
			},
			want: "# x\n" + marked, log: "kept"},
		{name: "file is a link", url: testMirrorURL,
			setup: func(t *testing.T, root sysRoot, outside string) {
				writeTestFile(t, filepath.Join(outside, "hosts.toml"), marked, 0o644)
				if err := os.MkdirAll(root.path(mirrorHostsDir), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(filepath.Join(outside, "hosts.toml"), root.path(mirrorHostsPath)); err != nil {
					t.Fatal(err)
				}
			},
			want: marked, log: "kept", outside: marked},
		{name: "folder is a link", url: testMirrorURL,
			setup: func(t *testing.T, root sysRoot, outside string) {
				if err := os.MkdirAll(root.path("/etc"), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(outside, root.path("/etc/docker")); err != nil {
					t.Fatal(err)
				}
			},
			log: "is not a folder"},
		{name: "mirror off removes the file of an earlier boot", url: "",
			setup: func(t *testing.T, root sysRoot, _ string) {
				writeTestFile(t, root.path(mirrorHostsPath), marked, 0o644)
			},
			log: "removed " + mirrorHostsPath},
		{name: "mirror off keeps the file of the template", url: "",
			setup: func(t *testing.T, root sysRoot, _ string) {
				writeTestFile(t, root.path(mirrorHostsPath), template, 0o644)
			},
			want: template},
		{name: "bad URL", url: "http://registry.sandpit.internal:5000/x",
			setup: func(t *testing.T, root sysRoot, _ string) {
				writeTestFile(t, root.path(mirrorHostsPath), marked, 0o644)
			},
			log: "the registry mirror is off"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			a, root, log := mirrorAgent(t, tc.url)
			outside := t.TempDir()
			if tc.setup != nil {
				tc.setup(t, root, outside)
			}
			a.configureMirror(nil)
			if tc.want == "" {
				if _, err := os.Lstat(root.path(mirrorHostsPath)); err == nil {
					t.Errorf("%s exists:\n%s", mirrorHostsPath, readTestFile(t, root.path(mirrorHostsPath)))
				}
			} else {
				got, err := os.ReadFile(root.path(mirrorHostsPath))
				if err != nil || string(got) != tc.want {
					t.Errorf("hosts.toml = %q (%v), want %q", got, err, tc.want)
				}
			}
			if tc.outside != "" {
				if got := readTestFile(t, filepath.Join(outside, "hosts.toml")); got != tc.outside {
					t.Errorf("the file outside the root changed: %q", got)
				}
			}
			if entries, _ := os.ReadDir(outside); tc.outside == "" && len(entries) != 0 {
				t.Errorf("the step wrote outside the root: %v", entries)
			}
			if tc.log != "" && !strings.Contains(log.String(), tc.log) {
				t.Errorf("the log does not have %q:\n%s", tc.log, log.String())
			}
			if root.exists(mirrorHostsDir + "/" + mirrorTemp) {
				t.Error("the temporary file is still there")
			}
		})
	}
}

// The mirror flags of dockerd, with and without a dockerd configuration
// file.
func TestConfigureMirrorFlags(t *testing.T) {
	const (
		mirrorFlag   = "--registry-mirror=http://registry.sandpit.internal:5000"
		insecureFlag = "--insecure-registry=registry.sandpit.internal:5000"
	)
	cases := []struct {
		name   string
		url    string
		args   []string
		config map[string]string // guest path to content
		want   []string
		log    string
	}{
		{name: "no file", url: testMirrorURL, want: []string{mirrorFlag, insecureFlag}},
		{name: "other keys", url: testMirrorURL, config: map[string]string{dockerConfigFile: `{"debug": true}`}, want: []string{mirrorFlag, insecureFlag}},
		{name: "file sets registry-mirrors", url: testMirrorURL,
			config: map[string]string{dockerConfigFile: `{"registry-mirrors": ["https://m.example"]}`},
			want:   []string{insecureFlag}, log: "sets registry-mirrors"},
		{name: "file sets insecure-registries", url: testMirrorURL,
			config: map[string]string{dockerConfigFile: `{"insecure-registries": ["r.example:5000"]}`},
			want:   []string{mirrorFlag}, log: "sets insecure-registries"},
		{name: "file sets both", url: testMirrorURL,
			config: map[string]string{dockerConfigFile: `{"registry-mirrors": [], "insecure-registries": []}`}},
		{name: "file is not JSON", url: testMirrorURL, config: map[string]string{dockerConfigFile: `{`}, log: "not a JSON object"},
		{name: "file is too large", url: testMirrorURL,
			config: map[string]string{dockerConfigFile: `{"a": "` + strings.Repeat("x", maxDockerConfig) + `"}`}, log: "larger than"},
		{name: "config-file flag", url: testMirrorURL, args: []string{"--config-file=/srv/dockerd.json"},
			config: map[string]string{
				dockerConfigFile:    `{"registry-mirrors": [], "insecure-registries": []}`,
				"/srv/dockerd.json": `{"registry-mirrors": []}`,
			},
			want: []string{insecureFlag}},
		{name: "config-file flag with a separate value", url: testMirrorURL, args: []string{"--config-file", "/srv/dockerd.json"},
			config: map[string]string{"/srv/dockerd.json": `{"insecure-registries": []}`},
			want:   []string{mirrorFlag}},
		{name: "flags already there", url: testMirrorURL, args: []string{mirrorFlag, insecureFlag}},
		{name: "https mirror", url: "https://mirror.example", want: []string{"--registry-mirror=https://mirror.example"}},
		{name: "no mirror", url: ""},
		{name: "bad URL", url: "ftp://registry.sandpit.internal:5000", log: "the registry mirror is off"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			a, root, log := mirrorAgent(t, tc.url)
			for p, content := range tc.config {
				writeTestFile(t, root.path(p), content, 0o644)
			}
			got := a.configureMirror(tc.args)
			if !slices.Equal(got, tc.want) {
				t.Errorf("flags %q, want %q", got, tc.want)
			}
			if tc.log != "" && !strings.Contains(log.String(), tc.log) {
				t.Errorf("the log does not have %q:\n%s", tc.log, log.String())
			}
		})
	}
}

func TestParseMirrorURL(t *testing.T) {
	good := map[string]string{
		"http://registry.sandpit.internal:5000":  "http://registry.sandpit.internal:5000",
		"http://registry.sandpit.internal:5000/": "http://registry.sandpit.internal:5000",
		"https://mirror.example":                 "https://mirror.example",
	}
	for in, want := range good {
		u, err := parseMirrorURL(in)
		if err != nil || u.String() != want {
			t.Errorf("parseMirrorURL(%q) = %v, %v; want %s", in, u, err, want)
		}
	}
	for _, in := range []string{
		"", "registry.sandpit.internal:5000", "ftp://r.example", "http://", "http://R.example",
		"http://user@r.example", "http://r.example/v2", "http://r.example?x=1", "http://r.example#f",
		"http://r.example:", "http://r.example:0", "http://r.example:65536", "http://r.example:050",
		"http://[::1]:5000", "http://r\".example", "http://r.example:5000\n[host]",
	} {
		if u, err := parseMirrorURL(in); err == nil {
			t.Errorf("parseMirrorURL(%q) = %v, want an error", in, u)
		}
	}
}
