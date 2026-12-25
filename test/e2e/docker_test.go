//go:build e2e

package e2e

import (
	"fmt"
	"io"
	"net/http"
	"path/filepath"
	"slices"
	"strconv"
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
	// The Docker networks have an MTU of 1500, also when the guest link has a
	// larger one: a container gets data that does not fit in one packet.
	const bigFile = 4 << 20
	f.Handle("example.org", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write(make([]byte, bigFile))
	}))
	d.addRule(t, "allow", "network", "example.org", "--sandbox", sb.Name)
	if out := d.Sh(t, sb.Name, "docker run --rm "+dockerImage+" wget -q -T 60 -O - http://example.org/big | wc -c"); strings.TrimSpace(out) != strconv.Itoa(bigFile) {
		t.Errorf("a bridge container got %s bytes, want %d", strings.TrimSpace(out), bigFile)
	}
	if gvisor {
		if out := d.Sh(t, sb.Name, "ip link show eth0"); !strings.Contains(out, "mtu 65520") {
			t.Errorf("want an MTU of 65520 on eth0:\n%s", out)
		}
		mtu := d.Sh(t, sb.Name, `docker network inspect -f '{{index .Options "com.docker.network.driver.mtu"}}' bridge`)
		if strings.TrimSpace(mtu) != "1500" {
			t.Errorf("the MTU of the Docker bridge is %q, want 1500", strings.TrimSpace(mtu))
		}
	}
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

// probeImage is dockerImage with the static program testdata/ctrprobe.
const probeImage = "sandpit-e2e/probe:1"

// probeInSandbox is a copy of ctrprobe in the sandbox, outside of the
// containers. It can go at a stop of the sandbox.
const probeInSandbox = "/tmp/ctrprobe"

// makeProbeImage makes dockerImage, probeImage and probeInSandbox in the
// sandbox name. ws is the workspace of the sandbox.
func makeProbeImage(t *testing.T, d *Daemon, name, ws string) {
	t.Helper()
	dir := filepath.Join(ws, "probe")
	writeFile(t, filepath.Join(dir, "Dockerfile"), "FROM "+dockerImage+"\nCOPY --chmod=755 ctrprobe /ctrprobe\n")
	if err := copyFile(staticProgram(t, "ctrprobe"), filepath.Join(dir, "ctrprobe")); err != nil {
		t.Fatal(err)
	}
	d.Sh(t, name, makeImageScript+"docker build -q -t "+probeImage+" "+dir+" && install -m 755 "+filepath.Join(dir, "ctrprobe")+" "+probeInSandbox)
}

