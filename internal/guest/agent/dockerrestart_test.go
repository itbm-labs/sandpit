//go:build linux

package agent

import (
	"fmt"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/itbm-labs/sandpit/internal/guestproto"
)

// The files are short forms of the files of Docker Engine 29.
func TestRestartInfo(t *testing.T) {
	host := func(policy, more string) string {
		return `{"NetworkMode":"bridge","RestartPolicy":{"Name":"` + policy + `","MaximumRetryCount":0}` + more + `}`
	}
	const (
		stopped  = `{"State":{"Running":false,"ExitCode":0},"HasBeenManuallyStopped":false,"HasBeenStartedBefore":true}`
		byUser   = `{"State":{"Running":false,"ExitCode":137},"HasBeenManuallyStopped":true,"HasBeenStartedBefore":true}`
		failed   = `{"State":{"Running":false,"ExitCode":143},"HasBeenStartedBefore":true}`
		running  = `{"State":{"Running":true,"ExitCode":0},"HasBeenStartedBefore":true}`
		created  = `{"State":{"Running":false},"HasBeenStartedBefore":false}`
		bindings = `,"PortBindings":{"80/tcp":[{"HostIp":"","HostPort":"8080"},{"HostIp":"::1","HostPort":"9000-9002"}],"53/udp":[{"HostPort":"53"}],"81/tcp":[{"HostPort":""}],"82/tcp":null}`
	)
	for _, c := range []struct {
		name, host, config string
		restarts           bool
		ports              []uint16
		hostNet            bool
	}{
		{"always", host("always", ""), stopped, true, nil, false},
		{"always, stopped by the user", host("always", ""), byUser, true, nil, false},
		{"unless-stopped", host("unless-stopped", bindings), stopped, true, []uint16{8080, 9000, 9001, 9002}, false},
		{"unless-stopped, stopped by the user", host("unless-stopped", bindings), byUser, false, nil, false},
		{"on-failure with no failure", host("on-failure", ""), stopped, false, nil, false},
		{"on-failure", host("on-failure", ""), failed, true, nil, false},
		{"on-failure, killed with the sandbox", host("on-failure", ""), running, true, nil, false},
		{"no policy", host("no", bindings), running, false, nil, false},
		{"empty policy", host("", ""), running, false, nil, false},
		{"never started", host("always", bindings), created, false, nil, false},
		{"host network", strings.Replace(host("always", ""), "bridge", "host", 1), stopped, true, nil, true},
		{"bad host file", `{`, stopped, false, nil, false},
		{"bad config file", host("always", ""), `[]`, false, nil, false},
	} {
		restarts, ports, hostNet := restartInfo([]byte(c.host), []byte(c.config))
		slices.Sort(ports)
		if restarts != c.restarts || !slices.Equal(ports, c.ports) || hostNet != c.hostNet {
			t.Errorf("%s: %v %v %v", c.name, restarts, ports, hostNet)
		}
	}
}

func FuzzRestartInfo(f *testing.F) {
	f.Add(`{"NetworkMode":"host","RestartPolicy":{"Name":"always"},"PortBindings":{"1/tcp":[{"HostPort":"1-65535"}]}}`,
		`{"State":{"Running":true},"HasBeenStartedBefore":true}`)
	f.Add(`{"RestartPolicy":{"Name":"always"},"PortBindings":{"1":[{"HostPort":"65535-65535"},{"HostPort":"9-3"},{"HostPort":"-"}]}}`,
		`{"HasBeenStartedBefore":true}`)
	f.Fuzz(func(t *testing.T, host, config string) {
		restarts, ports, hostNet := restartInfo([]byte(host), []byte(config))
		if !restarts && (len(ports) > 0 || hostNet) {
			t.Error("ports of a container that does not start")
		}
		if len(ports) > maxRestartPorts || slices.Contains(ports, 0) {
			t.Errorf("%d ports", len(ports))
		}
	})
}

func TestDockerDataRoot(t *testing.T) {
	dir := t.TempDir()
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	check := func(want string, args ...string) {
		t.Helper()
		if got := dockerDataRoot(root, args); got != want {
			t.Errorf("args %q: %s, want %s", args, got, want)
		}
	}
	check("/var/lib/docker")
	writeTestFile(t, filepath.Join(dir, "etc/docker/daemon.json"), `{"data-root":"/data/docker/","x":1}`, 0o644)
	check("/data/docker")
	check("/a", "--data-root", "/a")
	check("/b", "--data-root=/b")
	check("/var/lib/docker", "--config-file=/none")
	writeTestFile(t, filepath.Join(dir, "etc/docker/daemon.json"), `{"data-root":"relative"}`, 0o644)
	check("/var/lib/docker")
}

