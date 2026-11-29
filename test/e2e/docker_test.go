//go:build e2e

package e2e

import (
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// dockerImage is the image of the containers of TestDocker. The test makes
// it in the sandbox from the BusyBox of the Docker template (Alpine Linux)
// with docker import, so that the test pulls no image from a registry.
const dockerImage = "sandpit-e2e/busybox:1"

// makeImageScript makes dockerImage from the BusyBox and the musl loader
// of the template.
const makeImageScript = `set -e
dir=$(mktemp -d)
mkdir -p "$dir/bin" "$dir/lib" "$dir/tmp"
cp /bin/busybox "$dir/bin/"
cp /lib/ld-musl-*.so.1 "$dir/lib/"
for a in sh cat echo nc nslookup printf sleep timeout wget; do ln -s busybox "$dir/bin/$a"; done
tar -C "$dir" -c . | docker import -c 'CMD ["/bin/sh"]' - ` + dockerImage + `
rm -rf "$dir"
`

// composeFile has two services. web answers HTTP on port 8080, and client
// finds web by its service name.
const composeFile = `name: sandpit-e2e
services:
  web:
    image: ` + dockerImage + `
    command: ["sh", "-c", "while true; do printf 'HTTP/1.0 200 OK\\r\\n\\r\\ncompose-dns-ok\\n' | nc -l -p 8080; done"]
  client:
    image: ` + dockerImage + `
    command: ["sleep", "3600"]
`

// killDockerdScript sends SIGKILL to dockerd, waits until it is gone, and
// checks that its pid file and its state folder stay.
const killDockerdScript = `set -e
pid=$(cat /var/run/docker.pid)
kill -KILL "$pid"
i=0
while kill -0 "$pid" 2>/dev/null; do
  i=$((i + 1))
  [ "$i" -lt 30 ] || { echo "dockerd $pid does not stop" >&2; exit 1; }
  sleep 1
done
test -s /var/run/docker.pid
test -d /var/run/docker
`

// dockerfile builds on dockerImage with one RUN step.
const dockerfile = "FROM " + dockerImage + "\nRUN echo built-by-buildkit > /built.txt\nCMD [\"cat\", \"/built.txt\"]\n"

// TestDocker checks the private Docker Engine of a sandbox: a container
// run, egress from a container on the default bridge network through the
// policy, the names of Compose services on a user-defined network, a
// BuildKit build, images that stay after a stop and a start, the removal of
// the state of a dockerd that got SIGKILL, and the limited features. On
// gVisor the template has no iptables-legacy at the end, and the sandbox
// gets the docker-network limit.
func TestDocker(t *testing.T) {
	d, f := netDaemon(t, nil)
	tpl := DockerTemplate()
	d.PullTemplateRef(t, tpl)
	ws := NewWorkspace(t)
	sb := d.Create(t, "shell", "--template", tpl, "--name", UniqueName("dk"), ws)
	gvisor := Backend() == backendGVisor

	// gVisor runs Docker with extra runsc settings, so docker is limited.
	// A microVM runs the full dockerd. The template has iptables-legacy,
	// so the Docker networks work.
	limited := strList(d.Inspect(t, sb.Name).Limited)
	if slices.Contains(limited, "docker") != gvisor {
		t.Errorf("the limited features are %v; docker limited: want %v", limited, gvisor)
	}
	if slices.Contains(limited, "docker-network") {
		t.Errorf("the limited features are %v; want no docker-network with iptables-legacy in the template", limited)
	}

	// The agent user runs a container.
	d.Sh(t, sb.Name, makeImageScript)
	if out := d.Sh(t, sb.Name, "docker run --rm "+dockerImage+" echo hello-from-a-container"); strings.TrimSpace(out) != "hello-from-a-container" {
		t.Fatalf("docker run printed %q", out)
	}
	if gvisor {
		if out := d.Sh(t, sb.Name, "docker info --format '{{.CgroupVersion}}'"); strings.TrimSpace(out) != "2" {
			t.Errorf("dockerd sees cgroup version %q, want 2", out)
		}
	}

	// A container on the default bridge network connects out through the
	// transparent path of the gateway, and the policy applies.
	rule := d.addRule(t, "allow", "network", "example.com", "--sandbox", sb.Name)
	bridgeGet := func(path string) {
		t.Helper()
		out := d.Sh(t, sb.Name, "docker run --rm "+dockerImage+" wget -q -T 30 -O - http://example.com"+path)
		if e, err := f.ParseEcho(out); err != nil {
			t.Fatalf("the answer from a bridge container: %v", err)
		} else if e.Host != "example.com" || e.Path != path || e.TLS {
			t.Fatalf("the server got the wrong request from a bridge container: %+v", e)
		}
		d.waitRecord(t, sb.Name, recordMatch{Host: "example.com", Decision: "allow", RuleID: rule.Id, PathType: "transparent", Path: path})
	}
	bridgeGet("/from-a-container")
	// No rule allows example.net: its name does not resolve.
	if r := d.Exec(t, sb.Name, "docker", "run", "--rm", dockerImage, "wget", "-q", "-T", "10", "-O", "-", "http://example.net/denied"); r.Code == 0 {
		t.Errorf("a bridge container reached example.net with no rule: %s", r)
	}
	d.waitRecord(t, sb.Name, recordMatch{Host: "example.net", Decision: "deny", PathType: "dns"})
	for _, req := range f.RequestsTo("example.net") {
		if req.Path == "/denied" {
			t.Error("the server got a request that the policy denied")
		}
	}

	// Compose: the services find each other by name on a user-defined
	// network. The DNS server of dockerd needs the legacy iptables.
	writeFile(t, filepath.Join(ws, "compose", "compose.yaml"), composeFile)
	cd := "cd " + filepath.Join(ws, "compose") + " && "
	composeUp(t, d, sb.Name, cd)
	var out string
	Poll(t, 60*time.Second, "client reaches web by name", func() error {
		r := d.Exec(t, sb.Name, "sh", "-c", cd+"docker compose exec -T client wget -q -T 5 -O - http://web:8080/")
		out = r.Stdout
		if r.Code != 0 {
			return &resultError{r}
		}
		return nil
	})
	if strings.TrimSpace(out) != "compose-dns-ok" {
		t.Errorf("web answered %q", out)
	}
	d.Sh(t, sb.Name, cd+"docker compose down -t 1")

	// BuildKit builds an image from the workspace.
	writeFile(t, filepath.Join(ws, "build", "Dockerfile"), dockerfile)
	build := d.Sh(t, sb.Name, "docker buildx build --progress=plain -t sandpit-e2e/built:1 "+filepath.Join(ws, "build")+" 2>&1")
	// The classic builder prints "Step 2/3 : RUN", BuildKit "[2/2] RUN".
	if !strings.Contains(build, "] RUN echo built-by-buildkit") {
		t.Errorf("the build output has no BuildKit step:\n%s", build)
	}
	if out := d.Sh(t, sb.Name, "docker run --rm sandpit-e2e/built:1"); strings.TrimSpace(out) != "built-by-buildkit" {
		t.Errorf("the built image printed %q", out)
	}

	// The images stay on the sandbox disk after a stop and a start. The
	// state of the old dockerd does not stop the new one. A dockerd that
	// gets SIGKILL keeps its pid file and its state folder, as after a
	// crash.
	d.MustRun(t, "exec", "-u", "root", sb.Name, "--", "sh", "-c", killDockerdScript)
	d.MustRun(t, "stop", sb.Name)
	d.MustRun(t, "start", sb.Name)
	// dockerd starts only on the first use of its socket. Before that use,
	// only the boot can remove the old state.
	if r := d.Exec(t, sb.Name, "sh", "-c", "test ! -e /var/run/docker.pid && test ! -e /var/run/docker"); r.Code != 0 {
		t.Errorf("the state of the old dockerd is still there after a restart: %s", r)
	}
	images := d.Sh(t, sb.Name, "docker image ls --format '{{.Repository}}:{{.Tag}}'")
	for _, img := range []string{dockerImage, "sandpit-e2e/built:1"} {
		if !slices.Contains(strings.Fields(images), img) {
			t.Errorf("the image %s is gone after a restart; images:\n%s", img, images)
		}
	}
	if out := d.Sh(t, sb.Name, "docker run --rm sandpit-e2e/built:1"); strings.TrimSpace(out) != "built-by-buildkit" {
		t.Errorf("the built image printed %q after a restart", out)
	}
	bridgeGet("/after-a-restart")

	if !gvisor {
		return
	}
	// With no iptables-legacy in the template, the next boot gives the
	// docker-network limit. Containers with the host network still work.
	d.MustRun(t, "exec", "-u", "root", sb.Name, "--", "sh", "-c",
		"for d in /usr/local/sbin /usr/local/bin /usr/sbin /usr/bin /sbin /bin; do rm -f $d/iptables-legacy; done")
	d.MustRun(t, "stop", sb.Name)
	d.MustRun(t, "start", sb.Name)
	limited = strList(d.Inspect(t, sb.Name).Limited)
	if !slices.Contains(limited, "docker-network") || !slices.Contains(limited, "docker") {
		t.Errorf("the limited features are %v with no iptables-legacy, want docker and docker-network", limited)
	}
	if out := d.MustRun(t, "inspect", sb.Name).Stdout; !strings.Contains(out, "docker-network") {
		t.Errorf("inspect does not show the docker-network limit:\n%s", out)
	}
	if out := d.Sh(t, sb.Name, "docker run --rm --network=host "+dockerImage+" echo host-network-ok"); strings.TrimSpace(out) != "host-network-ok" {
		t.Errorf("a container with the host network printed %q", out)
	}
	if r := d.Exec(t, sb.Name, "docker", "run", "--rm", dockerImage, "timeout", "20", "wget", "-q", "-T", "5", "-O", "-", "http://example.com/no-snat"); r.Code == 0 {
		t.Errorf("a bridge container connected out with no source NAT rule: %s", r)
	}
}

// composeUp starts the Compose services. In gVisor, a container start can
// fail with "bind-mount /proc/<pid>/ns/net -> /var/run/docker/netns/...: no
// such file or directory" (seen once in more than 100 starts). composeUp
// then logs the error and the end of the dockerd log, and tries again.
// "docker compose up" starts only the services that do not run.
func composeUp(t *testing.T, d *Daemon, name, cd string) {
	t.Helper()
	const attempts = 3
	for i := 1; ; i++ {
		r := d.Exec(t, name, "sh", "-c", cd+"docker compose up -d --quiet-pull")
		if r.Code == 0 {
			return
		}
		if i == attempts {
			t.Fatalf("%s", r)
		}
		t.Logf("docker compose up, attempt %d of %d: %s", i, attempts, r)
		if l := d.Run(t, "exec", "-u", "root", name, "--", "tail", "-n", "20", "/var/log/sandpit-dockerd.log"); l.Code == 0 {
			t.Logf("the end of the dockerd log:\n%s", l.Stdout)
		}
	}
}

// resultError is the error of a command that failed in a Poll.
type resultError struct{ r Result }

func (e *resultError) Error() string { return e.r.String() }