// TestDockerContainers checks things that programs in containers do, and
// that a sandbox made hard: Unix sockets in the file system of the
// container and in a volume, a connection to a container directly after its
// restart, and HTTPS to a host with a credential.
func TestDockerContainers(t *testing.T) {
	const (
		realGH = "ghp_E2ErealContainerToken0123456789abcdef"
		ghHost = "api.github.com"
	)
	d, f := netDaemon(t, nil)
	private := f.servePrivateAddresses(t, ghHost)
	d.setSecret(t, "github", realGH)
	tpl := DockerTemplate()
	d.PullTemplateRef(t, tpl)
	ws := NewWorkspace(t)
	name := d.Create(t, "shell", "--template", tpl, "--name", UniqueName("dkc"), ws).Name
	d.allowAddresses(t, private)
	d.addRule(t, "allow", "network", ghHost, "--sandbox", name)
	makeProbeImage(t, d, name, ws)

	// The images of PostgreSQL and MySQL make a socket in a volume. The
	// path of the volume on the disk of the sandbox and of the host is much
	// longer than the 107 bytes of a socket address.
	t.Run("unix sockets", func(t *testing.T) {
		longest := "/run/" + strings.Repeat("s", 107-len("/run/"))
		for i, c := range []struct{ what, args, path string }{
			{"the container file system", "", "/var/run/app/.s.app.5432"},
			{"the longest path", "", longest},
			{"a volume", "-v sandpit-e2e-sockets:/var/run/app", "/var/run/app/.s.app.5432"},
		} {
			ctr := fmt.Sprintf("sock%d", i)
			d.Sh(t, name, "docker run -d --name "+ctr+" "+c.args+" "+probeImage+" /ctrprobe unix-serve "+c.path)
			Poll(t, 30*time.Second, "the server answers on a socket in "+c.what, func() error {
				return wantOutput(d.Exec(t, name, "docker", "exec", ctr, "/ctrprobe", "unix-get", c.path), "unix-ok")
			})
		}
		// Another container with the same volume reaches the server.
		if err := wantOutput(d.Exec(t, name, "docker", "run", "--rm", "-v", "sandpit-e2e-sockets:/s", probeImage, "/ctrprobe", "unix-get", "/s/.s.app.5432"), "unix-ok"); err != nil {
			t.Errorf("a second container with the volume: %v", err)
		}
		d.Sh(t, name, "docker rm -f sock0 sock1 sock2")
	})

	// A container gets a new MAC address at each start, but often the same
	// IP address. Its neighbours must learn the new address at once. In
	// gVisor, an old entry stays for more than 20 seconds.
	t.Run("container restart", func(t *testing.T) {
		d.Sh(t, name, "docker network create e2e")
		for _, network := range []string{"bridge", "e2e"} {
			d.Sh(t, name, "docker run -d --name web --network "+network+" "+probeImage+" /ctrprobe http-serve :8080 && "+
				"docker run -d --name client --network "+network+" "+probeImage+" sleep 3600")
			address := func() string {
				return strings.TrimSpace(d.Sh(t, name, "docker inspect -f '{{range .NetworkSettings.Networks}}{{.IPAddress}}{{end}}' web"))
			}
			ip := address()
			fromClient := []string{"docker", "exec", "client", "/ctrprobe", "get", "http://" + ip + ":8080/", "5"}
			fromSandbox := []string{probeInSandbox, "get", "http://" + ip + ":8080/", "5"}
			check := func(when string, limit time.Duration) {
				t.Helper()
				for _, cmd := range [][]string{fromClient, fromSandbox} {
					start := time.Now()
					Poll(t, limit, fmt.Sprintf("network %s, %s: an answer to %v", network, when, cmd), func() error {
						return wantOutput(d.Exec(t, name, cmd...), "http-ok")
					})
					t.Logf("network %s, %s: an answer after %v", network, when, time.Since(start).Round(time.Millisecond))
				}
			}
			check("first start", 60*time.Second)
			for range 2 {
				d.Sh(t, name, "docker restart -t 0 web")
				if now := address(); now != ip {
					t.Fatalf("network %s: the address of the container changed from %s to %s", network, ip, now)
				}
				check("after a restart", 12*time.Second)
			}
			d.Sh(t, name, "docker rm -f web client")
		}
		d.Sh(t, name, "docker network rm e2e")
	})

	// wantToken checks that the server got one request for path, with the
	// real token.
	wantToken := func(t *testing.T, path string) {
		t.Helper()
		n := 0
		for _, req := range f.RequestsTo(ghHost) {
			if req.Path != path {
				continue
			}
			n++
			if got := req.Header.Get("Authorization"); got != "Bearer "+realGH {
				t.Errorf("%s: the server got an Authorization header of %d characters, want the real token", path, len(got))
			}
		}
		if n != 1 {
			t.Errorf("%s: the server got %d requests, want 1", path, n)
		}
	}
	t.Run("credentials", func(t *testing.T) {
		out := d.Sh(t, name, "docker run --rm "+probeImage+" /ctrprobe get https://"+ghHost+"/from-a-container 30")
		if e, err := f.ParseEcho(out); err != nil || e.Host != ghHost || !e.TLS {
			t.Errorf("HTTPS from a container: %+v, %v", e, err)
		}
		wantToken(t, "/from-a-container")
		if strings.Contains(out, realGH) {
			t.Error("the container got the real token")
		}

		// A RUN step, and nothing of it in the image.
		dir := filepath.Join(ws, "https")
		writeFile(t, filepath.Join(dir, "Dockerfile"), "FROM "+probeImage+"\nRUN [\"/ctrprobe\", \"get\", \"https://"+ghHost+"/from-a-build\", \"30\"]\n")
		d.Sh(t, name, "docker build --progress=plain -t sandpit-e2e/https:1 "+dir+" 2>&1")
		wantToken(t, "/from-a-build")
		if out := d.Sh(t, name, "docker image inspect -f '{{json .Config.Env}}' sandpit-e2e/https:1"); strings.Contains(out, "CERT") || strings.Contains(out, "sandpit") {
			t.Errorf("the environment of the built image is %s", out)
		}
		files := d.Sh(t, name, "docker create --name exported sandpit-e2e/https:1 >/dev/null && docker export exported | tar -t && docker rm exported >/dev/null")
		if !strings.Contains(files, "ctrprobe") || strings.Contains(files, ".sandpit") {
			t.Errorf("the files of the built image:\n%s", files)
		}

		// A value of the user wins.
		out = d.Sh(t, name, "docker run --rm -e CURL_CA_BUNDLE=/my/bundle.pem "+probeImage+" sh -c "+shQuote("cat /proc/self/environ"))
		if !strings.Contains(out, "CURL_CA_BUNDLE=/my/bundle.pem\x00") || !strings.Contains(out, "SSL_CERT_FILE=/dev/.sandpit/") {
			t.Errorf("the environment of a container with its own CURL_CA_BUNDLE is %q", out)
		}
	})

	// With the setting off, the containers of the next start get nothing.
	t.Run("container CA off", func(t *testing.T) {
		d.WriteSettings(t, mergeMaps(f.Settings(), map[string]any{"docker_container_ca": false}))
		d.Restart(t)
		d.MustRun(t, "stop", name)
		d.MustRun(t, "start", name)
		out := d.Sh(t, name, "docker run --rm "+probeImage+" sh -c "+shQuote("cat /proc/self/environ; echo; echo /dev/.sandpi*"))
		if strings.Contains(out, "SSL_CERT_FILE") || !strings.Contains(out, "/dev/.sandpi*") {
			t.Errorf("a container with docker_container_ca off: %q", out)
		}
		r := d.Exec(t, name, "docker", "run", "--rm", probeImage, "/ctrprobe", "get", "https://"+ghHost+"/no-ca", "30")
		if r.Code == 0 || !strings.Contains(r.Stderr, "certificate") {
			t.Errorf("HTTPS with docker_container_ca off: %s", r)
		}
	})
}