// addContainer makes the files of a container in the test root.
func addContainer(t *testing.T, root sysRoot, id, policy string, port uint16) {
	t.Helper()
	dir := root.path("/var/lib/docker/containers/" + id)
	writeTestFile(t, filepath.Join(dir, "hostconfig.json"), fmt.Sprintf(
		`{"RestartPolicy":{"Name":%q},"PortBindings":{"80/tcp":[{"HostPort":"%d"}]}}`, policy, port), 0o600)
	writeTestFile(t, filepath.Join(dir, "config.v2.json"), `{"State":{},"HasBeenStartedBefore":true}`, 0o600)
}

// A container with a restart policy starts dockerd with no client. A
// connection to its port waits until dockerd has started it.
func TestDockerRestartPolicy(t *testing.T) {
	port, other := freePort(t), freePort(t)
	g := startDockerGuest(t, guestproto.Config{}, func(root sysRoot) {
		addContainer(t, root, "c1", "unless-stopped", port)
		addContainer(t, root, "c2", "no", other)
		writeTestFile(t, root.path("/var/lib/docker/containers/file"), "x", 0o600)
	})
	vals := g.waitDockerd()
	if log := g.log.String(); !strings.Contains(log, "the sandbox starts, and 1 containers have a restart policy: started dockerd") {
		t.Errorf("log:\n%s", log)
	}
	// A port of another container gets its answer at once.
	start := time.Now()
	if _, err := openForward(g.testGuest, other); err == nil || time.Since(start) > 5*time.Second {
		t.Errorf("forward to another port: %v after %v", err, time.Since(start))
	}

	type result struct {
		fc  *guestproto.ForwardConn
		err error
	}
	forward := func() chan result {
		ch := make(chan result, 1)
		go func() {
			fc, err := openForward(g.testGuest, port)
			ch <- result{fc, err}
		}()
		return ch
	}
	ch := forward()
	select {
	case r := <-ch:
		t.Fatalf("the forward did not wait: %v", r.err)
	case <-time.After(500 * time.Millisecond):
	}
	ln, err := net.ListenTCP("tcp4", net.TCPAddrFromAddrPort(netip.AddrPortFrom(loopback4, port)))
	if err != nil {
		t.Fatal(err)
	}
	r := <-ch
	if r.err != nil {
		t.Fatalf("the forward failed: %v", r.err)
	}
	r.fc.Close()
	ln.Close()

	// The container does not listen. The wait ends when dockerd is ready.
	ch = forward()
	time.Sleep(300 * time.Millisecond)
	c, err := net.DialUnix("unixgram", nil, &net.UnixAddr{Net: "unixgram", Name: vals["notify"]})
	if err != nil {
		t.Fatalf("NOTIFY_SOCKET is %q: %v", vals["notify"], err)
	}
	defer c.Close()
	for _, msg := range []string{"STATUS=x", "READY=1\nMAINPID=1"} {
		if _, err := c.Write([]byte(msg)); err != nil {
			t.Fatal(err)
		}
	}
	select {
	case r := <-ch:
		if r.err == nil || !strings.Contains(r.err.Error(), "nothing listens") {
			t.Errorf("forward = %v", r.err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the forward still waits after dockerd is ready")
	}
	start = time.Now()
	if _, err := openForward(g.testGuest, port); err == nil || time.Since(start) > 5*time.Second {
		t.Errorf("a forward after the start of dockerd: %v after %v", err, time.Since(start))
	}
}

// When dockerd stops, sandpit-init starts it again for its containers.
func TestDockerRestartPolicyCrash(t *testing.T) {
	g := startDockerGuest(t, guestproto.Config{}, func(root sysRoot) {
		addContainer(t, root, "c1", "always", 1)
	})
	g.waitDockerd()
	d := g.agent.dockerSup()
	pid := d.pidOf()
	if err := os.Remove(g.out); err != nil {
		t.Fatal(err)
	}
	d.kill()
	vals := g.waitDockerd()
	if vals["pid"] == fmt.Sprint(pid) || !strings.Contains(g.log.String(), "dockerd stopped, and 1 containers have a restart policy") {
		t.Errorf("dockerd %v, log:\n%s", vals, g.log.String())
	}
}

// With no container that must start, dockerd waits for a client.
func TestDockerNoRestartPolicy(t *testing.T) {
	g := startDockerGuest(t, guestproto.Config{}, func(root sysRoot) {
		addContainer(t, root, "c1", "no", 1)
	})
	g.waitSocket()
	time.Sleep(300 * time.Millisecond)
	if _, err := os.Stat(g.out); err == nil {
		t.Error("dockerd started with no client")
	}
	if set := g.agent.restartContainers(nil); set.count != 0 || set.has(1) {
		t.Errorf("restartContainers = %+v", set)
	}
}