// TestDockerStart checks when dockerd starts: after a start of the sandbox
// that has containers with a restart policy, and with no restart of the
// sandbox after an installation of the Docker Engine.
func TestDockerStart(t *testing.T) {
	d, _ := netDaemon(t, nil)
	tpl := DockerTemplate()
	d.PullTemplateRef(t, tpl)
	ws := NewWorkspace(t)
	name := d.Create(t, "shell", "--template", tpl, "--name", UniqueName("dks"), ws).Name
	makeProbeImage(t, d, name, ws)

	t.Run("restart policy", func(t *testing.T) {
		d.Sh(t, name, "docker run -d --name web --restart unless-stopped -p 8080:8080 "+probeImage+" /ctrprobe http-serve :8080 && "+
			"docker run -d --name ended --restart unless-stopped "+probeImage+" sleep 3600 && docker stop -t 0 ended")
		p, _ := d.publishFree(t, name, "", 8080)
		get := func() error { return httpGetOK("http://" + portAddr(p) + "/") }
		Poll(t, 60*time.Second, "the container answers", get)

		d.MustRun(t, "stop", name)
		d.MustRun(t, "start", name)
		// No Docker command runs here: only the connection to the port.
		start := time.Now()
		Poll(t, 90*time.Second, "the container answers after a restart of the sandbox", get)
		t.Logf("the container answers after %v", time.Since(start).Round(time.Millisecond))
		if out := d.Sh(t, name, "docker ps --format '{{.Names}}'"); strings.TrimSpace(out) != "web" {
			t.Errorf("the containers after the restart are %q, want web only", out)
		}
		d.Sh(t, name, "docker rm -f web ended")
	})

	// The test hides dockerd, starts the sandbox without it, and puts it
	// back, as a package manager does.
	t.Run("late installation", func(t *testing.T) {
		bin := strings.TrimSpace(d.Sh(t, name, "command -v dockerd"))
		d.MustRun(t, "exec", "-u", "root", name, "--", "mv", bin, "/opt/dockerd.hidden")
		d.MustRun(t, "stop", name)
		d.MustRun(t, "start", name)
		if r := d.Exec(t, name, "docker", "version"); r.Code == 0 {
			t.Fatalf("Docker works with no dockerd: %s", r)
		}
		d.MustRun(t, "exec", "-u", "root", name, "--", "mv", "/opt/dockerd.hidden", bin)
		Poll(t, 60*time.Second, "Docker works after the installation", func() error {
			return wantOutput(d.Exec(t, name, "docker", "run", "--rm", dockerImage, "echo", "late-ok"), "late-ok")
		})
	})
}

// wantOutput gives an error when r failed or printed something else than
// want.
func wantOutput(r Result, want string) error {
	if r.Code != 0 || strings.TrimSpace(r.Stdout) != want {
		return &resultError{r}
	}
	return nil
}

// httpGetOK gives an error when the server at url does not answer
// "http-ok".
func httpGetOK(url string) error {
	c := &http.Client{Timeout: 40 * time.Second, Transport: &http.Transport{DisableKeepAlives: true}}
	resp, err := c.Get(url)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(io.LimitReader(resp.Body, 1<<10))
	if err != nil {
		return err
	}
	if resp.StatusCode != http.StatusOK || strings.TrimSpace(string(b)) != "http-ok" {
		return fmt.Errorf("%s: %q", resp.Status, b)
	}
	return nil
}
